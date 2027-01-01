package proxyjwt

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/mail"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

// ErrNoValidToken means that no provider accepted a token on the request. Its
// keys were not the problem; see ErrKeysUnavailable.
var ErrNoValidToken = errors.New("no valid proxy token")

// ErrNoToken is the ErrNoValidToken of a request without any provider's header,
// such as a plain visit. Its text is the same.
var ErrNoToken = fmt.Errorf("%w", ErrNoValidToken)

// Provider is an access proxy whose JWTs are accepted. Every field is required.
type Provider struct {
	Label      string // names the provider in errors and in Identity
	Header     string // the request header that holds the JWT
	Issuer     string // compared exactly with the token's iss
	Audience   string // must be among the token's aud
	JWKSURL    string
	EmailClaim string
}

// Identity is the person a valid token names.
type Identity struct {
	Email    string // as in the token, in its original case
	Provider string // the provider's label
}

// The results of checking a token, named after the first check that failed.
// These names are the only thing said about a refused token: the error texts of
// go-oidc and go-jose repeat parts of it.
const (
	checkOK              = "ok"
	checkNoHeader        = "no_header"
	checkRepeatedHeader  = "repeated_header"
	checkMalformed       = "malformed" // also an algorithm that is not accepted
	checkIssuer          = "issuer"
	checkKeysUnavailable = "keys_unavailable"
	checkSignature       = "signature"
	checkExpired         = "expired"
	checkInvalid         = "invalid" // not valid yet, or claims of the wrong type
	checkAudience        = "audience"
	checkEmailClaim      = "email_claim"
)

// Verifier checks the JWTs that access proxies add to requests. It is safe for
// concurrent use. Keep one for the life of the process: it holds the cached
// keys and the limit on fetching them.
type Verifier struct {
	client   *http.Client
	now      func() time.Time
	failures *fetchLog

	keySetsMu sync.Mutex
	keySets   map[string]*keySet // by JWKS URL
}

// Option changes a Verifier that NewVerifier makes.
type Option func(*Verifier)

// WithRootCAs makes the Verifier trust only these roots when it fetches keys.
// It is for tests whose key server has a self-signed certificate. The timeout
// and the https-only redirects stay as they are.
func WithRootCAs(roots *x509.CertPool) Option {
	if roots == nil {
		panic("proxyjwt.WithRootCAs: missing required dependency: roots")
	}
	return func(v *Verifier) {
		v.client.Transport = &http.Transport{
			TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
		}
	}
}

// NewVerifier returns a Verifier that fetches nothing until it needs a key.
func NewVerifier(opts ...Option) *Verifier {
	v := &Verifier{client: newHTTPClient(), now: time.Now, failures: newFetchLog(), keySets: map[string]*keySet{}}
	for _, opt := range opts {
		opt(v)
	}
	return v
}

// Verify returns the identity from the first provider, in the order of ps, that
// accepts a token in h. The error is ErrKeysUnavailable when a token could not
// be checked for lack of its issuer's keys, and ErrNoValidToken otherwise, which
// is ErrNoToken when h has no provider's header. Its text has each provider's
// label and failed check, and nothing from a token.
func (v *Verifier) Verify(ctx context.Context, h http.Header, ps []Provider) (*Identity, error) {
	refusal := ErrNoToken
	var reasons []string
	for _, p := range ps {
		result := v.checkToken(ctx, h, p, func() *keySet { return v.keySetFor(p.JWKSURL) })
		if result.check == checkOK {
			return &Identity{Email: result.email, Provider: p.Label}, nil
		}
		switch {
		case result.check == checkKeysUnavailable:
			refusal = ErrKeysUnavailable
		case result.check != checkNoHeader && refusal == ErrNoToken:
			refusal = ErrNoValidToken
		}
		reasons = append(reasons, p.Label+": "+result.check)
	}
	if len(reasons) == 0 {
		return nil, refusal
	}
	return nil, fmt.Errorf("%w: %s", refusal, strings.Join(reasons, "; "))
}

// keySetFor returns the one key set for url. A key set stays after its provider
// is removed; only owners add providers, so there are few.
func (v *Verifier) keySetFor(url string) *keySet {
	v.keySetsMu.Lock()
	defer v.keySetsMu.Unlock()
	keys, ok := v.keySets[url]
	if !ok {
		keys = newKeySet(url, v.client, v.now, v.failures)
		v.keySets[url] = keys
	}
	return keys
}

// ProbeResult says how a provider's settings work out on one request.
type ProbeResult struct {
	Keys      int      `json:"keys"`                // usable keys at the JWKS URL
	KeysError string   `json:"keysError,omitempty"` // a fetchError Kind
	Check     string   `json:"check"`               // the first check that failed, or "ok"
	Issuer    string   `json:"issuer,omitempty"`    // as received
	Audience  []string `json:"audience,omitempty"`  // as received
}

// Probe fetches the keys of p afresh and checks the token in h with them. It
// neither uses nor changes the keys that Verify has cached, and has no limit on
// fetching. They share only the log of failed fetches. Issuer and Audience come
// from a token that may be forged, so show the result only to an owner.
func (v *Verifier) Probe(ctx context.Context, h http.Header, p Provider) ProbeResult {
	keys := newKeySet(p.JWKSURL, v.client, v.now, v.failures)
	token := v.checkToken(ctx, h, p, func() *keySet { return keys })
	if keys.lastAttempt.IsZero() {
		// The token was refused before its key mattered.
		keys.fetch(ctx)
	}

	result := ProbeResult{
		Keys:     len(keys.cached().keys),
		Check:    token.check,
		Issuer:   token.issuer,
		Audience: token.audience,
	}
	var fetchErr *fetchError
	if errors.As(keys.lastErr, &fetchErr) {
		result.KeysError = fetchErr.Kind
	}
	return result
}

// tokenResult is what checkToken found. Only email has been verified, and it is
// set only when check is checkOK.
type tokenResult struct {
	check    string
	email    string
	issuer   string
	audience []string
}

// checkToken checks the token that h holds for p. It calls keys only for a
// token from p's issuer, because making a key set panics when p has no JWKS URL,
// and that must not affect the other providers.
func (v *Verifier) checkToken(ctx context.Context, h http.Header, p Provider, keys func() *keySet) tokenResult {
	values := h.Values(p.Header)
	if len(values) == 0 {
		return tokenResult{check: checkNoHeader}
	}
	// A server in between may have joined repeated headers with a comma.
	if len(values) > 1 || strings.Contains(values[0], ",") {
		return tokenResult{check: checkRepeatedHeader}
	}
	raw := values[0]

	// The issuer is read before the signature is checked, so that a token from
	// another provider that shares the header does not cause a fetch here.
	issuer, audience, err := unverifiedClaims(raw)
	if err != nil {
		return tokenResult{check: checkMalformed}
	}
	result := tokenResult{issuer: issuer, audience: audience}
	if issuer != p.Issuer {
		result.check = checkIssuer
		return result
	}

	recorder := &errorRecorder{KeySet: keys()}
	token, err := oidc.NewVerifier(p.Issuer, recorder, &oidc.Config{
		SupportedSigningAlgs: signatureAlgorithmNames(),
		SkipClientIDCheck:    true, // the audience is checked below, to name it
		Now:                  v.now,
	}).Verify(ctx, raw)
	var expired *oidc.TokenExpiredError
	switch {
	case errors.Is(recorder.err, ErrKeysUnavailable):
		result.check = checkKeysUnavailable
	case recorder.err != nil:
		result.check = checkSignature
	case errors.As(err, &expired):
		result.check = checkExpired
	case err != nil:
		result.check = checkInvalid
	case !slices.Contains(token.Audience, p.Audience):
		result.check = checkAudience
	default:
		email, ok := emailFrom(token, p.EmailClaim)
		if !ok {
			result.check = checkEmailClaim
			return result
		}
		result.check, result.email = checkOK, email
	}
	return result
}

// unverifiedClaims reads claims that anyone could have written.
func unverifiedClaims(raw string) (issuer string, audience []string, err error) {
	jws, err := jose.ParseSignedCompact(raw, signatureAlgorithms)
	if err != nil {
		return "", nil, err
	}
	var claims struct {
		Issuer   string       `json:"iss"`
		Audience jwt.Audience `json:"aud"`
	}
	if err := json.Unmarshal(jws.UnsafePayloadWithoutVerification(), &claims); err != nil {
		return "", nil, err
	}
	return claims.Issuer, claims.Audience, nil
}

// emailFrom returns the claim when it is a plain email address.
func emailFrom(token *oidc.IDToken, claim string) (string, bool) {
	var claims map[string]any
	if err := token.Claims(&claims); err != nil {
		return "", false
	}
	email, ok := claims[claim].(string)
	if !ok || !IsPlainEmail(email) {
		return "", false
	}
	return email, true
}

// IsPlainEmail reports whether s is one email address at a domain name, with
// nothing around it, and every character of it can be seen.
func IsPlainEmail(s string) bool {
	if strings.Count(s, "@") != 1 || strings.Contains(s, "@[") || strings.ContainsFunc(s, IsInvisible) {
		return false
	}
	// ParseAddress also reads forms such as "Ana <ana@example.com>", and then
	// returns something other than what it was given.
	address, err := mail.ParseAddress(s)
	return err == nil && address.Address == s
}

// IsInvisible reports whether r shows nothing, or changes how the text around
// it is shown. Two emails that look the same could differ only by it. Some
// letters and marks are invisible too, and those are in the two tables. The
// blank braille pattern and the null notehead are symbols in neither.
func IsInvisible(r rune) bool {
	return !unicode.IsPrint(r) || r == '\u2800' || r == '\U0001D159' ||
		unicode.In(r, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector)
}

func signatureAlgorithmNames() []string {
	names := make([]string, len(signatureAlgorithms))
	for i, alg := range signatureAlgorithms {
		names[i] = string(alg)
	}
	return names
}

// errorRecorder keeps the error of a key set, because go-oidc puts only its
// text into its own error. Use it for one token.
type errorRecorder struct {
	oidc.KeySet
	err error
}

func (r *errorRecorder) VerifySignature(ctx context.Context, raw string) ([]byte, error) {
	payload, err := r.KeySet.VerifySignature(ctx, raw)
	r.err = err
	return payload, err
}
