package proxyjwt

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/stretchr/testify/require"
)

// jwksServer is an https server that publishes a key list, as an access proxy
// does. By default it serves the keys given to setKeys.
type jwksServer struct {
	*httptest.Server
	requests atomic.Int32

	mu       sync.Mutex
	keys     []jose.JSONWebKey
	override http.HandlerFunc
}

func newJWKSServer(t *testing.T, keys ...testKey) *jwksServer {
	t.Helper()
	s := &jwksServer{}
	s.setKeys(keys...)
	s.Server = httptest.NewUnstartedServer(http.HandlerFunc(s.serve))
	// Its complaints about the client would mix with the log under test.
	s.Config.ErrorLog = log.New(io.Discard, "", 0)
	s.StartTLS()
	t.Cleanup(s.Close)
	return s
}

func (s *jwksServer) serve(w http.ResponseWriter, r *http.Request) {
	s.requests.Add(1)
	s.mu.Lock()
	keys, override := s.keys, s.override
	s.mu.Unlock()

	if override != nil {
		override(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: keys})
}

func (s *jwksServer) setKeys(keys ...testKey) {
	jwks := make([]jose.JSONWebKey, 0, len(keys))
	for _, k := range keys {
		jwks = append(jwks, k.jwk())
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.keys = jwks
}

// respondWith replaces the key list with a custom response. nil restores it.
func (s *jwksServer) respondWith(h http.HandlerFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.override = h
}

func (s *jwksServer) respondStatus(status int) {
	s.respondWith(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) })
}

func (s *jwksServer) respondBody(body string) {
	s.respondWith(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) })
}

// hang makes every request wait until release is called, then answer with the
// key list. started receives one value per request that is waiting.
func (s *jwksServer) hang(t *testing.T) (started <-chan struct{}, release func()) {
	t.Helper()
	arrived := make(chan struct{}, 100)
	gate := make(chan struct{})
	release = sync.OnceFunc(func() {
		s.respondWith(nil)
		close(gate)
	})
	s.respondWith(func(w http.ResponseWriter, _ *http.Request) {
		arrived <- struct{}{}
		<-gate
		s.mu.Lock()
		keys := s.keys
		s.mu.Unlock()
		_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: keys})
	})
	t.Cleanup(release) // runs before the server's Close, which waits for requests
	return arrived, release
}

// client is the production client, changed only to trust the test certificate.
func (s *jwksServer) client() *http.Client {
	c := newHTTPClient()
	c.Transport = s.Server.Client().Transport
	return c
}

// testKey is a signing key. kid may be empty.
type testKey struct {
	kid     string
	use     string
	alg     jose.SignatureAlgorithm
	private any
}

// newTestKey makes a key for RS*, PS*, ES256, ES384, ES512, EdDSA or HS256.
func newTestKey(t *testing.T, alg jose.SignatureAlgorithm, kid string) testKey {
	t.Helper()
	k := testKey{kid: kid, alg: alg}
	var err error
	switch alg {
	case jose.RS256, jose.RS384, jose.RS512, jose.PS256, jose.PS384, jose.PS512:
		k.private, err = rsa.GenerateKey(rand.Reader, 2048)
	case jose.ES256:
		k.private, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	case jose.ES384:
		k.private, err = ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	case jose.ES512:
		k.private, err = ecdsa.GenerateKey(elliptic.P521(), rand.Reader)
	case jose.EdDSA:
		_, k.private, err = ed25519.GenerateKey(rand.Reader)
	case jose.HS256:
		secret := make([]byte, 32)
		_, err = rand.Read(secret)
		k.private = secret
	default:
		t.Fatalf("no test key for %s", alg)
	}
	require.NoError(t, err)
	return k
}

// jwk is the key as the server publishes it: public, unless it is symmetric.
func (k testKey) jwk() jose.JSONWebKey {
	jwk := jose.JSONWebKey{Key: k.private, KeyID: k.kid, Algorithm: string(k.alg), Use: k.use}
	if _, symmetric := k.private.([]byte); symmetric {
		return jwk
	}
	return jwk.Public()
}

// withKid is the same key under another key ID; empty leaves it out.
func (k testKey) withKid(kid string) testKey {
	k.kid = kid
	return k
}

// sign returns payload as a compact JWT signed by the key.
func (k testKey) sign(t *testing.T, payload string) string {
	t.Helper()
	signer, err := jose.NewSigner(jose.SigningKey{
		Algorithm: k.alg,
		Key:       jose.JSONWebKey{Key: k.private, KeyID: k.kid},
	}, nil)
	require.NoError(t, err)
	jws, err := signer.Sign([]byte(payload))
	require.NoError(t, err)
	raw, err := jws.CompactSerialize()
	require.NoError(t, err)
	return raw
}

// fakeClock is a clock that moves only when told to.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{t: time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)}
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}
