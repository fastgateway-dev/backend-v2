package proxyjwt

import (
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testHeader   = "Teleport-Jwt-Assertion"
	testIssuer   = "proxy.example.com"
	testAudience = "https://fastgateway.example.com"
	testEmail    = "ana@example.com"
)

// newTestVerifier trusts the test servers' certificate, which they all share.
func newTestVerifier(s *jwksServer) (*Verifier, *fakeClock) {
	roots := x509.NewCertPool()
	roots.AddCert(s.Certificate())
	clock := newFakeClock()
	v := NewVerifier(WithRootCAs(roots))
	v.now = clock.now
	return v, clock
}

func testProvider(s *jwksServer) Provider {
	return Provider{
		Label:      "Teleport",
		Header:     testHeader,
		Issuer:     testIssuer,
		Audience:   testAudience,
		JWKSURL:    s.URL,
		EmailClaim: "email",
	}
}

type claims map[string]any

// testClaims are valid for testProvider when the fake clock starts. A nil
// override removes the claim.
func testClaims(overrides claims) claims {
	start := newFakeClock().now()
	c := claims{
		"iss":   testIssuer,
		"aud":   testAudience,
		"sub":   "ana",
		"email": testEmail,
		"iat":   start.Unix(),
		"exp":   start.Add(time.Hour).Unix(),
	}
	maps.Copy(c, overrides)
	maps.DeleteFunc(c, func(_ string, value any) bool { return value == nil })
	return c
}

func (k testKey) signClaims(t *testing.T, overrides claims) string {
	t.Helper()
	payload, err := json.Marshal(testClaims(overrides))
	require.NoError(t, err)
	return k.sign(t, string(payload))
}

// rawToken is a token with any header, and a signature that is not one.
func rawToken(t *testing.T, header string, overrides claims) string {
	t.Helper()
	payload, err := json.Marshal(testClaims(overrides))
	require.NoError(t, err)
	encode := base64.RawURLEncoding.EncodeToString
	return encode([]byte(header)) + "." + encode(payload) + "." + encode([]byte("signature"))
}

func headers(pairs ...string) http.Header {
	h := http.Header{}
	for i := 0; i < len(pairs); i += 2 {
		h.Add(pairs[i], pairs[i+1])
	}
	return h
}

func requireIdentity(t *testing.T, v *Verifier, h http.Header, ps []Provider, want Identity) {
	t.Helper()
	got, err := v.Verify(context.Background(), h, ps)
	require.NoError(t, err)
	require.Equal(t, &want, got)
}

// requireRefused checks for one of the package's two errors and not the other,
// and returns it.
func requireRefused(t *testing.T, v *Verifier, h http.Header, ps []Provider, want error) error {
	t.Helper()
	got, err := v.Verify(context.Background(), h, ps)
	require.ErrorIs(t, err, want)
	for _, other := range []error{ErrNoValidToken, ErrKeysUnavailable} {
		if other != want {
			require.NotErrorIs(t, err, other)
		}
	}
	require.Nil(t, got)
	return err
}

func TestVerify(t *testing.T) {
	tests := []struct {
		name   string
		alg    jose.SignatureAlgorithm
		claim  string
		claims claims
	}{
		{"RS256", jose.RS256, "email", nil},
		{"ES256", jose.ES256, "email", nil},
		{"EdDSA", jose.EdDSA, "email", nil},
		{"audience list", jose.ES256, "email", claims{"aud": []string{"https://other.example.com", testAudience}}},
		{"custom claim", jose.ES256, "username", claims{"email": nil, "username": testEmail}},
		{"nbf within the clock difference", jose.ES256, "email", claims{"nbf": newFakeClock().now().Add(time.Minute).Unix()}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			key := newTestKey(t, tt.alg, "key-1")
			server := newJWKSServer(t, key)
			v, _ := newTestVerifier(server)
			p := testProvider(server)
			p.EmailClaim = tt.claim

			requireIdentity(t, v, headers(testHeader, key.signClaims(t, tt.claims)), []Provider{p},
				Identity{Email: testEmail, Provider: "Teleport"})
		})
	}
}

func TestVerify_HeaderNameIgnoresCase(t *testing.T) {
	key := newTestKey(t, jose.ES256, "key-1")
	server := newJWKSServer(t, key)
	v, _ := newTestVerifier(server)
	p := testProvider(server)
	p.Header = strings.ToUpper(testHeader)

	requireIdentity(t, v, headers(testHeader, key.signClaims(t, nil)), []Provider{p},
		Identity{Email: testEmail, Provider: "Teleport"})
}

// publicKeyAsSecret is the attack where the published key, which everyone can
// read, is used as an HMAC secret.
func publicKeyAsSecret(t *testing.T, k testKey) testKey {
	t.Helper()
	der, err := x509.MarshalPKIXPublicKey(k.jwk().Key)
	require.NoError(t, err)
	return testKey{
		kid:     k.kid,
		alg:     jose.HS256,
		private: pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}),
	}
}

func TestVerify_NoValidToken(t *testing.T) {
	key := newTestKey(t, jose.RS256, "key-1")
	forger := newTestKey(t, jose.RS256, "key-1")
	unknown := newTestKey(t, jose.RS256, "key-2")
	valid := key.signClaims(t, nil)
	start := newFakeClock().now()
	withClaims := func(c claims) http.Header { return headers(testHeader, key.signClaims(t, c)) }

	tests := []struct {
		name   string
		header http.Header
		check  string
	}{
		{"no header", headers(), "no_header"},
		{"another header", headers("X-Other", valid), "no_header"},
		{"two header values", headers(testHeader, valid, testHeader, valid), "repeated_header"},
		{"two header values, one empty", headers(testHeader, valid, testHeader, ""), "repeated_header"},
		{"comma in the value", headers(testHeader, valid+", "+valid), "repeated_header"},
		{"comma after the value", headers(testHeader, valid+","), "repeated_header"},
		{"empty value", headers(testHeader, ""), "malformed"},
		{"not a token", headers(testHeader, "token"), "malformed"},
		{"claims that are not an object", headers(testHeader, key.sign(t, `"text"`)), "malformed"},
		{"issuer that is not text", withClaims(claims{"iss": 1}), "malformed"},
		{"HS256 with the public key", headers(testHeader, publicKeyAsSecret(t, key).signClaims(t, nil)), "malformed"},
		{"alg none", headers(testHeader, rawToken(t, `{"alg":"none"}`, nil)), "malformed"},
		{"wrong issuer", withClaims(claims{"iss": "other.example.com"}), "issuer"},
		{"issuer in another case", withClaims(claims{"iss": strings.ToUpper(testIssuer)}), "issuer"},
		{"no issuer", withClaims(claims{"iss": nil}), "issuer"},
		{"wrong key", headers(testHeader, forger.signClaims(t, nil)), "signature"},
		{"unknown key", headers(testHeader, unknown.signClaims(t, nil)), "signature"},
		{"expired", withClaims(claims{"exp": start.Add(-time.Second).Unix()}), "expired"},
		{"no expiry", withClaims(claims{"exp": nil}), "expired"},
		{"not valid for another hour", withClaims(claims{"nbf": start.Add(time.Hour).Unix()}), "invalid"},
		{"expiry that is not a number", withClaims(claims{"exp": "soon"}), "invalid"},
		{"wrong audience", withClaims(claims{"aud": "https://other.example.com"}), "audience"},
		{"part of the audience", withClaims(claims{"aud": testAudience + "/app"}), "audience"},
		{"no audience", withClaims(claims{"aud": nil}), "audience"},
		{"email without an @", withClaims(claims{"email": "admin"}), "email_claim"},
		{"email with a name", withClaims(claims{"email": "Ana <ana@example.com>"}), "email_claim"},
		{"email in brackets", withClaims(claims{"email": "<ana@example.com>"}), "email_claim"},
		{"email with two @", withClaims(claims{"email": `"a@b"@example.com`}), "email_claim"},
		{"email with a space", withClaims(claims{"email": " ana@example.com"}), "email_claim"},
		{"two emails", withClaims(claims{"email": "ana@example.com,bob@example.com"}), "email_claim"},
		{"email with a zero-width space", withClaims(claims{"email": "ana\u200B@example.com"}), "email_claim"},
		{"email with a text direction mark", withClaims(claims{"email": "ana\u202E@example.com"}), "email_claim"},
		{"email with an invisible letter", withClaims(claims{"email": "ana\u3164@example.com"}), "email_claim"},
		{"email with a variation selector", withClaims(claims{"email": "ana\uFE0F@example.com"}), "email_claim"},
		{"email with an invisible character in the domain", withClaims(claims{"email": "ana@exam\u00ADple.com"}), "email_claim"},
		{"email with a blank braille pattern", withClaims(claims{"email": "ana\u2800@example.com"}), "email_claim"},
		{"email with a null notehead", withClaims(claims{"email": "ana\U0001D159@example.com"}), "email_claim"},
		{"email at an IP address", withClaims(claims{"email": "ana@[127.0.0.1]"}), "email_claim"},
		{"empty email", withClaims(claims{"email": ""}), "email_claim"},
		{"email that is a number", withClaims(claims{"email": 7}), "email_claim"},
		{"email that is a list", withClaims(claims{"email": []string{testEmail}}), "email_claim"},
		{"no email", withClaims(claims{"email": nil}), "email_claim"},
		{"email in a claim with another case", withClaims(claims{"email": nil, "Email": testEmail}), "email_claim"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := newJWKSServer(t, key)
			v, _ := newTestVerifier(server)

			err := requireRefused(t, v, tt.header, []Provider{testProvider(server)}, ErrNoValidToken)
			require.EqualError(t, err, "no valid proxy token: Teleport: "+tt.check)
		})
	}
}

func TestVerify_WithoutProviders(t *testing.T) {
	v := NewVerifier()
	requireRefused(t, v, headers(testHeader, "token"), nil, ErrNoValidToken)
}

func TestVerify_TokenExpiresWhileItsKeyIsCached(t *testing.T) {
	key := newTestKey(t, jose.ES256, "key-1")
	server := newJWKSServer(t, key)
	v, clock := newTestVerifier(server)
	ps := []Provider{testProvider(server)}
	h := headers(testHeader, key.signClaims(t, nil))
	requireIdentity(t, v, h, ps, Identity{Email: testEmail, Provider: "Teleport"})

	clock.advance(time.Hour + time.Second)
	requireRefused(t, v, h, ps, ErrNoValidToken)
}

func TestVerify_Providers(t *testing.T) {
	const secondHeader, secondIssuer = "X-Second-Jwt", "second.example.com"
	key1, key2 := newTestKey(t, jose.ES256, "key-1"), newTestKey(t, jose.ES256, "key-2")
	first := Identity{Email: testEmail, Provider: "Teleport"}
	second := Identity{Email: "bob@example.com", Provider: "Second"}
	token1 := key1.signClaims(t, nil)
	claims2 := claims{"iss": secondIssuer, "email": second.Email}
	token2 := key2.signClaims(t, claims2)

	setup := func(t *testing.T) (*Verifier, *jwksServer, *jwksServer, []Provider) {
		server1, server2 := newJWKSServer(t, key1), newJWKSServer(t, key2)
		p1, p2 := testProvider(server1), testProvider(server2)
		p2.Label, p2.Header, p2.Issuer = "Second", secondHeader, secondIssuer
		v, _ := newTestVerifier(server1)
		return v, server1, server2, []Provider{p1, p2}
	}

	t.Run("separate headers", func(t *testing.T) {
		v, _, _, ps := setup(t)
		requireIdentity(t, v, headers(testHeader, token1), ps, first)
		requireIdentity(t, v, headers(secondHeader, token2), ps, second)
		// With both, the order of the list decides.
		requireIdentity(t, v, headers(testHeader, token1, secondHeader, token2), ps, first)
		requireIdentity(t, v, headers(testHeader, token1, secondHeader, token2), []Provider{ps[1], ps[0]}, second)
	})

	t.Run("a shared header", func(t *testing.T) {
		v, server1, _, ps := setup(t)
		ps[1].Header = testHeader
		requireIdentity(t, v, headers(testHeader, token2), ps, second)
		assert.Zero(t, server1.requests.Load(), "the first provider's keys have no part in this")
		requireIdentity(t, v, headers(testHeader, token1), ps, first)
	})

	t.Run("a token in the other provider's header", func(t *testing.T) {
		v, _, _, ps := setup(t)
		requireRefused(t, v, headers(testHeader, token2), ps, ErrNoValidToken)
	})

	t.Run("a token that names the other provider as its issuer", func(t *testing.T) {
		v, _, _, ps := setup(t)
		ps[1].Header = testHeader
		requireRefused(t, v, headers(testHeader, key2.signClaims(t, nil)), ps, ErrNoValidToken)
	})

	t.Run("an invalid token does not stop the next provider", func(t *testing.T) {
		v, _, _, ps := setup(t)
		requireIdentity(t, v, headers(testHeader, "token", secondHeader, token2), ps, second)
	})

	t.Run("keys down, another provider passes", func(t *testing.T) {
		v, server1, _, ps := setup(t)
		server1.respondStatus(http.StatusBadGateway)
		requireIdentity(t, v, headers(testHeader, token1, secondHeader, token2), ps, second)
	})

	t.Run("keys down for its own token", func(t *testing.T) {
		v, server1, _, ps := setup(t)
		server1.respondStatus(http.StatusBadGateway)
		requireRefused(t, v, headers(testHeader, token1), ps, ErrKeysUnavailable)
		// What the other providers say does not change that, in any order.
		both := headers(testHeader, token1, secondHeader, "token")
		requireRefused(t, v, both, ps, ErrKeysUnavailable)
		requireRefused(t, v, both, []Provider{ps[1], ps[0]}, ErrKeysUnavailable)
	})

	t.Run("keys down for a provider whose issuer does not match", func(t *testing.T) {
		v, server1, _, ps := setup(t)
		server1.respondStatus(http.StatusBadGateway)
		requireRefused(t, v, headers(testHeader, token2), ps, ErrNoValidToken)
	})
}

func TestVerify_EmailWithOtherLetters(t *testing.T) {
	const email = "andré.佐藤@example.com"
	key := newTestKey(t, jose.ES256, "key-1")
	server := newJWKSServer(t, key)
	v, _ := newTestVerifier(server)

	requireIdentity(t, v, headers(testHeader, key.signClaims(t, claims{"email": email})),
		[]Provider{testProvider(server)}, Identity{Email: email, Provider: "Teleport"})
}

// Without a JWKS URL, a key set cannot be made: newKeySet panics.
func TestVerify_BadProviderDoesNotAffectOthers(t *testing.T) {
	key := newTestKey(t, jose.ES256, "key-1")
	server := newJWKSServer(t, key)
	v, _ := newTestVerifier(server)
	otherHeader, otherIssuer := testProvider(server), testProvider(server)
	otherHeader.Header, otherHeader.JWKSURL = "X-Other", ""
	otherIssuer.Issuer, otherIssuer.JWKSURL = "other.example.com", ""

	requireIdentity(t, v, headers(testHeader, key.signClaims(t, nil)),
		[]Provider{otherHeader, otherIssuer, testProvider(server)}, Identity{Email: testEmail, Provider: "Teleport"})
}

func TestVerify_NewKeyInsideTheFetchLimitIsNotInvalid(t *testing.T) {
	oldKey, newKey := newTestKey(t, jose.ES256, "old"), newTestKey(t, jose.ES256, "new")
	server := newJWKSServer(t, oldKey)
	v, clock := newTestVerifier(server)
	ps := []Provider{testProvider(server)}
	want := Identity{Email: testEmail, Provider: "Teleport"}
	requireIdentity(t, v, headers(testHeader, oldKey.signClaims(t, nil)), ps, want)

	server.setKeys(newKey)
	h := headers(testHeader, newKey.signClaims(t, nil))
	requireRefused(t, v, h, ps, ErrKeysUnavailable)
	clock.advance(30 * time.Second)
	requireIdentity(t, v, h, ps, want)
}

func TestVerify_CancelledRequestIsNotInvalid(t *testing.T) {
	key := newTestKey(t, jose.ES256, "key-1")
	server := newJWKSServer(t, key)
	started, _ := server.hang(t)
	v, _ := newTestVerifier(server)
	ps := []Provider{testProvider(server)}
	h := headers(testHeader, key.signClaims(t, nil))
	go func() { _, _ = v.Verify(context.Background(), h, ps) }()
	receive(t, started, "the fetch to start")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := v.Verify(ctx, h, ps)
	require.ErrorIs(t, err, ErrKeysUnavailable)
	require.NotErrorIs(t, err, ErrNoValidToken)
}

func TestVerify_SharesOneKeySetPerURL(t *testing.T) {
	key := newTestKey(t, jose.ES256, "key-1")
	server := newJWKSServer(t, key)
	v, _ := newTestVerifier(server)
	p1, p2 := testProvider(server), testProvider(server)
	p2.Label, p2.Issuer = "Second", "second.example.com"
	token1, token2 := key.signClaims(t, nil), key.signClaims(t, claims{"iss": p2.Issuer})

	var results []<-chan error
	for i := range 50 {
		raw := token1
		if i%2 == 1 {
			raw = token2
		}
		done := make(chan error, 1)
		results = append(results, done)
		go func() {
			_, err := v.Verify(context.Background(), headers(testHeader, raw), []Provider{p1, p2})
			done <- err
		}()
	}
	for _, result := range results {
		require.NoError(t, receive(t, result, "a verification"))
	}
	assert.EqualValues(t, 1, server.requests.Load())
}

// ErrNoToken means that no provider's header is there at all.
func TestVerify_NoToken(t *testing.T) {
	server := newJWKSServer(t, newTestKey(t, jose.ES256, "key-1"))
	v, _ := newTestVerifier(server)
	first, second := testProvider(server), testProvider(server)
	second.Label, second.Header = "Second", "X-Second-Jwt"
	both := []Provider{first, second}

	for name, tt := range map[string]struct {
		header http.Header
		ps     []Provider
		absent bool
	}{
		"no providers":                     {headers(testHeader, "token"), nil, true},
		"no headers":                       {headers(), both, true},
		"another header":                   {headers("X-Other", "token"), both, true},
		"the first provider's header":      {headers(testHeader, "token"), both, false},
		"the second provider's header":     {headers("X-Second-Jwt", "token"), both, false},
		"a header that is there but empty": {headers(testHeader, ""), both, false},
	} {
		t.Run(name, func(t *testing.T) {
			err := requireRefused(t, v, tt.header, tt.ps, ErrNoValidToken)
			require.Equal(t, tt.absent, errors.Is(err, ErrNoToken), err.Error())
		})
	}
}

func TestVerify_ErrorNamesCheckNotToken(t *testing.T) {
	key := newTestKey(t, jose.ES256, "key-1")
	server := newJWKSServer(t, key)
	start := newFakeClock().now()

	// Each token carries the word "leak" where a library error would repeat it.
	tests := []struct{ name, raw, check string }{
		{"alg", rawToken(t, `{"alg":"leak"}`, nil), "malformed"},
		{"header that is not JSON", rawToken(t, `leak`, nil), "malformed"},
		{"kid", newTestKey(t, jose.ES256, "leak").signClaims(t, nil), "signature"},
		{"issuer", key.signClaims(t, claims{"iss": "leak"}), "issuer"},
		{"audience", key.signClaims(t, claims{"aud": "leak"}), "audience"},
		{"expiry", key.signClaims(t, claims{"exp": "leak"}), "invalid"},
		{"expired", key.signClaims(t, claims{"exp": start.Add(-time.Hour).Unix(), "sub": "leak"}), "expired"},
		{"email", key.signClaims(t, claims{"email": "leak"}), "email_claim"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			v, _ := newTestVerifier(server)
			p := testProvider(server)
			h := headers(testHeader, tt.raw)

			_, err := v.Verify(context.Background(), h, []Provider{p})
			require.ErrorIs(t, err, ErrNoValidToken)
			require.EqualError(t, err, "no valid proxy token: Teleport: "+tt.check)

			// The issuer and audience are shown on purpose, and nothing else.
			result := v.Probe(context.Background(), h, p)
			require.Equal(t, tt.check, result.Check)
			result.Issuer, result.Audience = "", nil
			shown, err := json.Marshal(result)
			require.NoError(t, err)
			require.JSONEq(t, `{"keys":1,"check":"`+tt.check+`"}`, string(shown))
		})
	}

	t.Run("every provider is named", func(t *testing.T) {
		v, _ := newTestVerifier(server)
		p1, p2 := testProvider(server), testProvider(server)
		p2.Label, p2.Header = "Second", "X-Second-Jwt"
		_, err := v.Verify(context.Background(), headers("X-Second-Jwt", "leak"), []Provider{p1, p2})
		require.EqualError(t, err, "no valid proxy token: Teleport: no_header; Second: malformed")
	})

	t.Run("keys unavailable", func(t *testing.T) {
		down := newJWKSServer(t)
		down.respondBody("leak")
		v, _ := newTestVerifier(down)
		_, err := v.Verify(context.Background(), headers(testHeader, key.signClaims(t, nil)), []Provider{testProvider(down)})
		require.EqualError(t, err, "signing keys are unavailable: Teleport: keys_unavailable")
	})
}

func TestProbe(t *testing.T) {
	key, forger := newTestKey(t, jose.ES256, "key-1"), newTestKey(t, jose.ES256, "key-1")
	unknown := newTestKey(t, jose.ES256, "key-2")
	start := newFakeClock().now()
	valid := key.signClaims(t, nil)
	audience := []string{testAudience}
	down := func(s *jwksServer) { s.respondStatus(http.StatusBadGateway) }

	tests := []struct {
		name   string
		setup  func(s *jwksServer)
		header http.Header
		want   ProbeResult
	}{
		{"ok", nil, headers(testHeader, valid),
			ProbeResult{Keys: 1, Check: "ok", Issuer: testIssuer, Audience: audience}},
		{"no_header", nil, headers(),
			ProbeResult{Keys: 1, Check: "no_header"}},
		{"repeated_header", nil, headers(testHeader, valid, testHeader, valid),
			ProbeResult{Keys: 1, Check: "repeated_header"}},
		{"malformed", nil, headers(testHeader, "token"),
			ProbeResult{Keys: 1, Check: "malformed"}},
		{"issuer", nil, headers(testHeader, key.signClaims(t, claims{"iss": "other.example.com"})),
			ProbeResult{Keys: 1, Check: "issuer", Issuer: "other.example.com", Audience: audience}},
		{"signature, wrong", nil, headers(testHeader, forger.signClaims(t, nil)),
			ProbeResult{Keys: 1, Check: "signature", Issuer: testIssuer, Audience: audience}},
		{"signature, unknown key", nil, headers(testHeader, unknown.signClaims(t, nil)),
			ProbeResult{Keys: 1, Check: "signature", Issuer: testIssuer, Audience: audience}},
		{"expired", nil, headers(testHeader, key.signClaims(t, claims{"exp": start.Add(-time.Hour).Unix()})),
			ProbeResult{Keys: 1, Check: "expired", Issuer: testIssuer, Audience: audience}},
		{"audience", nil, headers(testHeader, key.signClaims(t, claims{"aud": []string{"a", "b"}})),
			ProbeResult{Keys: 1, Check: "audience", Issuer: testIssuer, Audience: []string{"a", "b"}}},
		{"email_claim", nil, headers(testHeader, key.signClaims(t, claims{"email": "admin"})),
			ProbeResult{Keys: 1, Check: "email_claim", Issuer: testIssuer, Audience: audience}},
		{"invalid", nil, headers(testHeader, key.signClaims(t, claims{"nbf": start.Add(time.Hour).Unix()})),
			ProbeResult{Keys: 1, Check: "invalid", Issuer: testIssuer, Audience: audience}},
		{"keys_unavailable, bad_status", down, headers(testHeader, valid),
			ProbeResult{KeysError: "bad_status", Check: "keys_unavailable", Issuer: testIssuer, Audience: audience}},
		{"keys_unavailable, bad_format", func(s *jwksServer) { s.respondBody("<html>") }, headers(testHeader, valid),
			ProbeResult{KeysError: "bad_format", Check: "keys_unavailable", Issuer: testIssuer, Audience: audience}},
		{"keys_unavailable, no_keys", func(s *jwksServer) { s.setKeys() }, headers(testHeader, valid),
			ProbeResult{KeysError: "no_keys", Check: "keys_unavailable", Issuer: testIssuer, Audience: audience}},
		{"keys_unavailable, unreachable", func(s *jwksServer) { s.Close() }, headers(testHeader, valid),
			ProbeResult{KeysError: "unreachable", Check: "keys_unavailable", Issuer: testIssuer, Audience: audience}},
		{"no_header and bad_status", down, headers(),
			ProbeResult{KeysError: "bad_status", Check: "no_header"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := newJWKSServer(t, key)
			if tt.setup != nil {
				tt.setup(server)
			}
			v, _ := newTestVerifier(server)

			require.Equal(t, tt.want, v.Probe(context.Background(), tt.header, testProvider(server)))
			if tt.want.KeysError != "unreachable" {
				assert.EqualValues(t, 1, server.requests.Load())
			}
		})
	}
}

func TestProbe_FetchesAfreshAndLeavesTheCacheAlone(t *testing.T) {
	oldKey, newKey := newTestKey(t, jose.ES256, "old"), newTestKey(t, jose.ES256, "new")
	server := newJWKSServer(t, oldKey)
	v, clock := newTestVerifier(server)
	p := testProvider(server)
	oldToken, newToken := headers(testHeader, oldKey.signClaims(t, nil)), headers(testHeader, newKey.signClaims(t, nil))
	want := Identity{Email: testEmail, Provider: "Teleport"}
	requireIdentity(t, v, oldToken, []Provider{p}, want)
	require.EqualValues(t, 1, server.requests.Load())

	server.setKeys(newKey)
	clock.advance(30 * time.Second)
	assert.Equal(t, "ok", v.Probe(context.Background(), newToken, p).Check)
	assert.Equal(t, "signature", v.Probe(context.Background(), oldToken, p).Check)
	assert.EqualValues(t, 3, server.requests.Load())

	// Verify still has the old key, and the probes did not use up its fetch.
	requireIdentity(t, v, oldToken, []Provider{p}, want)
	assert.EqualValues(t, 3, server.requests.Load())
	requireIdentity(t, v, newToken, []Provider{p}, want)
	assert.EqualValues(t, 4, server.requests.Load())
}

func TestWithRootCAs_KeepsTheClientRules(t *testing.T) {
	plain := &jwksServer{}
	plain.setKeys(newTestKey(t, jose.ES256, "key-1"))
	plain.Server = httptest.NewServer(http.HandlerFunc(plain.serve))
	t.Cleanup(plain.Close)
	redirecting := newJWKSServer(t)
	redirecting.respondWith(http.RedirectHandler(plain.URL, http.StatusFound).ServeHTTP)
	v, _ := newTestVerifier(redirecting)

	assert.Equal(t, 5*time.Second, v.client.Timeout)
	assert.Equal(t, "unreachable", v.Probe(context.Background(), headers(), testProvider(redirecting)).KeysError)
	assert.EqualValues(t, 1, redirecting.requests.Load())
	assert.Zero(t, plain.requests.Load())

	// nil would mean the system's roots, which is never what a test wants.
	assert.PanicsWithValue(t, "proxyjwt.WithRootCAs: missing required dependency: roots",
		func() { WithRootCAs(nil) })
}
