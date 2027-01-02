package wafcheck

import (
	"strconv"
	"strings"
	"testing"

	"github.com/corazawaf/coraza/v3"

	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/routeplan"
)

// request is what a client sends to a route that has the WAF.
type request struct {
	query, contentType, body string
	headers                  map[string]string
}

// newWAF builds the WAF that FastGateway generates for config, and checks that
// both of the builds it deploys can load it.
func newWAF(t *testing.T, config models.WafPolicyConfig) coraza.WAF {
	t.Helper()
	directives := routeplan.CorazaDirectives(&config)
	if err := Check(directives); err != nil {
		t.Fatal(err)
	}
	waf, err := coraza.NewWAF(coraza.NewWAFConfig().WithRootFS(rules{}).WithDirectives(strings.Join(directives, "\n")))
	if err != nil {
		t.Fatal(err)
	}
	return waf
}

// blocks reports whether waf stops r. The body arrives in chunks, as in Envoy.
func blocks(t *testing.T, waf coraza.WAF, r request) bool {
	t.Helper()
	tx := waf.NewTransaction()
	defer func() { _ = tx.Close() }()
	tx.ProcessConnection("203.0.113.1", 1234, "203.0.113.2", 443)
	method := "GET"
	if r.body != "" {
		method = "POST"
	}
	tx.ProcessURI("/app?"+r.query, method, "HTTP/1.1")
	headers := map[string]string{"Host": "shop.example.com", "User-Agent": "test", "Accept": "*/*"}
	if r.body != "" {
		headers["Content-Length"] = strconv.Itoa(len(r.body)) // CRS scores a POST without it
	}
	if r.contentType != "" {
		headers["Content-Type"] = r.contentType
	}
	for k, v := range r.headers {
		headers[k] = v
	}
	for k, v := range headers {
		tx.AddRequestHeader(k, v)
	}
	if tx.ProcessRequestHeaders() != nil {
		return true
	}
	for body := []byte(r.body); len(body) > 0 && tx.IsRequestBodyAccessible(); {
		n := min(len(body), 9000)
		it, _, err := tx.WriteRequestBody(body[:n])
		if err != nil {
			t.Fatal(err)
		}
		if it != nil {
			return true
		}
		body = body[n:]
	}
	it, err := tx.ProcessRequestBody()
	if err != nil {
		t.Fatal(err)
	}
	return it != nil
}
