// Command auth-proxy stands in for an access proxy such as Teleport in tests of
// FastGateway's proxy JWT sign-in. It forwards every request to an upstream,
// adds a signed JWT that names the current person, and serves the public key.
//
// It is for tests only: it checks nobody, and anyone who reaches it can choose
// who they are.
package main

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// controlPath holds the proxy's own endpoints. Nothing under it is forwarded.
const controlPath = "/__proxy"

// certLifetime is far longer than any test run.
const certLifetime = 7 * 24 * time.Hour

type config struct {
	upstream *url.URL
	header   string
	issuer   string
	audience string
	ttl      time.Duration // how long a token is valid
}

// signingKey is a key that signs tokens, and the ID that names it.
type signingKey struct {
	id      string
	private *rsa.PrivateKey
}

// proxy is the handler of the listener that people use.
type proxy struct {
	config  config
	forward *httputil.ReverseProxy
	caPEM   []byte          // the certificate of the throwaway CA
	cert    tls.Certificate // of the JWKS listener, signed by that CA

	mu       sync.Mutex // guards username and key
	username string     // empty: no header is sent
	key      signingKey
}

// tokenKey is the context key under which a request carries its token.
type tokenKey struct{}

func newProxy(c config) (*proxy, error) {
	key, err := newSigningKey()
	if err != nil {
		return nil, err
	}
	caPEM, cert, err := newCertificates()
	if err != nil {
		return nil, err
	}
	p := &proxy{config: c, caPEM: caPEM, cert: cert, key: key}
	p.forward = &httputil.ReverseProxy{Rewrite: p.rewrite}
	return p, nil
}

// rewrite runs after ReverseProxy has removed the hop-by-hop headers, so a
// client can't have the token removed by naming its header in Connection.
func (p *proxy) rewrite(r *httputil.ProxyRequest) {
	r.SetURL(p.config.upstream)
	r.Out.Host = r.In.Host
	r.SetXForwarded()
	// Del and Set ignore the case of the name, and Del removes every value.
	r.Out.Header.Del(p.config.header)
	if token, ok := r.In.Context().Value(tokenKey{}).(string); ok {
		r.Out.Header.Set(p.config.header, token)
	}
}

func (p *proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Cleaned, so that //__proxy and /a/../__proxy are not forwarded either.
	if clean := path.Clean("/" + r.URL.Path); clean == controlPath || strings.HasPrefix(clean, controlPath+"/") {
		p.control(w, r, clean)
		return
	}
	token, err := p.token()
	if err != nil {
		log.Printf("sign a token: %v", err)
		http.Error(w, "can't sign a token", http.StatusInternalServerError)
		return
	}
	if token != "" {
		r = r.WithContext(context.WithValue(r.Context(), tokenKey{}, token))
	}
	p.forward.ServeHTTP(w, r)
}

// control serves the endpoints that change what the proxy signs.
func (p *proxy) control(w http.ResponseWriter, r *http.Request, clean string) {
	var act func()
	switch clean {
	case controlPath + "/identity":
		act = func() { p.setUsername(w, r) }
	case controlPath + "/rotate":
		act = func() { p.rotate(w) }
	default:
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "use POST", http.StatusMethodNotAllowed)
		return
	}
	act()
}

func (p *proxy) setUsername(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	if !query.Has("username") {
		http.Error(w, "add ?username=; an empty value stops sending the header", http.StatusBadRequest)
		return
	}
	username := query.Get("username")
	p.mu.Lock()
	p.username = username
	p.mu.Unlock()
	log.Printf("username is now %q", username)
	fmt.Fprintf(w, "username: %q\n", username)
}

func (p *proxy) rotate(w http.ResponseWriter) {
	key, err := newSigningKey()
	if err != nil {
		log.Printf("rotate: %v", err)
		http.Error(w, "can't make a key", http.StatusInternalServerError)
		return
	}
	p.mu.Lock()
	p.key = key
	p.mu.Unlock()
	log.Printf("signing key is now %s", key.id)
	fmt.Fprintf(w, "kid: %s\n", key.id)
}

func (p *proxy) current() (string, signingKey) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.username, p.key
}

// token returns a JWT for the current person with the claims that Teleport
// sends, or "" when there is no person.
func (p *proxy) token() (string, error) {
	username, key := p.current()
	if username == "" {
		return "", nil
	}
	now := time.Now()
	token := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{
		"iss":      p.config.issuer,
		"aud":      []string{p.config.audience},
		"sub":      username,
		"username": username,
		"roles":    []string{"access"},
		"traits":   map[string][]string{"logins": {"root"}},
		"iat":      now.Unix(),
		"nbf":      now.Unix(),
		"exp":      now.Add(p.config.ttl).Unix(),
	})
	token.Header["kid"] = key.id
	return token.SignedString(key.private)
}

// jwksHandler serves the public half of the current key, and nothing else.
func (p *proxy) jwksHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/jwks.json", func(w http.ResponseWriter, _ *http.Request) {
		_, key := p.current()
		public := key.private.PublicKey
		w.Header().Set("Content-Type", "application/json")
		err := json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
			"kty": "RSA",
			"use": "sig",
			"alg": "RS256",
			"kid": key.id,
			"n":   base64.RawURLEncoding.EncodeToString(public.N.Bytes()),
			"e":   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(public.E)).Bytes()),
		}}})
		if err != nil {
			log.Printf("write the JWKS: %v", err)
		}
	})
	return mux
}

func (p *proxy) tlsConfig() *tls.Config {
	return &tls.Config{Certificates: []tls.Certificate{p.cert}, MinVersion: tls.VersionTLS12}
}

// writeCA writes the CA certificate. Its private key is never written.
func (p *proxy) writeCA(file string) error {
	return os.WriteFile(file, p.caPEM, 0o644)
}

func newSigningKey() (signingKey, error) {
	private, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return signingKey{}, err
	}
	id := make([]byte, 8)
	if _, err := rand.Read(id); err != nil {
		return signingKey{}, err
	}
	return signingKey{id: hex.EncodeToString(id), private: private}, nil
}

// newCertificates makes a CA and a server certificate that it signed, for the
// names under which the host and a container on it reach this program.
func newCertificates() (caPEM []byte, server tls.Certificate, err error) {
	caKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, server, err
	}
	serverKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, server, err
	}
	now := time.Now()
	ca := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "auth-proxy test CA"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(certLifetime),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	if err != nil {
		return nil, server, err
	}
	leaf := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "localhost"},
		DNSNames:     []string{"localhost", "host.docker.internal"},
		NotBefore:    ca.NotBefore,
		NotAfter:     ca.NotAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leaf, ca, &serverKey.PublicKey, caKey)
	if err != nil {
		return nil, server, err
	}
	caPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
	return caPEM, tls.Certificate{Certificate: [][]byte{leafDER}, PrivateKey: serverKey}, nil
}

// options are what the command line asks for.
type options struct {
	listen     string
	jwksListen string
	caOut      string
	config     config
}

func parseFlags(args []string) (options, error) {
	var o options
	var upstream string
	flags := flag.NewFlagSet("auth-proxy", flag.ContinueOnError)
	flags.StringVar(&o.listen, "listen", "127.0.0.1:8090", "address of the proxy that people use")
	flags.StringVar(&o.jwksListen, "jwks-listen", ":8443", "address of the https JWKS listener")
	flags.StringVar(&upstream, "upstream", "http://localhost:3000", "where requests are forwarded")
	flags.StringVar(&o.config.header, "header", "Teleport-Jwt-Assertion", "request header that gets the JWT")
	flags.StringVar(&o.config.issuer, "issuer", "example-cluster", "iss claim")
	flags.StringVar(&o.config.audience, "audience", "http://localhost:3000", "aud claim")
	flags.DurationVar(&o.config.ttl, "ttl", time.Hour, "how long a JWT is valid")
	flags.StringVar(&o.caOut, "ca-out", "", "file for the certificate of the throwaway CA")
	if err := flags.Parse(args); err != nil {
		return o, err
	}
	target, err := url.Parse(upstream)
	if err != nil || (target.Scheme != "http" && target.Scheme != "https") || target.Host == "" {
		return o, errors.New("-upstream must be an http or https URL with a host")
	}
	o.config.upstream = target
	return o, nil
}

func main() {
	o, err := parseFlags(os.Args[1:])
	if errors.Is(err, flag.ErrHelp) {
		return
	}
	if err != nil {
		log.Fatal(err)
	}
	p, err := newProxy(o.config)
	if err != nil {
		log.Fatal(err)
	}

	proxyListener, err := net.Listen("tcp", o.listen)
	if err != nil {
		log.Fatal(err)
	}
	jwksListener, err := net.Listen("tcp", o.jwksListen)
	if err != nil {
		log.Fatal(err)
	}
	// Written once both listeners are open, so a script can wait for the file.
	if o.caOut != "" {
		if err := p.writeCA(o.caOut); err != nil {
			log.Fatal(err)
		}
	}
	log.Printf("TEST PROXY: forwarding http://%s to %s; JWKS at https://%s/.well-known/jwks.json",
		proxyListener.Addr(), o.config.upstream, jwksListener.Addr())

	// No read or write timeout for whole requests: WebSockets stay open.
	errs := make(chan error, 2)
	go func() {
		server := &http.Server{Handler: p, ReadHeaderTimeout: 10 * time.Second}
		errs <- server.Serve(proxyListener)
	}()
	go func() {
		server := &http.Server{Handler: p.jwksHandler(), TLSConfig: p.tlsConfig(), ReadHeaderTimeout: 10 * time.Second}
		errs <- server.ServeTLS(jwksListener, "", "")
	}()
	log.Fatal(<-errs)
}
