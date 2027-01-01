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
	// maxKeyAge is how old the cached keys may be before their next use starts
	// a fetch, so that a key withdrawn from the list stops working.
	maxKeyAge = time.Hour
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
// cached and no fetch brought fresh keys: it failed, or fetchInterval did not
// allow one yet. It says nothing about the token.
var ErrKeysUnavailable = errors.New("signing keys are unavailable")

var (
	errMalformed    = errors.New("malformed token")
	errUnknownKey   = errors.New("token is not signed by a known key")
	errBadSignature = errors.New("token signature is wrong")
	errFetchTooSoon = errors.New("the last fetch of the signing keys was too recent for another")

	errNotHTTPS         = errors.New("the URL must use https")
	errTooManyRedirects = fmt.Errorf("stopped after %d redirects", maxRedirects)
)

// keySet verifies signatures with the keys published at one JWKS URL. It
// implements oidc.KeySet.
//
// Tokens reach it from a public endpoint, so an unknown key must not cause a
// fetch each time, as it does in go-oidc's own key set. Here fetches are at
// least fetchInterval apart, and concurrent requests share one.
type keySet struct {
	url      string
	client   *http.Client
	now      func() time.Time
	failures *fetchLog

	// cacheMu guards cache. It is never held during a fetch, so a token signed
	// by a cached key does not wait for one.
	cacheMu sync.RWMutex
	cache   keyCache

	// fetchLock is held by whoever sends to it, for the whole of a fetch. It
	// guards lastAttempt and lastErr. It is a channel so that a cancelled
	// request can stop waiting.
	fetchLock   chan struct{}
	lastAttempt time.Time
	lastErr     error
}

// keyCache is the result of the latest successful fetch.
type keyCache struct {
	keys      []jose.JSONWebKey
	fetchedAt time.Time // when the fetch started
	// fetches counts the successful fetches. Two caches with different counts
	// have a fetch that ended between them.
	fetches int
}

// newKeySet returns a key set that fetches nothing until the first token. The
// client must come from newHTTPClient: its Timeout bounds each fetch, and its
// CheckRedirect keeps redirects on https. Only the Timeout is checked here.
func newKeySet(url string, client *http.Client, now func() time.Time, failures *fetchLog) *keySet {
	var missing []string
	if url == "" {
		missing = append(missing, "url")
	}
	if client == nil {
		missing = append(missing, "client")
	} else if client.Timeout <= 0 {
		missing = append(missing, "client.Timeout")
	}
	if now == nil {
		missing = append(missing, "now")
	}
	if failures == nil {
		missing = append(missing, "failures")
	}
	if len(missing) > 0 {
		panic("proxyjwt.newKeySet: missing required dependency: " + strings.Join(missing, ", "))
	}
	return &keySet{url: url, client: client, now: now, failures: failures, fetchLock: make(chan struct{}, 1)}
}

// VerifySignature returns the payload of a compact JWT signed by one of the
// keys. Any error but ErrKeysUnavailable means the token is invalid. An unknown
// key is invalid only when a fetch succeeded during this call and did not list
// it: the proxy may have started to use a new key since an earlier fetch.
func (k *keySet) VerifySignature(ctx context.Context, raw string) ([]byte, error) {
	jws, err := jose.ParseSignedCompact(raw, signatureAlgorithms)
	if err != nil {
		// go-jose's error repeats parts of the token, at any length.
		return nil, errMalformed
	}

	cached := k.cached()
	payload, err := verifyWithKeys(jws, cached.keys)
	if !errors.Is(err, errUnknownKey) {
		if k.now().Sub(cached.fetchedAt) >= maxKeyAge {
			k.refreshInBackground(ctx)
		}
		return payload, err
	}

	fresh, err := k.refreshSince(ctx, cached.fetches)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrKeysUnavailable, err)
	}
	return verifyWithKeys(jws, fresh)
}

// refreshSince returns keys from a successful fetch that is not among the first
// seen ones. That is a fetch this request waited for, or else its own. It
// returns an error when there is none: the fetch failed, the last attempt is
// too recent for another, or ctx ended before this request's turn came.
func (k *keySet) refreshSince(ctx context.Context, seen int) ([]jose.JSONWebKey, error) {
	select {
	case k.fetchLock <- struct{}{}:
		defer func() { <-k.fetchLock }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	if cached := k.cached(); cached.fetches != seen {
		return cached.keys, nil
	}
	if !k.fetchAllowed() {
		if k.lastErr != nil {
			return nil, k.lastErr
		}
		return nil, errFetchTooSoon
	}
	k.fetch(ctx)
	if k.lastErr != nil {
		return nil, k.lastErr
	}
	return k.cached().keys, nil
}

// refreshInBackground starts a fetch and returns at once. It does nothing when
// a fetch is running or the last attempt is too recent, so at most one
// goroutine exists, and only until the fetch times out.
func (k *keySet) refreshInBackground(ctx context.Context) {
	select {
	case k.fetchLock <- struct{}{}:
	default:
		return
	}
	if !k.fetchAllowed() {
		<-k.fetchLock
		return
	}
	go func() {
		defer func() { <-k.fetchLock }()
		k.fetch(ctx)
	}()
}

// fetchAllowed reports whether the last attempt is long enough ago. The caller
// holds fetchLock.
func (k *keySet) fetchAllowed() bool {
	return k.lastAttempt.IsZero() || k.now().Sub(k.lastAttempt) >= fetchInterval
}

// fetch replaces the cached keys, or keeps them, sets lastErr and logs why. The
// caller holds fetchLock.
func (k *keySet) fetch(ctx context.Context) {
	k.lastAttempt = k.now()
	// Other requests use the result, so the fetch must outlive the request
	// that started it.
	keys, err := fetchKeys(context.WithoutCancel(ctx), k.client, k.url)
	k.lastErr = err
	if err != nil {
		k.failures.failed(k.url, k.lastAttempt, err)
		return
	}
	k.cacheMu.Lock()
	defer k.cacheMu.Unlock()
	k.cache = keyCache{keys: keys, fetchedAt: k.lastAttempt, fetches: k.cache.fetches + 1}
}

func (k *keySet) cached() keyCache {
	k.cacheMu.RLock()
	defer k.cacheMu.RUnlock()
	return k.cache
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
				return errTooManyRedirects
			}
			return requireHTTPS(req.URL)
		},
	}
}

func requireHTTPS(u *url.URL) error {
	if u.Scheme != "https" {
		return errNotHTTPS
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
		// The error can repeat a part of the response, and this one is logged.
		return nil, &fetchError{fetchBadFormat, errors.New("the response is not a JSON key list")}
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
