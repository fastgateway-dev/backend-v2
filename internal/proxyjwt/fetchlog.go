package proxyjwt

import (
	"crypto/tls"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// fetchLog writes failed fetches to the server log, at most once per JWKS URL
// in each fetchInterval. All key sets of a Verifier share one, because Probe
// fetches with a key set of its own and without a limit.
type fetchLog struct {
	mu   sync.Mutex
	last map[string]time.Time // by URL: when the latest logged fetch started
}

func newFetchLog() *fetchLog {
	return &fetchLog{last: map[string]time.Time{}}
}

// failed logs why the fetch of jwksURL that started at a time failed.
func (l *fetchLog) failed(jwksURL string, started time.Time, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for other, last := range l.last {
		if started.Sub(last) >= fetchInterval {
			delete(l.last, other)
		}
	}
	if _, recent := l.last[jwksURL]; recent {
		return
	}
	l.last[jwksURL] = started
	log.Printf("Failed to fetch the signing keys from %q: %s", hostOf(jwksURL), failureCause(err))
}

// hostOf returns the host and port of a URL. The rest can hold a secret.
func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "an invalid URL"
	}
	return u.Host
}

// failureCause describes an error of fetchKeys for the log.
func failureCause(err error) string {
	var fetchErr *fetchError
	if !errors.As(err, &fetchErr) {
		return "unknown"
	}
	cause := fetchErr.Err.Error()
	if fetchErr.Kind == fetchUnreachable {
		cause = unreachableCause(fetchErr.Err)
	}
	// The names in a certificate are any text the server likes.
	return strings.Map(func(r rune) rune {
		if IsInvisible(r) {
			return '?'
		}
		return r
	}, cause)
}

// unreachableCause describes why there was no answer. It uses the text of an
// error only when that is known to be safe: net/http's own errors can repeat a
// URL or what the server sent.
func unreachableCause(err error) string {
	var (
		dns     *net.DNSError
		cert    *tls.CertificateVerificationError
		timeout interface{ Timeout() bool }
		network *net.OpError
		record  tls.RecordHeaderError
	)
	switch {
	case errors.Is(err, errNotHTTPS):
		return "redirect: " + errNotHTTPS.Error()
	case errors.Is(err, errTooManyRedirects):
		return "redirect: " + errTooManyRedirects.Error()
	case errors.As(err, &dns):
		return "DNS: " + dns.Error()
	case errors.As(err, &cert):
		return "certificate: " + cert.Err.Error()
	case errors.As(err, &timeout) && timeout.Timeout():
		return "timeout: no complete answer in time"
	case errors.As(err, &network):
		return "connection: " + network.Error()
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "connection: closed before the answer was complete"
	case errors.Is(err, http.ErrSchemeMismatch), errors.As(err, &record):
		return "TLS: the server does not use HTTPS"
	}
	return "the server did not give a usable HTTP answer"
}
