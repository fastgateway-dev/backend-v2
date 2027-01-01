package main

import (
	"bufio"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const testHeader = "Teleport-Jwt-Assertion"

// fixture is a running proxy, its JWKS listener and the upstream behind it.
type fixture struct {
	proxy *httptest.Server
	jwks  *httptest.Server
	// client trusts only the CA that the proxy wrote.
	client *http.Client

	mu   sync.Mutex
	seen []*http.Request // what reached the upstream
}

func newFixture(t *testing.T, upstream http.HandlerFunc) *fixture {
	t.Helper()
	f := &fixture{}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.seen = append(f.seen, r.Clone(r.Context()))
		f.mu.Unlock()
		if upstream != nil {
			upstream(w, r)
		}
	}))
	t.Cleanup(up.Close)
	target, err := url.Parse(up.URL)
	if err != nil {
		t.Fatal(err)
	}

	caFile := filepath.Join(t.TempDir(), "ca.pem")
	p, err := newProxy(config{
		upstream: target,
		header:   testHeader,
		issuer:   "example-cluster",
		audience: "http://localhost:3000",
		ttl:      time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.writeCA(caFile); err != nil {
		t.Fatal(err)
	}

	f.proxy = httptest.NewServer(p)
	t.Cleanup(f.proxy.Close)
	f.jwks = httptest.NewUnstartedServer(p.jwksHandler())
	f.jwks.TLS = p.tlsConfig()
	f.jwks.StartTLS()
	t.Cleanup(f.jwks.Close)

	written, err := os.ReadFile(caFile)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(written) {
		t.Fatal("the CA file holds no certificate")
	}
	f.client = &http.Client{
		Transport:     &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, ServerName: "localhost"}},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	t.Cleanup(f.client.CloseIdleConnections)
	return f
}

func (f *fixture) do(t *testing.T, method, url string, header http.Header) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(method, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, values := range header {
		req.Header[name] = values
	}
	resp, err := f.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, string(body)
}

// through sends a request through the proxy and returns what reached the
// upstream.
func (f *fixture) through(t *testing.T, header http.Header) *http.Request {
	t.Helper()
	before := f.upstreamCount()
	f.do(t, http.MethodGet, f.proxy.URL+"/api/v1/me", header)
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.seen) != before+1 {
		t.Fatalf("the upstream got %d requests, want 1", len(f.seen)-before)
	}
	return f.seen[before]
}

func (f *fixture) upstreamCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.seen)
}

func (f *fixture) setUser(t *testing.T, username string) {
	t.Helper()
	resp, body := f.do(t, http.MethodPost, f.proxy.URL+"/__proxy/identity?username="+url.QueryEscape(username), nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("set identity: %d %s", resp.StatusCode, body)
	}
}

// keys returns the published keys by key ID.
func (f *fixture) keys(t *testing.T) map[string]*rsa.PublicKey {
	t.Helper()
	resp, body := f.do(t, http.MethodGet, f.jwks.URL+"/.well-known/jwks.json", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("JWKS: %d %s", resp.StatusCode, body)
	}
	var list struct {
		Keys []struct{ Kty, Use, Alg, Kid, N, E string }
	}
	if err := json.Unmarshal([]byte(body), &list); err != nil {
		t.Fatal(err)
	}
	keys := map[string]*rsa.PublicKey{}
	for _, k := range list.Keys {
		if k.Kty != "RSA" || k.Use != "sig" || k.Alg != "RS256" || k.Kid == "" {
			t.Fatalf("unexpected key: %+v", k)
		}
		n, errN := base64.RawURLEncoding.DecodeString(k.N)
		e, errE := base64.RawURLEncoding.DecodeString(k.E)
		if errN != nil || errE != nil {
			t.Fatal(errN, errE)
		}
		keys[k.Kid] = &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}
	}
	return keys
}

// verify checks the request's one token against the published keys.
func (f *fixture) verify(t *testing.T, r *http.Request) (jwt.MapClaims, string) {
	t.Helper()
	values := r.Header.Values(testHeader)
	if len(values) != 1 {
		t.Fatalf("the upstream got %d %s headers, want 1", len(values), testHeader)
	}
	keys := f.keys(t)
	claims := jwt.MapClaims{}
	token, err := jwt.ParseWithClaims(values[0], claims, func(token *jwt.Token) (any, error) {
		kid, _ := token.Header["kid"].(string)
		key, ok := keys[kid]
		if !ok {
			return nil, jwt.ErrTokenUnverifiable
		}
		return key, nil
	}, jwt.WithValidMethods([]string{"RS256"}), jwt.WithIssuer("example-cluster"),
		jwt.WithAudience("http://localhost:3000"), jwt.WithExpirationRequired(), jwt.WithIssuedAt())
	if err != nil {
		t.Fatal(err)
	}
	return claims, token.Header["kid"].(string)
}

func TestSignsTheCurrentPerson(t *testing.T) {
	f := newFixture(t, nil)
	f.setUser(t, "ana@example.com")

	claims, _ := f.verify(t, f.through(t, nil))

	for _, name := range []string{"sub", "username"} {
		if claims[name] != "ana@example.com" {
			t.Errorf("%s = %v", name, claims[name])
		}
	}
	if aud, ok := claims["aud"].([]any); !ok || len(aud) != 1 {
		t.Errorf("aud = %#v, want a list of one", claims["aud"])
	}
	for _, name := range []string{"roles", "traits", "iat", "nbf", "exp"} {
		if claims[name] == nil {
			t.Errorf("no %s claim", name)
		}
	}
	if lifetime := claims["exp"].(float64) - claims["iat"].(float64); lifetime != 3600 {
		t.Errorf("lifetime = %v seconds, want 3600", lifetime)
	}

	// The next person, whose username need not be an email.
	f.setUser(t, "bob")
	claims, _ = f.verify(t, f.through(t, nil))
	if claims["username"] != "bob" {
		t.Errorf("username = %v, want bob", claims["username"])
	}
}

func TestClientHeaderIsNeverForwarded(t *testing.T) {
	sent := map[string]http.Header{
		"once":       {testHeader: {"forged"}},
		"repeated":   {testHeader: {"forged", "forged too"}},
		"lower case": {strings.ToLower(testHeader): {"forged"}},
		// Naming the header in Connection must not remove the proxy's own.
		"hop by hop": {testHeader: {"forged"}, "Connection": {testHeader}},
	}
	for name, header := range sent {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, nil)

			// With no person, which is how the proxy starts, there is no header.
			got := f.through(t, header)
			for key, values := range got.Header {
				if strings.EqualFold(key, testHeader) {
					t.Fatalf("with no person the upstream got %q", values)
				}
			}

			f.setUser(t, "ana@example.com")
			f.verify(t, f.through(t, header))

			f.setUser(t, "")
			if got := f.through(t, header).Header.Values(testHeader); len(got) != 0 {
				t.Fatalf("after clearing the person the upstream got %q", got)
			}
		})
	}
}

func TestRotate(t *testing.T) {
	f := newFixture(t, nil)
	f.setUser(t, "ana@example.com")
	_, oldKid := f.verify(t, f.through(t, nil))

	if resp, body := f.do(t, http.MethodPost, f.proxy.URL+"/__proxy/rotate", nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("rotate: %d %s", resp.StatusCode, body)
	}

	_, newKid := f.verify(t, f.through(t, nil))
	if newKid == oldKid {
		t.Error("the key ID did not change")
	}
	keys := f.keys(t)
	if len(keys) != 1 || keys[newKid] == nil {
		t.Errorf("the JWKS must hold only the new key, got %d keys", len(keys))
	}
}

func TestControlPathsAreNotForwarded(t *testing.T) {
	f := newFixture(t, nil)
	for _, c := range []struct {
		method, path string
		want         int
	}{
		{http.MethodGet, "/__proxy/identity?username=eve@example.com", http.StatusMethodNotAllowed},
		{http.MethodGet, "/__proxy/rotate", http.StatusMethodNotAllowed},
		// Without the parameter, a mistyped request would sign everyone out.
		{http.MethodPost, "/__proxy/identity", http.StatusBadRequest},
		{http.MethodPost, "/__proxy", http.StatusNotFound},
		{http.MethodGet, "/__proxy/unknown", http.StatusNotFound},
		{http.MethodGet, "//__proxy/unknown", http.StatusNotFound},
		{http.MethodGet, "/a/../__proxy/unknown", http.StatusNotFound},
	} {
		resp, _ := f.do(t, c.method, f.proxy.URL+c.path, nil)
		if resp.StatusCode != c.want {
			t.Errorf("%s %s = %d, want %d", c.method, c.path, resp.StatusCode, c.want)
		}
	}
	if n := f.upstreamCount(); n != 0 {
		t.Errorf("the upstream got %d requests", n)
	}
	if got := f.through(t, nil).Header.Values(testHeader); len(got) != 0 {
		t.Error("a refused request changed the person")
	}
}

func TestJWKSListener(t *testing.T) {
	f := newFixture(t, nil)
	f.setUser(t, "ana@example.com")
	for _, path := range []string{"/", "/__proxy/rotate", "/api/v1/me"} {
		if resp, _ := f.do(t, http.MethodPost, f.jwks.URL+path, nil); resp.StatusCode != http.StatusNotFound {
			t.Errorf("POST %s = %d, want 404", path, resp.StatusCode)
		}
	}
	if n := f.upstreamCount(); n != 0 {
		t.Errorf("the upstream got %d requests", n)
	}

	// The certificate is also for the name a container uses for its host.
	conn := f.jwks.Listener.Addr().String()
	roots := f.client.Transport.(*http.Transport).TLSClientConfig.RootCAs
	c, err := tls.Dial("tcp", conn, &tls.Config{RootCAs: roots, ServerName: "host.docker.internal"})
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
}

func TestWriteCAHoldsNoKey(t *testing.T) {
	p, err := newProxy(config{upstream: &url.URL{Scheme: "http", Host: "localhost:3000"}, header: testHeader, ttl: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "ca.pem")
	if err := p.writeCA(file); err != nil {
		t.Fatal(err)
	}
	rest, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	block, rest := pem.Decode(rest)
	if block == nil || block.Type != "CERTIFICATE" || len(rest) != 0 {
		t.Fatal("the CA file must hold one certificate and nothing else")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil || !cert.IsCA {
		t.Fatalf("not a CA certificate: %v", err)
	}
}

func TestPassesHostRedirectsAndCookies(t *testing.T) {
	f := newFixture(t, func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "fg_refresh", Value: "abc", HttpOnly: true})
		http.Redirect(w, r, "/login", http.StatusFound)
	})

	resp, _ := f.do(t, http.MethodGet, f.proxy.URL+"/", nil)

	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/login" {
		t.Errorf("got %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if got := resp.Header.Get("Set-Cookie"); !strings.HasPrefix(got, "fg_refresh=abc") {
		t.Errorf("Set-Cookie = %q", got)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if want := strings.TrimPrefix(f.proxy.URL, "http://"); f.seen[0].Host != want {
		t.Errorf("Host = %q, want the one the client used, %q", f.seen[0].Host, want)
	}
}

func TestWebSocketUpgrade(t *testing.T) {
	f := newFixture(t, func(w http.ResponseWriter, r *http.Request) {
		conn, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		buf.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
		buf.Flush()
		line, _ := buf.ReadString('\n')
		buf.WriteString("echo " + line)
		buf.Flush()
	})
	f.setUser(t, "ana@example.com")

	conn, err := net.Dial("tcp", f.proxy.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	io.WriteString(conn, "GET /_next/webpack-hmr HTTP/1.1\r\nHost: localhost\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
	reader := bufio.NewReader(conn)
	resp, err := http.ReadResponse(reader, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	io.WriteString(conn, "hello\n")
	if line, err := reader.ReadString('\n'); line != "echo hello\n" {
		t.Errorf("got %q, %v", line, err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.verify(t, f.seen[0])
}

// Identity and key change while requests are signed; run with -race.
func TestConcurrentChanges(t *testing.T) {
	f := newFixture(t, nil)
	var wg sync.WaitGroup
	for _, path := range []string{"/__proxy/identity?username=ana@example.com", "/__proxy/rotate", "/"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 5 {
				resp, err := f.client.Post(f.proxy.URL+path, "", nil)
				if err != nil {
					t.Error(err)
					return
				}
				resp.Body.Close()
			}
		}()
	}
	wg.Wait()
}

// Anyone who reaches the proxy can choose who they are, so by default only this
// machine can.
func TestDefaultsListenOnLoopbackOnly(t *testing.T) {
	o, err := parseFlags(nil)
	if err != nil {
		t.Fatal(err)
	}
	if o.listen != "127.0.0.1:8090" {
		t.Errorf("-listen defaults to %q, want 127.0.0.1:8090", o.listen)
	}
}
