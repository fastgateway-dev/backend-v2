package proxyjwt

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/go-jose/go-jose/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testPayload = `{"sub":"alice"}`

var _ oidc.KeySet = (*keySet)(nil)

func newTestKeySet(s *jwksServer) (*keySet, *fakeClock) {
	clock := newFakeClock()
	return newKeySet(s.URL, s.client(), clock.now, newFetchLog()), clock
}

func requireVerifies(t *testing.T, ks *keySet, raw string) {
	t.Helper()
	payload, err := ks.VerifySignature(context.Background(), raw)
	require.NoError(t, err)
	require.Equal(t, testPayload, string(payload))
}

// requireInvalid checks that the token itself was refused, not the keys.
func requireInvalid(t *testing.T, ks *keySet, raw string) {
	t.Helper()
	payload, err := ks.VerifySignature(context.Background(), raw)
	require.Error(t, err)
	require.NotErrorIs(t, err, ErrKeysUnavailable)
	require.Nil(t, payload)
}

func requireUnavailable(t *testing.T, ks *keySet, raw string) {
	t.Helper()
	payload, err := ks.VerifySignature(context.Background(), raw)
	require.ErrorIs(t, err, ErrKeysUnavailable)
	require.Nil(t, payload)
}

type verifyResult struct {
	payload []byte
	err     error
}

// verifyAsync verifies in the background. The channel gets the one result.
func verifyAsync(ctx context.Context, ks *keySet, raw string) <-chan verifyResult {
	done := make(chan verifyResult, 1)
	go func() {
		payload, err := ks.VerifySignature(ctx, raw)
		done <- verifyResult{payload, err}
	}()
	return done
}

// receive fails the test instead of blocking forever when nothing arrives.
func receive[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
		panic("unreachable")
	}
}

func TestKeySet_VerifiesEveryAcceptedAlgorithm(t *testing.T) {
	require.Equal(t, []jose.SignatureAlgorithm{
		jose.RS256, jose.RS384, jose.RS512,
		jose.PS256, jose.PS384, jose.PS512,
		jose.ES256, jose.ES384, jose.ES512,
		jose.EdDSA,
	}, signatureAlgorithms)

	for _, alg := range signatureAlgorithms {
		t.Run(string(alg), func(t *testing.T) {
			key := newTestKey(t, alg, "key-1")
			server := newJWKSServer(t, key)
			ks, _ := newTestKeySet(server)

			requireVerifies(t, ks, key.sign(t, testPayload))
			requireVerifies(t, ks, key.withKid("").sign(t, testPayload))
			assert.EqualValues(t, 1, server.requests.Load())
		})
	}
}

func TestKeySet_TokenWithoutKidFindsTheRightKey(t *testing.T) {
	first, second := newTestKey(t, jose.ES256, "key-1"), newTestKey(t, jose.ES256, "key-2")
	ks, _ := newTestKeySet(newJWKSServer(t, first, second))

	requireVerifies(t, ks, second.withKid("").sign(t, testPayload))
}

func TestKeySet_RefusesOtherAlgorithmsWithoutAFetch(t *testing.T) {
	hmacKey := newTestKey(t, jose.HS256, "key-1")
	server := newJWKSServer(t, hmacKey)
	ks, _ := newTestKeySet(server)

	// {"alg":"none","kid":"key-1"} . {"sub":"alice"} . no signature
	unsigned := "eyJhbGciOiJub25lIiwia2lkIjoia2V5LTEifQ.eyJzdWIiOiJhbGljZSJ9."

	requireInvalid(t, ks, hmacKey.sign(t, testPayload))
	requireInvalid(t, ks, unsigned)
	requireInvalid(t, ks, "not a token")
	requireInvalid(t, ks, "")
	assert.Zero(t, server.requests.Load())
}

func TestKeySet_RefusesJSONSerialization(t *testing.T) {
	key := newTestKey(t, jose.ES256, "key-1")
	server := newJWKSServer(t, key)
	ks, _ := newTestKeySet(server)

	parts := strings.Split(key.sign(t, testPayload), ".")
	requireInvalid(t, ks, fmt.Sprintf(`{"protected":%q,"payload":%q,"signature":%q}`, parts[0], parts[1], parts[2]))
	assert.Zero(t, server.requests.Load())
}

func TestKeySet_RotationIsSeenAfterTheInterval(t *testing.T) {
	oldKey, newKey := newTestKey(t, jose.ES256, "old"), newTestKey(t, jose.ES256, "new")
	server := newJWKSServer(t, oldKey)
	ks, clock := newTestKeySet(server)
	requireVerifies(t, ks, oldKey.sign(t, testPayload))

	server.setKeys(newKey)
	// Nobody has looked for the new key yet, so it must not be called invalid.
	clock.advance(30*time.Second - time.Nanosecond)
	requireUnavailable(t, ks, newKey.sign(t, testPayload))
	assert.EqualValues(t, 1, server.requests.Load())

	clock.advance(time.Nanosecond)
	requireVerifies(t, ks, newKey.sign(t, testPayload))
	assert.EqualValues(t, 2, server.requests.Load())

	// The old key is gone from the list, so it is no longer trusted. Only the
	// next fetch can say that it is invalid.
	requireUnavailable(t, ks, oldKey.sign(t, testPayload))
	clock.advance(30 * time.Second)
	requireInvalid(t, ks, oldKey.sign(t, testPayload))
	assert.EqualValues(t, 3, server.requests.Load())
}

// waitingContext reports each call to Done. The key set makes one per request,
// when the request starts to wait for its turn to fetch.
type waitingContext struct {
	context.Context
	waiting chan struct{}
}

func (c waitingContext) Done() <-chan struct{} {
	c.waiting <- struct{}{}
	return c.Context.Done()
}

func TestKeySet_ConcurrentUnknownKidsShareOneFetch(t *testing.T) {
	served, attacker := newTestKey(t, jose.ES256, "key-1"), newTestKey(t, jose.ES256, "")
	server := newJWKSServer(t, served)
	started, release := server.hang(t)
	ks, clock := newTestKeySet(server)

	ctx := waitingContext{context.Background(), make(chan struct{}, 50)}
	var results []<-chan verifyResult
	for i := range 50 {
		raw := attacker.withKid(fmt.Sprintf("random-%d", i)).sign(t, testPayload)
		results = append(results, verifyAsync(ctx, ks, raw))
	}
	receive(t, started, "the fetch to start")
	for range results {
		receive(t, ctx.waiting, "every request to wait")
	}
	release()

	for _, result := range results {
		got := receive(t, result, "a verification")
		require.Error(t, got.err)
		require.NotErrorIs(t, got.err, ErrKeysUnavailable)
	}
	clock.advance(29 * time.Second)
	requireUnavailable(t, ks, attacker.withKid("random-late").sign(t, testPayload))
	assert.EqualValues(t, 1, server.requests.Load())
}

func TestKeySet_WaitersUseTheFetchTheyWaitedFor(t *testing.T) {
	key := newTestKey(t, jose.ES256, "key-1")
	server := newJWKSServer(t, key)
	started, release := server.hang(t)
	ks, clock := newTestKeySet(server)
	raw := key.sign(t, testPayload)

	var results []<-chan verifyResult
	for range 20 {
		results = append(results, verifyAsync(context.Background(), ks, raw))
	}
	receive(t, started, "the fetch to start")
	clock.advance(30 * time.Second) // the limit alone would allow another fetch
	release()

	for _, result := range results {
		require.NoError(t, receive(t, result, "a verification").err)
	}
	assert.EqualValues(t, 1, server.requests.Load())
}

func TestKeySet_CachedKeyDoesNotWaitForAFetch(t *testing.T) {
	cached, other := newTestKey(t, jose.ES256, "key-1"), newTestKey(t, jose.ES256, "key-2")
	server := newJWKSServer(t, cached)
	ks, clock := newTestKeySet(server)
	requireVerifies(t, ks, cached.sign(t, testPayload))

	clock.advance(30 * time.Second)
	started, release := server.hang(t)
	pending := verifyAsync(context.Background(), ks, other.sign(t, testPayload))
	receive(t, started, "the fetch to start")

	got := receive(t, verifyAsync(context.Background(), ks, cached.sign(t, testPayload)), "the cached key")
	require.NoError(t, got.err)
	select {
	case <-pending:
		t.Fatal("the fetch ended before it was released")
	default:
	}

	release()
	require.Error(t, receive(t, pending, "the unknown key").err)
}

func TestKeySet_ServerDown(t *testing.T) {
	cached, unknown := newTestKey(t, jose.ES256, "key-1"), newTestKey(t, jose.ES256, "key-2")
	server := newJWKSServer(t, cached)
	ks, clock := newTestKeySet(server)
	requireVerifies(t, ks, cached.sign(t, testPayload))

	server.respondStatus(http.StatusBadGateway)
	clock.advance(30 * time.Second)
	_, err := ks.VerifySignature(context.Background(), unknown.sign(t, testPayload))
	require.ErrorIs(t, err, ErrKeysUnavailable)
	var fetchErr *fetchError
	require.ErrorAs(t, err, &fetchErr)
	assert.Equal(t, "bad_status", fetchErr.Kind)
	assert.EqualValues(t, 2, server.requests.Load())

	requireVerifies(t, ks, cached.sign(t, testPayload))

	// A failed attempt counts for the limit too, even once the server is back.
	server.respondWith(nil)
	server.setKeys(cached, unknown)
	clock.advance(29 * time.Second)
	requireUnavailable(t, ks, unknown.sign(t, testPayload))
	assert.EqualValues(t, 2, server.requests.Load())

	clock.advance(time.Second)
	requireVerifies(t, ks, unknown.sign(t, testPayload))
	assert.EqualValues(t, 3, server.requests.Load())
}

func TestKeySet_ServerDownFromTheStart(t *testing.T) {
	key := newTestKey(t, jose.ES256, "key-1")
	server := newJWKSServer(t, key)
	server.respondStatus(http.StatusInternalServerError)
	ks, _ := newTestKeySet(server)

	requireUnavailable(t, ks, key.sign(t, testPayload))
	requireUnavailable(t, ks, key.sign(t, testPayload))
	assert.EqualValues(t, 1, server.requests.Load())
}

func TestKeySet_EmptyListKeepsTheCachedKeys(t *testing.T) {
	cached, unknown := newTestKey(t, jose.ES256, "key-1"), newTestKey(t, jose.ES256, "key-2")
	server := newJWKSServer(t, cached)
	ks, clock := newTestKeySet(server)
	requireVerifies(t, ks, cached.sign(t, testPayload))

	server.setKeys()
	clock.advance(30 * time.Second)
	requireUnavailable(t, ks, unknown.sign(t, testPayload))
	requireVerifies(t, ks, cached.sign(t, testPayload))
}

func TestKeySet_UnknownKeyWithServerUpIsInvalid(t *testing.T) {
	served, other := newTestKey(t, jose.ES256, "key-1"), newTestKey(t, jose.ES256, "key-2")
	server := newJWKSServer(t, served)
	ks, clock := newTestKeySet(server)

	requireInvalid(t, ks, other.sign(t, testPayload))
	clock.advance(30 * time.Second)
	requireInvalid(t, ks, other.withKid("").sign(t, testPayload))
	assert.EqualValues(t, 2, server.requests.Load())
}

func TestKeySet_FailedFetchAfterASuccessIsNotInvalid(t *testing.T) {
	served, other := newTestKey(t, jose.ES256, "key-1"), newTestKey(t, jose.ES256, "key-2")
	server := newJWKSServer(t, served)
	ks, clock := newTestKeySet(server)
	requireInvalid(t, ks, other.sign(t, testPayload))

	// The earlier fetch did not list the key, but that was 30 seconds ago.
	server.respondStatus(http.StatusBadGateway)
	clock.advance(30 * time.Second)
	requireUnavailable(t, ks, other.sign(t, testPayload))
	assert.EqualValues(t, 2, server.requests.Load())
}

func TestKeySet_MalformedTokenErrorHasNoTokenContent(t *testing.T) {
	ks, _ := newTestKeySet(newJWKSServer(t))
	encode := base64.RawURLEncoding.EncodeToString

	for _, header := range []string{
		`{"alg":"` + strings.Repeat("attacker", 1000) + `"}`,
		`{"alg":"ES256","kid":{"attacker":1}}`,
		`attacker`,
	} {
		_, err := ks.VerifySignature(context.Background(), encode([]byte(header))+"."+encode([]byte(testPayload))+".AA")
		require.EqualError(t, err, "malformed token")
		require.Nil(t, errors.Unwrap(err))
	}
}

func TestKeySet_KnownKidWithWrongSignatureIsFinal(t *testing.T) {
	served, forger := newTestKey(t, jose.ES256, "key-1"), newTestKey(t, jose.ES256, "key-1")
	server := newJWKSServer(t, served)
	ks, clock := newTestKeySet(server)
	requireVerifies(t, ks, served.sign(t, testPayload))

	clock.advance(59 * time.Minute) // the 30-second limit would allow a fetch
	requireInvalid(t, ks, forger.sign(t, testPayload))
	assert.EqualValues(t, 1, server.requests.Load())
}

func TestKeySet_KnownKidWithWrongSignatureIsFinalWhenTheKeysAreOld(t *testing.T) {
	served, forger := newTestKey(t, jose.ES256, "key-1"), newTestKey(t, jose.ES256, "key-1")
	server := newJWKSServer(t, served)
	ks, clock := newTestKeySet(server)
	requireVerifies(t, ks, served.sign(t, testPayload))

	clock.advance(60 * time.Minute)
	started, release := server.hang(t)
	got := receive(t, verifyAsync(context.Background(), ks, forger.sign(t, testPayload)), "the refusal during the fetch")
	require.ErrorIs(t, got.err, errBadSignature)
	require.NotErrorIs(t, got.err, ErrKeysUnavailable)

	receive(t, started, "the fetch to start")
	release()
	waitForFetch(t, ks)
	assert.EqualValues(t, 2, server.requests.Load())
}

func TestKeySet_TokenWithoutKidMayRefetch(t *testing.T) {
	oldKey, newKey := newTestKey(t, jose.ES256, "old"), newTestKey(t, jose.ES256, "new")
	server := newJWKSServer(t, oldKey)
	ks, clock := newTestKeySet(server)
	requireVerifies(t, ks, oldKey.sign(t, testPayload))

	server.setKeys(newKey)
	clock.advance(30 * time.Second)
	requireVerifies(t, ks, newKey.withKid("").sign(t, testPayload))
	assert.EqualValues(t, 2, server.requests.Load())
}

func TestKeySet_CancelledRequestDoesNotFailTheFetch(t *testing.T) {
	key := newTestKey(t, jose.ES256, "key-1")
	server := newJWKSServer(t, key)
	started, release := server.hang(t)
	ks, _ := newTestKeySet(server)
	raw := key.sign(t, testPayload)

	ctx, cancel := context.WithCancel(context.Background())
	first := verifyAsync(ctx, ks, raw)
	receive(t, started, "the fetch to start")
	other := verifyAsync(context.Background(), ks, raw)
	cancel()

	// Whoever waits behind the fetch stops waiting when their request ends.
	waiter := receive(t, verifyAsync(ctx, ks, raw), "the cancelled waiter")
	require.ErrorIs(t, waiter.err, ErrKeysUnavailable)
	require.ErrorIs(t, waiter.err, context.Canceled)

	release()
	got := receive(t, other, "the other request")
	require.NoError(t, got.err)
	require.Equal(t, testPayload, string(got.payload))
	receive(t, first, "the cancelled request")
	assert.EqualValues(t, 1, server.requests.Load())
}

func TestKeySet_HangingServerTimesOut(t *testing.T) {
	key := newTestKey(t, jose.ES256, "key-1")
	server := newJWKSServer(t, key)
	_, release := server.hang(t)
	client := server.client()
	client.Timeout = 50 * time.Millisecond
	clock := newFakeClock()
	ks := newKeySet(server.URL, client, clock.now, newFetchLog())

	requireUnavailable(t, ks, key.sign(t, testPayload))

	// The fetch lock was released, so the key set recovers.
	release()
	client.Timeout = fetchTimeout
	clock.advance(30 * time.Second)
	requireVerifies(t, ks, key.sign(t, testPayload))
}

// waitForFetch returns once no fetch is running. A background fetch takes the
// lock before VerifySignature returns, so this cannot miss one.
func waitForFetch(t *testing.T, ks *keySet) {
	t.Helper()
	select {
	case ks.fetchLock <- struct{}{}:
		<-ks.fetchLock
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for the fetch to end")
	}
}

func TestKeySet_WithdrawnKeyIsRefusedAfterTheHourlyFetch(t *testing.T) {
	withdrawn, current := newTestKey(t, jose.ES256, "withdrawn"), newTestKey(t, jose.ES256, "current")
	server := newJWKSServer(t, withdrawn, current)
	ks, clock := newTestKeySet(server)
	raw := withdrawn.sign(t, testPayload)
	requireVerifies(t, ks, raw)
	server.setKeys(current)

	clock.advance(59 * time.Minute)
	requireVerifies(t, ks, raw)
	waitForFetch(t, ks)
	assert.EqualValues(t, 1, server.requests.Load())

	// The token that starts the fetch is still judged by the cached keys.
	clock.advance(time.Minute)
	requireVerifies(t, ks, raw)
	waitForFetch(t, ks)
	assert.EqualValues(t, 2, server.requests.Load())

	// It is refused from now on, and called invalid once a fetch of its own
	// has confirmed that.
	requireUnavailable(t, ks, raw)
	requireVerifies(t, ks, current.sign(t, testPayload))
	clock.advance(30 * time.Second)
	requireInvalid(t, ks, raw)
	assert.EqualValues(t, 3, server.requests.Load())

	// The hour starts again with the new list.
	clock.advance(59 * time.Minute)
	requireVerifies(t, ks, current.sign(t, testPayload))
	waitForFetch(t, ks)
	assert.EqualValues(t, 3, server.requests.Load())
}

func TestKeySet_FailedHourlyFetchKeepsTheKeys(t *testing.T) {
	key := newTestKey(t, jose.ES256, "key-1")
	server := newJWKSServer(t, key)
	ks, clock := newTestKeySet(server)
	raw := key.sign(t, testPayload)
	requireVerifies(t, ks, raw)

	server.respondStatus(http.StatusBadGateway)
	clock.advance(time.Hour)
	requireVerifies(t, ks, raw)
	waitForFetch(t, ks)
	assert.EqualValues(t, 2, server.requests.Load())

	// The keys are still old, but the next attempt waits its 30 seconds.
	clock.advance(29 * time.Second)
	requireVerifies(t, ks, raw)
	waitForFetch(t, ks)
	assert.EqualValues(t, 2, server.requests.Load())

	clock.advance(time.Second)
	requireVerifies(t, ks, raw)
	waitForFetch(t, ks)
	assert.EqualValues(t, 3, server.requests.Load())
	requireVerifies(t, ks, raw)
}

func TestKeySet_ConcurrentTokensShareOneHourlyFetchWithoutWaiting(t *testing.T) {
	key := newTestKey(t, jose.ES256, "key-1")
	server := newJWKSServer(t, key)
	ks, clock := newTestKeySet(server)
	raw := key.sign(t, testPayload)
	requireVerifies(t, ks, raw)

	clock.advance(time.Hour)
	started, release := server.hang(t)
	var results []<-chan verifyResult
	for range 50 {
		results = append(results, verifyAsync(context.Background(), ks, raw))
	}
	// The fetch hangs until release, so a token that waited for it would not
	// get here.
	for _, result := range results {
		require.NoError(t, receive(t, result, "a verification").err)
	}
	receive(t, started, "the fetch to start")

	// The limit would allow another attempt now, but one is still running.
	clock.advance(30 * time.Second)
	require.NoError(t, receive(t, verifyAsync(context.Background(), ks, raw), "a late verification").err)

	release()
	waitForFetch(t, ks)
	assert.EqualValues(t, 2, server.requests.Load())
}

func TestKeySet_HourlyFetchOutlivesItsRequestButNotTheTimeout(t *testing.T) {
	key := newTestKey(t, jose.ES256, "key-1")
	server := newJWKSServer(t, key)
	client := server.client()
	clock := newFakeClock()
	ks := newKeySet(server.URL, client, clock.now, newFetchLog())
	raw := key.sign(t, testPayload)
	requireVerifies(t, ks, raw)
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()

	clock.advance(time.Hour)
	_, err := ks.VerifySignature(cancelled, raw)
	require.NoError(t, err)
	waitForFetch(t, ks)
	require.NoError(t, ks.lastErr)
	require.EqualValues(t, 2, server.requests.Load())

	client.Timeout = 50 * time.Millisecond
	server.hang(t) // never released by the test itself
	clock.advance(time.Hour)
	requireVerifies(t, ks, raw)
	waitForFetch(t, ks)
	require.Error(t, ks.lastErr)
	requireVerifies(t, ks, raw)
}

func TestNewKeySet_PanicsOnAMissingDependency(t *testing.T) {
	assert.PanicsWithValue(t,
		"proxyjwt.newKeySet: missing required dependency: url, client, now, failures",
		func() { newKeySet("", nil, nil, nil) })
	// Without a timeout, a hanging server would hold the fetch lock forever.
	assert.PanicsWithValue(t,
		"proxyjwt.newKeySet: missing required dependency: client.Timeout",
		func() { newKeySet("https://proxy.example.com/jwks", &http.Client{}, time.Now, newFetchLog()) })
}

func TestNewHTTPClient_TimesOutAfterFiveSeconds(t *testing.T) {
	assert.Equal(t, 5*time.Second, newHTTPClient().Timeout)
}

func TestFetchKeys_Errors(t *testing.T) {
	symmetric := newTestKey(t, jose.HS256, "hmac")
	encryption := newTestKey(t, jose.RS256, "enc")
	encryption.use = "enc"
	usable := newTestKey(t, jose.ES256, "key-1")
	usableList, err := json.Marshal(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{usable.jwk()}})
	require.NoError(t, err)
	privateList, err := json.Marshal(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: usable.private, KeyID: "private"}}})
	require.NoError(t, err)

	tests := []struct {
		name  string
		setup func(s *jwksServer)
		kind  string
	}{
		{"500", func(s *jwksServer) { s.respondStatus(http.StatusInternalServerError) }, "bad_status"},
		{"404", func(s *jwksServer) { s.respondStatus(http.StatusNotFound) }, "bad_status"},
		{"HTML", func(s *jwksServer) { s.respondBody("<html>Sign in</html>") }, "bad_format"},
		{"JSON that is not a key list", func(s *jwksServer) { s.respondBody(`{"message":"ok"}`) }, "bad_format"},
		// Valid JSON with a usable key, so only its size can be the problem.
		{"2 MiB", func(s *jwksServer) { s.respondBody(string(usableList) + strings.Repeat(" ", 2<<20)) }, "bad_format"},
		{"empty list", func(s *jwksServer) { s.setKeys() }, "no_keys"},
		{"only symmetric keys", func(s *jwksServer) { s.setKeys(symmetric) }, "no_keys"},
		{"only encryption keys", func(s *jwksServer) { s.setKeys(encryption) }, "no_keys"},
		{"only private keys", func(s *jwksServer) { s.respondBody(string(privateList)) }, "no_keys"},
		{"only unsupported keys", func(s *jwksServer) { s.respondBody(`{"keys":[{"kty":"new"},"text"]}`) }, "no_keys"},
		{"endless redirects", func(s *jwksServer) {
			s.respondWith(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/again", http.StatusFound) })
		}, "unreachable"},
		{"closed server", func(s *jwksServer) { s.Close() }, "unreachable"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := newJWKSServer(t)
			tt.setup(server)
			requireFetchError(t, server.client(), server.URL, tt.kind)
		})
	}
}

func requireFetchError(t *testing.T, client *http.Client, url, kind string) {
	t.Helper()
	keys, err := fetchKeys(context.Background(), client, url)
	var fetchErr *fetchError
	require.ErrorAs(t, err, &fetchErr)
	require.Equal(t, kind, fetchErr.Kind, "error: %v", err)
	require.Error(t, fetchErr.Err)
	require.Nil(t, keys)
}

func TestFetchKeys_RefusesPlainHTTP(t *testing.T) {
	plain := &jwksServer{}
	plain.setKeys(newTestKey(t, jose.ES256, "key-1"))
	plain.Server = httptest.NewServer(http.HandlerFunc(plain.serve))
	t.Cleanup(plain.Close)

	requireFetchError(t, plain.client(), plain.URL, "unreachable")

	redirecting := newJWKSServer(t)
	redirecting.respondWith(http.RedirectHandler(plain.URL, http.StatusFound).ServeHTTP)
	requireFetchError(t, redirecting.client(), redirecting.URL, "unreachable")

	assert.Zero(t, plain.requests.Load())
}

func TestFetchKeys_FollowsARedirectToHTTPS(t *testing.T) {
	server := newJWKSServer(t, newTestKey(t, jose.ES256, "key-1"))
	redirecting := newJWKSServer(t)
	redirecting.respondWith(http.RedirectHandler(server.URL, http.StatusFound).ServeHTTP)

	keys, err := fetchKeys(context.Background(), redirecting.client(), redirecting.URL)
	require.NoError(t, err)
	require.Len(t, keys, 1)
}

func TestFetchKeys_KeepsTheUsableKeysOfAMixedList(t *testing.T) {
	plain, signing := newTestKey(t, jose.ES256, "plain"), newTestKey(t, jose.EdDSA, "signing")
	signing.use = "sig"
	encryption := newTestKey(t, jose.ES256, "enc")
	encryption.use = "enc"
	var entries []string
	for _, k := range []testKey{newTestKey(t, jose.HS256, "hmac"), plain, encryption, signing} {
		entry, err := json.Marshal(k.jwk())
		require.NoError(t, err)
		entries = append(entries, string(entry))
	}
	// One entry that cannot be read must not cost us the others.
	entries = append(entries, `{"kty":"EC","crv":"P-256","kid":"broken"}`)

	server := newJWKSServer(t)
	body := `{"keys":[` + strings.Join(entries, ",") + `]}`
	server.respondBody(body + strings.Repeat(" ", maxResponseBytes-len(body))) // exactly the limit

	keys, err := fetchKeys(context.Background(), server.client(), server.URL)
	require.NoError(t, err)
	require.Len(t, keys, 2)
	assert.Equal(t, "plain", keys[0].KeyID)
	assert.Equal(t, "signing", keys[1].KeyID)
}
