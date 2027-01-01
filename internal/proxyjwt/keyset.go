// Package proxyjwt checks the signed JWT that an access proxy adds to each
// request it forwards.
package proxyjwt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/go-jose/go-jose/v4"
)

const (
	// fetchTimeout bounds one fetch, redirects and body included.
	fetchTimeout = 5 * time.Second
	// fetchInterval is the least time between two fetches of one key set.
	fetchInterval = 30 * time.Second
	// maxResponseBytes is the largest key list that is read.
	maxResponseBytes = 1 << 20
	maxRedirects     = 10
)

// signatureAlgorithms lists the accepted algorithms. They are all asymmetric:
// with HMAC, anyone who can read the published keys could sign a token.
var signatureAlgorithms = []jose.SignatureAlgorithm{
	jose.RS256, jose.RS384, jose.RS512,
	jose.PS256, jose.PS384, jose.PS512,
	jose.ES256, jose.ES384, jose.ES512,
	jose.EdDSA,
}

// ErrKeysUnavailable means a token could not be checked because its key is not
// cached and the keys could not be fetched. It says nothing about the token.
var ErrKeysUnavailable = errors.New("signing keys are unavailable")

var (
	errUnknownKey   = errors.New("token is not signed by a known key")
	errBadSignature = errors.New("token signature is wrong")
)

// keySet verifies signatures with the keys published at one JWKS URL. It
// implements oidc.KeySet.
//
// Tokens reach it from a public endpoint, so an unknown key must not cause a
// fetch each time, as it does in go-oidc's own key set. Here fetches are at
// least fetchInterval apart, and concurrent requests share one.
type keySet struct {
	url    string
	client *http.Client
	now    func() time.Time

	// keysMu guards keys and is never held during a fetch, so a token signed
	// by a cached key does not wait for one.
	keysMu sync.RWMutex
	keys   []jose.JSONWebKey

	// fetchLock is held by whoever sends to it. It guards lastAttempt and
	// lastErr. It is a channel so that a cancelled request can stop waiting.
	fetchLock   chan struct{}
	lastAttempt time.Time
	lastErr     error
}

// newKeySet returns a key set that fetches nothing until the first token. The
// client's Timeout bounds each fetch; see newHTTPClient.
func newKeySet(url string, client *http.Client, now func() time.Time) *keySet {
	var missing []string
	if url == "" {
		missing = append(missing, "url")
	}
	if client == nil {
		missing = append(missing, "client")
	}
	if now == nil {
		missing = append(missing, "now")
	}
	if len(missing) > 0 {
		panic("proxyjwt.newKeySet: missing required dependency: " + strings.Join(missing, ", "))
	}
	return &keySet{url: url, client: client, now: now, fetchLock: make(chan struct{}, 1)}
}

// VerifySignature returns the payload of a compact JWT signed by one of the
// keys. The error is ErrKeysUnavailable when the keys are at fault; any other
// error means the token is invalid.
func (k *keySet) VerifySignature(ctx context.Context, raw string) ([]byte, error) {
	jws, err := jose.ParseSignedCompact(raw, signatureAlgorithms)
	if err != nil {
		return nil, fmt.Errorf("malformed token: %w", err)
	}

	payload, err := verifyWithKeys(jws, k.cachedKeys())
	if !errors.Is(err, errUnknownKey) {
		return payload, err
	}
	if err := k.refresh(ctx, jws); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrKeysUnavailable, err)
	}
	return verifyWithKeys(jws, k.cachedKeys())
}

// refresh fetches the keys, unless another request has cached the token's key
// meanwhile or the last attempt is too recent. It returns an error when the
// latest attempt failed or ctx ended before its turn came.
func (k *keySet) refresh(ctx context.Context, jws *jose.JSONWebSignature) error {
	select {
	case k.fetchLock <- struct{}{}:
		defer func() { <-k.fetchLock }()
	case <-ctx.Done():
		return ctx.Err()
	}

	if _, err := verifyWithKeys(jws, k.cachedKeys()); !errors.Is(err, errUnknownKey) {
		return nil
	}
	now := k.now()
	if !k.lastAttempt.IsZero() && now.Sub(k.lastAttempt) < fetchInterval {
		return k.lastErr
	}

	// Others share this fetch, so it must outlive the request that started it.
	keys, err := fetchKeys(context.WithoutCancel(ctx), k.client, k.url)
	k.lastAttempt, k.lastErr = now, err
	if err != nil {
		return err
	}
	k.keysMu.Lock()
	defer k.keysMu.Unlock()
	k.keys = keys
	return nil
}

func (k *keySet) cachedKeys() []jose.JSONWebKey {
	k.keysMu.RLock()
	defer k.keysMu.RUnlock()
	return k.keys
}

// verifyWithKeys returns errUnknownKey when other keys might still verify the
// token: none has its key ID, or it has no key ID and none verifies it.
func verifyWithKeys(jws *jose.JSONWebSignature, keys []jose.JSONWebKey) ([]byte, error) {
	kid := jws.Signatures[0].Header.KeyID
	result := errUnknownKey
	for _, key := range keys {
		if kid != "" && key.KeyID != kid {
			continue
		}
		if payload, err := jws.Verify(key.Key); err == nil {
			return payload, nil
		}
		if kid != "" {
			result = errBadSignature
		}
	}
	return nil, result
}

// Kinds of fetchError.
const (
	fetchUnreachable = "unreachable"
	fetchBadStatus   = "bad_status"
	fetchBadFormat   = "bad_format"
	fetchNoKeys      = "no_keys"
)

// fetchError says why a key list could not be used. Kind is shown to users.
type fetchError struct {
	Kind string
	Err  error
}

func (e *fetchError) Error() string { return "fetch signing keys: " + e.Err.Error() }
func (e *fetchError) Unwrap() error { return e.Err }

// newHTTPClient returns the client for fetching keys. It gives up after
// fetchTimeout and follows redirects only to https.
func newHTTPClient() *http.Client {
	return &http.Client{
		Timeout: fetchTimeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxRedirects {
				return fmt.Errorf("stopped after %d redirects", maxRedirects)
			}
			return requireHTTPS(req.URL)
		},
	}
}

func requireHTTPS(u *url.URL) error {
	if u.Scheme != "https" {
		return errors.New("the URL must use https")
	}
	return nil
}

// fetchKeys returns the keys at url that can verify a signature. There is at
// least one. Any error is a *fetchError.
func fetchKeys(ctx context.Context, client *http.Client, url string) ([]jose.JSONWebKey, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, &fetchError{fetchUnreachable, err}
	}
	if err := requireHTTPS(req.URL); err != nil {
		return nil, &fetchError{fetchUnreachable, err}
	}
	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return nil, &fetchError{fetchUnreachable, err}
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, &fetchError{fetchBadStatus, fmt.Errorf("the server answered %d", resp.StatusCode)}
	}

	// One byte over the limit tells a list that is too large from one that fits.
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, &fetchError{fetchUnreachable, err}
	}
	if len(body) > maxResponseBytes {
		return nil, &fetchError{fetchBadFormat, fmt.Errorf("the response is larger than %d bytes", maxResponseBytes)}
	}
	return parseKeys(body)
}

// parseKeys reads the entries one by one, because jose.JSONWebKeySet refuses
// the whole list when it cannot read one of them.
func parseKeys(body []byte) ([]jose.JSONWebKey, error) {
	var list struct {
		Keys []json.RawMessage `json:"keys"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		return nil, &fetchError{fetchBadFormat, err}
	}
	if list.Keys == nil {
		return nil, &fetchError{fetchBadFormat, errors.New(`the response has no "keys" list`)}
	}

	var keys []jose.JSONWebKey
	for _, entry := range list.Keys {
		var key jose.JSONWebKey
		if err := key.UnmarshalJSON(entry); err != nil {
			continue
		}
		if key.Valid() && key.IsPublic() && (key.Use == "" || key.Use == "sig") {
			keys = append(keys, key)
		}
	}
	if len(keys) == 0 {
		return nil, &fetchError{fetchNoKeys, errors.New("the list has no public signing key")}
	}
	return keys, nil
}
