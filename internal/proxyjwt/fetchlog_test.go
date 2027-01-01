package proxyjwt

import (
	"bytes"
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// captureLog returns a function that gives the lines logged since its last
// call. Call it only while no fetch is running.
func captureLog(t *testing.T) func() []string {
	t.Helper()
	var out bytes.Buffer
	writer, flags := log.Writer(), log.Flags()
	log.SetOutput(&out)
	log.SetFlags(0)
	t.Cleanup(func() {
		log.SetOutput(writer)
		log.SetFlags(flags)
	})
	return func() []string {
		defer out.Reset()
		if out.Len() == 0 {
			return nil
		}
		return strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	}
}

// dialError makes every connection of the client fail.
func dialError(client *http.Client, err error) {
	client.Transport = &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: err}
	}}
}

// answerRaw answers with text that need not be HTTP, and closes the connection.
func answerRaw(t *testing.T, text string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if !assert.NoError(t, err) {
			return
		}
		_, _ = conn.Write([]byte(text))
		_ = conn.Close()
	}
}

// Every URL here has a user, a password, a path and a query, and every answer
// has the word "secret" where it can. None of them may reach the log.
func TestKeySet_LogsWhyAFetchFailed(t *testing.T) {
	for _, tt := range []struct {
		name  string
		setup func(s *jwksServer, client *http.Client)
		cause string
	}{
		{"DNS", func(_ *jwksServer, client *http.Client) {
			dialError(client, &net.DNSError{Err: "no such host", Name: "proxy.example.com", IsNotFound: true})
		}, "DNS: lookup proxy.example.com: no such host"},
		{"certificate", func(_ *jwksServer, client *http.Client) {
			client.Transport.(*http.Transport).TLSClientConfig.RootCAs = x509.NewCertPool()
		}, "certificate: x509: certificate signed by unknown authority"},
		{"refused connection", func(_ *jwksServer, client *http.Client) {
			dialError(client, errors.New("connection refused"))
		}, "connection: dial tcp: connection refused"},
		{"closed connection", func(s *jwksServer, _ *http.Client) { s.respondWith(answerRaw(t, "")) },
			"connection: closed before the answer was complete"},
		{"status", func(s *jwksServer, _ *http.Client) { s.respondStatus(http.StatusBadGateway) },
			"the server answered 502"},
		{"size", func(s *jwksServer, _ *http.Client) { s.respondBody(strings.Repeat("secret", 1<<20)) },
			"the response is larger than 1048576 bytes"},
		{"not JSON", func(s *jwksServer, _ *http.Client) { s.respondBody("~secret~") },
			"the response is not a JSON key list"},
		{"JSON of another kind", func(s *jwksServer, _ *http.Client) { s.respondBody(`{"keys":"secret"}`) },
			"the response is not a JSON key list"},
		{"JSON without keys", func(s *jwksServer, _ *http.Client) { s.respondBody(`{"message":"secret"}`) },
			`the response has no "keys" list`},
		{"no usable key", func(s *jwksServer, _ *http.Client) { s.respondBody(`{"keys":["secret"]}`) },
			"the list has no public signing key"},
		{"redirect to http", func(s *jwksServer, _ *http.Client) {
			s.respondWith(http.RedirectHandler("http://proxy.example.com/secret?token=secret", http.StatusFound).ServeHTTP)
		}, "redirect: the URL must use https"},
		{"endless redirects", func(s *jwksServer, _ *http.Client) {
			s.respondWith(http.RedirectHandler("/secret?token=secret", http.StatusFound).ServeHTTP)
		}, "redirect: stopped after 10 redirects"},
		// The texts of these errors repeat what the server sent.
		{"redirect that can't be read", func(s *jwksServer, _ *http.Client) {
			s.respondWith(answerRaw(t, "HTTP/1.1 302 Found\r\nLocation: https://secret:secret/\r\n\r\n"))
		}, "the server did not give a usable HTTP answer"},
		{"not HTTP", func(s *jwksServer, _ *http.Client) { s.respondWith(answerRaw(t, "secret secret\r\n\r\n")) },
			"the server did not give a usable HTTP answer"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			logged := captureLog(t)
			server := newJWKSServer(t)
			// A copy, because the cases change the transport.
			client := server.client()
			client.Transport = client.Transport.(*http.Transport).Clone()
			tt.setup(server, client)
			address, err := url.Parse(server.URL)
			require.NoError(t, err)
			ks := newKeySet("https://secret-user:secret-password@"+address.Host+"/secret/path?secret=query",
				client, newFakeClock().now, newFetchLog())
			token := newTestKey(t, jose.ES256, "key-1").sign(t, testPayload)

			requireUnavailable(t, ks, token)

			lines := logged()
			require.Len(t, lines, 1)
			assert.Equal(t, fmt.Sprintf("Failed to fetch the signing keys from %q: %s", address.Host, tt.cause), lines[0])

			// A request that meets the 30-second limit says nothing about it.
			requireUnavailable(t, ks, token)
			assert.Empty(t, logged())
		})
	}
}

func TestKeySet_LogsATimeout(t *testing.T) {
	for name, answer := range map[string]string{
		"without an answer": "",
		"in the body":       "HTTP/1.1 200 OK\r\nContent-Length: 100\r\n\r\n{",
	} {
		t.Run(name, func(t *testing.T) {
			logged := captureLog(t)
			server := newJWKSServer(t)
			done := make(chan struct{})
			t.Cleanup(func() { close(done) })
			server.respondWith(func(w http.ResponseWriter, _ *http.Request) {
				conn, _, err := w.(http.Hijacker).Hijack()
				if assert.NoError(t, err) {
					_, _ = conn.Write([]byte(answer))
					<-done
					_ = conn.Close()
				}
			})
			client := server.client()
			client.Timeout = 200 * time.Millisecond
			ks := newKeySet(server.URL, client, newFakeClock().now, newFetchLog())

			requireUnavailable(t, ks, newTestKey(t, jose.ES256, "key-1").sign(t, testPayload))

			lines := logged()
			require.Len(t, lines, 1)
			assert.Contains(t, lines[0], ": timeout: no complete answer in time")
		})
	}
}

// A certificate can have any text in its names, such as a line break that
// starts a false log entry.
func TestFailureCause_HasNoHiddenCharacters(t *testing.T) {
	err := &fetchError{fetchUnreachable, &net.DNSError{Err: "no such host", Name: "a\nb\x1b\u202e"}}
	assert.Equal(t, "DNS: lookup a?b??: no such host", failureCause(err))
}

func TestKeySet_LogsAFailedBackgroundFetchOncePerInterval(t *testing.T) {
	logged := captureLog(t)
	key := newTestKey(t, jose.ES256, "key-1")
	server := newJWKSServer(t, key)
	ks, clock := newTestKeySet(server)
	raw := key.sign(t, testPayload)
	verify := func() {
		requireVerifies(t, ks, raw)
		waitForFetch(t, ks)
	}
	verify()
	assert.Empty(t, logged(), "a fetch that works is not logged")

	server.respondStatus(http.StatusBadGateway)
	clock.advance(time.Hour)
	verify()
	assert.Len(t, logged(), 1)

	clock.advance(29 * time.Second)
	verify()
	assert.Empty(t, logged())

	clock.advance(time.Second)
	verify()
	assert.Len(t, logged(), 1)

	server.respondWith(nil)
	clock.advance(30 * time.Second)
	verify()
	assert.Empty(t, logged())
}

// A test fetches without a limit, so only the log can keep to one line.
func TestProbe_SharesTheLogLimit(t *testing.T) {
	logged := captureLog(t)
	key := newTestKey(t, jose.ES256, "key-1")
	server, other := newJWKSServer(t), newJWKSServer(t)
	v, clock := newTestVerifier(server)
	server.respondStatus(http.StatusBadGateway)
	other.respondStatus(http.StatusBadGateway)
	token := headers(testHeader, key.signClaims(t, nil))
	probe := func(s *jwksServer) {
		assert.Equal(t, "bad_status", v.Probe(context.Background(), token, testProvider(s)).KeysError)
	}

	probe(server)
	assert.Len(t, logged(), 1)
	probe(server)
	_ = requireRefused(t, v, token, []Provider{testProvider(server)}, ErrKeysUnavailable)
	assert.EqualValues(t, 3, server.requests.Load())
	assert.Empty(t, logged(), "the same URL within the interval")

	probe(other)
	assert.Len(t, logged(), 1, "another URL")

	clock.advance(30 * time.Second)
	probe(server)
	assert.Len(t, logged(), 1)
}

// The limit counts from when fetches start. Otherwise a fetch that took 5
// seconds to fail would hide the next failure.
func TestKeySet_LogsEachOfTwoSlowFailures(t *testing.T) {
	logged := captureLog(t)
	server := newJWKSServer(t)
	ks, clock := newTestKeySet(server)
	server.respondWith(func(w http.ResponseWriter, _ *http.Request) {
		clock.advance(5 * time.Second)
		w.WriteHeader(http.StatusBadGateway)
	})
	token := newTestKey(t, jose.ES256, "key-1").sign(t, testPayload)

	requireUnavailable(t, ks, token)
	clock.advance(25 * time.Second)
	requireUnavailable(t, ks, token)

	assert.Len(t, logged(), 2)
}

// Owners can try out any number of URLs.
func TestFetchLog_ForgetsOldURLs(t *testing.T) {
	_ = captureLog(t)
	l, clock := newFetchLog(), newFakeClock()
	for i := range 100 {
		l.failed(fmt.Sprintf("https://%d.example.com", i), clock.now(), errors.New("failed"))
		clock.advance(time.Second)
	}
	assert.Len(t, l.last, 30)
}
