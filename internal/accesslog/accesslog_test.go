package accesslog

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/fastgateway-dev/backend-v2/internal/crypto"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	checkout = Route{ID: uuid.New(), Name: "checkout", Kind: "httproute", Namespace: "gw", Object: "checkout-0f0f0f0f"}
	greeter  = Route{ID: uuid.New(), Name: "greeter", Kind: "grpcroute", Namespace: "gw", Object: "greeter-deadbeef"}
)

func routeScope() Scope { return Scope{Routes: []Route{checkout}} }
func domainScope() Scope {
	return Scope{Routes: []Route{checkout, greeter}, Hostname: "shop.example.com"}
}

func TestScopeMatch(t *testing.T) {
	const own = "httproute/gw/checkout-0f0f0f0f/rule/0/match/0/shop"
	wildcard := Scope{Routes: []Route{checkout}, Hostname: "*.example.com"}
	cases := []struct {
		name           string
		scope          Scope
		route, host    string
		upstream       string
		cluster        string
		wantOK         bool
		wantRt, wantCl string
	}{
		{name: "route", scope: routeScope(), route: own, host: "any", wantOK: true, wantRt: "checkout"},
		{name: "client of the route", scope: routeScope(), route: "httproute/gw/checkout-0f0f0f0f-ak-1a2b3c4d/rule/0", wantOK: true, wantRt: "checkout", wantCl: "1a2b3c4d"},
		{name: "name starts the same", scope: routeScope(), route: "httproute/gw/checkout-0f0f0f0f2/rule/0"},
		{name: "other namespace", scope: routeScope(), route: "httproute/gw2/checkout-0f0f0f0f/rule/0"},
		{name: "other kind", scope: routeScope(), route: "grpcroute/gw/checkout-0f0f0f0f/rule/0"},
		{name: "route page without a route", scope: routeScope()},
		{name: "route known from the cluster", scope: routeScope(), cluster: "httproute/gw/checkout-0f0f0f0f/rule/0", wantOK: true, wantRt: "checkout"},
		{name: "domain", scope: domainScope(), route: own, host: "shop.example.com", wantOK: true, wantRt: "checkout"},
		{name: "domain with a port and capitals", scope: domainScope(), route: own, host: "Shop.example.com:8443", wantOK: true, wantRt: "checkout"},
		{name: "no route matched", scope: domainScope(), host: "shop.example.com", wantOK: true},
		{name: "reached a backend, route unknown", scope: domainScope(), host: "shop.example.com", upstream: "10.0.0.1:80"},
		{name: "other project's route, same hostname", scope: domainScope(), route: "httproute/gw/other-00000000/rule/0", host: "shop.example.com"},
		{name: "hostname ends the same", scope: domainScope(), host: "evil-shop.example.com"},
		{name: "hostname goes on", scope: domainScope(), host: "shop.example.com.evil.test"},
		{name: "dot is not a wildcard", scope: domainScope(), host: "shopxexample.com"},
		{name: "wildcard", scope: wildcard, host: "a.b.example.com", wantOK: true},
		{name: "wildcard needs a label", scope: wildcard, host: "example.com"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// "No route" everywhere, so that only the case's own reason decides.
			rt, cl, ok := tc.scope.match(map[string]string{
				fieldFlags:     "NR",
				fieldRouteName: tc.route, fieldAuthority: tc.host, fieldUpstreamHost: tc.upstream, fieldUpstreamCluster: tc.cluster})
			assert.Equal(t, tc.wantOK, ok)
			name := ""
			if rt != nil {
				name = rt.Name
			}
			assert.Equal(t, tc.wantRt, name)
			assert.Equal(t, tc.wantCl, cl)
		})
	}
}

const testKey = "test-encryption-key-32-bytes!!!!"

func TestHideQueryValues(t *testing.T) {
	for in, want := range map[string]string{
		"/login":                "/login",
		"/login?":               "/login?",
		"/login?token=s3cret":   "/login?token=***",
		"/a?b=1&b=2&c=":         "/a?b=***&b=***&***",
		"/a?c2VjcmV0dG9rZW4=":   "/a?***",
		"/a?c2VjcmV0dG9rZQ==":   "/a?***",
		"/a?t=c2VjcmV0dG9rZQ==": "/a?t=***",
		"/a?s3cret":             "/a?***",
		"/a?x=1&s3cret&&y":      "/a?x=***&***&&***",
		"/a?token%3Ds3cret":     "/a?***",
		"/a?u=http://h/?k=v":    "/a?u=***",
		"/a?x=1;token=s3cret":   "/a?x=***",
		"/a?x=1%26token=s3cret": "/a?x=***",
	} {
		assert.Equal(t, want, hideQueryValues(in), in)
	}
}

func TestFiltersValidate(t *testing.T) {
	assert.NoError(t, Filters{Status: "5xx", Method: "GET", Path: "/a", RequestID: "x"}.Validate(false))
	assert.NoError(t, Filters{Status: "0"}.Validate(false), "a client that left before an answer")
	assert.Error(t, Filters{Path: "/login?token=s"}.Validate(false), "would find a hidden value letter by letter")
	assert.NoError(t, Filters{Path: "/login?token=s"}.Validate(true))
	for _, f := range []Filters{{Status: "6xx"}, {Status: "5x"}, {Status: "200|500"}, {Method: "GET|POST"}, {Path: "a\nb"}, {RequestID: strings.Repeat("x", 513)}} {
		assert.Error(t, f.Validate(true), "%+v", f)
	}
}

func TestEntry_UnknownFieldsOnlyWhenRevealed(t *testing.T) {
	r := Record{Time: time.Unix(1, 0), Fields: map[string]string{
		fieldPath: "/a?t=s3cret", fieldStatus: "503", fieldFlags: "UH", fieldDuration: "12",
		fieldClientAddress: "[2001:db8::1]:443", "authorization": "Bearer s3cret", fieldAuthority: "h",
	}}
	e := r.entry(&checkout, "", false)
	assert.NotContains(t, fmt.Sprintf("%+v", e), "s3cret")
	assert.Equal(t, "No healthy backend", e.Reason)
	assert.Equal(t, "2001:db8::1", e.ClientIP)
	assert.Equal(t, 503, e.Status)
	e = r.entry(&checkout, "", true)
	assert.Equal(t, "/a?t=s3cret", e.Path)
	assert.Equal(t, map[string]string{"authorization": "Bearer s3cret"}, e.OtherFields)
}

func TestReason(t *testing.T) {
	for _, tc := range []struct {
		status         int
		flags, details string
		want           string
	}{
		{200, "", "via_upstream", ""},
		{500, "", "via_upstream", "Returned by the backend"},
		{401, "", "jwt_authn_access_denied{Jwt_is_missing}", "JWT rejected"},
		{503, "UF,URX", "upstream_reset_before_response_started{connection_failure}", "Could not connect to the backend"},
		{301, "", "direct_response", "Redirected by the gateway"},
		{400, "", "something_new", ""},
	} {
		got, _ := reason(tc.status, tc.flags, tc.details)
		assert.Equal(t, tc.want, got, tc.details)
	}
	_, code := reason(400, "XX", "something_new")
	assert.Equal(t, "XX something_new", code, "an unknown code is shown as it is")
}

// memory answers like a log system: newest first, End exclusive, up to Limit.
type memory struct {
	records []Record
	queries int
}

func (m *memory) Fetch(_ context.Context, q Query) ([]Record, error) {
	m.queries++
	var out []Record
	for _, r := range newestFirst(append([]Record(nil), m.records...)) {
		if !r.Time.Before(q.Start) && r.Time.Before(q.End) && len(out) < q.Limit {
			out = append(out, r)
		}
	}
	return out, nil
}

func record(at int64, id, route string) Record {
	return Record{Time: time.Unix(0, at), Fields: map[string]string{
		fieldRequestID: id, fieldRouteName: route, fieldAuthority: "shop.example.com", fieldStatus: "200"}}
}

func TestRead_PagesWithoutGapsOrRepeats(t *testing.T) {
	const own, foreign = "httproute/gw/checkout-0f0f0f0f/rule/0", "httproute/gw/other-00000000/rule/0"
	m := &memory{}
	for i := 0; i < 350; i++ {
		// Ten requests share each timestamp; a third belongs to someone else.
		m.records = append(m.records, record(int64(1000+i/10), fmt.Sprintf("own-%d", i), own))
		if i%2 == 0 {
			m.records = append(m.records, record(int64(1000+i/10), fmt.Sprintf("foreign-%d", i), foreign))
		}
	}
	q := Query{Scope: domainScope(), Start: time.Unix(0, 900), End: time.Unix(0, 5000)}
	got := map[string]int{}
	var cur *Cursor
	pages := 0
	for {
		page, err := Read(context.Background(), m, q, cur)
		require.NoError(t, err)
		pages++
		require.Less(t, pages, 10)
		for _, e := range page.Entries {
			got[e.Details[fieldRequestID]]++
		}
		if page.Next == nil {
			break
		}
		assert.Len(t, page.Entries, PageSize)
		assert.False(t, page.Skipped)
		cur = page.Next
	}
	assert.Len(t, got, 350)
	for id, n := range got {
		assert.Equal(t, 1, n, id)
		assert.True(t, strings.HasPrefix(id, "own-"), id)
	}
}

func TestRead_ManyRequestsInOneTimestampDoNotStopIt(t *testing.T) {
	const own = "httproute/gw/checkout-0f0f0f0f/rule/0"
	m := &memory{records: []Record{record(1000, "older", own)}}
	for i := 0; i < 1000; i++ {
		m.records = append(m.records, record(2000, fmt.Sprint(i), own))
	}
	q := Query{Scope: routeScope(), Start: time.Unix(0, 900), End: time.Unix(0, 5000)}
	var cur *Cursor
	skipped := false
	for i := 0; i < 10; i++ {
		page, err := Read(context.Background(), m, q, cur)
		require.NoError(t, err)
		skipped = skipped || page.Skipped
		for _, e := range page.Entries {
			if e.Details[fieldRequestID] == "older" {
				assert.True(t, skipped, "the page must say that entries are missing")
				return
			}
		}
		require.NotNil(t, page.Next)
		cur = page.Next
	}
	t.Fatal("the older request was never reached")
}

func TestRead_StopsAfterSomeQueriesWhenAllIsForeign(t *testing.T) {
	m := &memory{}
	for i := 0; i < 2000; i++ {
		m.records = append(m.records, record(int64(1000+i), fmt.Sprint(i), "httproute/gw/other-00000000/rule/0"))
	}
	page, err := Read(context.Background(), m, Query{Scope: domainScope(), Start: time.Unix(0, 900), End: time.Unix(0, 9000)}, nil)
	require.NoError(t, err)
	assert.Empty(t, page.Entries)
	assert.NotNil(t, page.Next, "older entries may still be this domain's")
	assert.Equal(t, maxRounds, m.queries)
}

func TestCursor_CanBeNeitherReadNorMade(t *testing.T) {
	c := Cursor{Start: 1000, Last: 2000, Seen: []string{"abcdef012345"}}
	sealed, err := c.Seal(testKey)
	require.NoError(t, err)
	raw, err := base64.RawURLEncoding.DecodeString(sealed)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "abcdef012345")
	got, err := OpenCursor(sealed, testKey)
	require.NoError(t, err)
	assert.Equal(t, c, *got)

	// It can be put into a URL as it is, whatever its length.
	for i := 0; i < 200; i++ {
		c.Seen = append(c.Seen, fmt.Sprint(i)[:1])
		sealed, err := c.Seal(testKey)
		require.NoError(t, err)
		require.Equal(t, url.QueryEscape(sealed), sealed)
		got, err := OpenCursor(sealed, testKey)
		if len(c.Seen) > maxSeen {
			break
		}
		require.NoError(t, err)
		require.Equal(t, c, *got)
	}

	enc := func(s string) string {
		out, err := crypto.Encrypt(s, testKey)
		require.NoError(t, err)
		return out
	}
	for _, s := range []string{
		"", "%%", base64.StdEncoding.EncodeToString([]byte(`{"b":1000,"t":2000}`)),
		enc(`{"b":1000,"t":2000}`), // made with the key, but for something else
		enc(cursorPrefix + "{}"), enc(cursorPrefix + `{"b":5,"t":4}`), enc(cursorPrefix + `{"b":1,"t":9000000000000000000}`),
	} {
		_, err := OpenCursor(s, testKey)
		assert.ErrorIs(t, err, ErrInvalidCursor, s)
	}
	_, err = OpenCursor(sealed, "another-encryption-key-32-bytes!")
	assert.ErrorIs(t, err, ErrInvalidCursor)
}

// slow answers once and then takes too long.
type slow struct{ memory }

func (s *slow) Fetch(ctx context.Context, q Query) ([]Record, error) {
	if s.queries > 0 {
		return nil, &Error{ErrTimeout, "x"}
	}
	return s.memory.Fetch(ctx, q)
}

func TestRead_KeepsWhatItFoundWhenALaterQueryIsSlow(t *testing.T) {
	m := &slow{}
	for i := 0; i < 300; i++ {
		m.records = append(m.records, record(int64(1000+i), fmt.Sprint(i), "httproute/gw/other-00000000/rule/0"))
	}
	m.records = append(m.records, record(1299, "own", "httproute/gw/checkout-0f0f0f0f/rule/0"))
	page, err := Read(context.Background(), m, Query{Scope: domainScope(), Start: time.Unix(0, 900), End: time.Unix(0, 9000)}, nil)
	require.NoError(t, err)
	assert.Len(t, page.Entries, 1)
	assert.NotNil(t, page.Next)
}

// A custom format may log neither the route nor the backend. Such a request
// could be another project's, whatever its hostname.
func TestMatch_WithoutARouteNeedsEnvoysWord(t *testing.T) {
	s := domainScope()
	for name, tc := range map[string]struct {
		extra map[string]string
		want  bool
	}{
		"nothing known":    {nil, false},
		"via a backend":    {map[string]string{fieldCodeDetails: "via_upstream"}, false},
		"NR":               {map[string]string{fieldFlags: "NR"}, true},
		"NR among others":  {map[string]string{fieldFlags: "DC,NR"}, true},
		"another flag":     {map[string]string{fieldFlags: "UNR"}, false},
		"details":          {map[string]string{fieldCodeDetails: "route_not_found"}, true},
		"NR and a backend": {map[string]string{fieldFlags: "NR", fieldUpstreamHost: "1.2.3.4:80"}, false},
	} {
		f := map[string]string{fieldAuthority: "shop.example.com", fieldStatus: "200"}
		for k, v := range tc.extra {
			f[k] = v
		}
		_, _, ok := s.match(f)
		assert.Equal(t, tc.want, ok, name)
	}
}

func TestQueryText_EscapesEveryValue(t *testing.T) {
	q := Query{Scope: routeScope(), Filters: Filters{Status: "5xx", Method: "get", Path: "/a\"} |= `x` | (b", RequestID: `i"d`}}
	assert.Equal(t, `{cluster="a\"b",region="eu"} |= "httproute/gw/checkout-0f0f0f0f"`+
		` | json f0="[\"route_name\"]", f1="[\"response_code\"]", f2="[\"method\"]", f3="[\"x-request-id\"]", f4="[\"x-envoy-origin-path\"]" | __error__=""`+
		` | f0=~"httproute/gw/checkout-0f0f0f0f(-ak-[0-9a-f]{8})?/rule/.*" | f1=~"5[0-9][0-9]" | f2=~"(?i)get" | f3="i\"d" | f4=~"[^?]*/a\"\\} \\|= \\x60x\\x60 \\| \\(b.*"`,
		lokiQuery(map[string]string{"region": "eu", "cluster": `a"b`}, q))
	assert.Equal(t, `("route_name":~"httproute/gw/checkout-0f0f0f0f" or "_msg":~"httproute/gw/checkout-0f0f0f0f") | unpack_json from _msg keep_original_fields | filter`+
		` "route_name":~"^httproute/gw/checkout-0f0f0f0f(-ak-[0-9a-f]{8})?/rule/" "response_code":~"^5[0-9][0-9]$" "method":~"(?i)^get$" "x-request-id":="i\"d" "x-envoy-origin-path":~"^[^?]*/a\"\\} \\|= `+"`x`"+` \\| \\(b.*$"`,
		victoriaLogsQuery(q))
}

func TestClient_FailuresAndCredentials(t *testing.T) {
	var got *http.Request
	status, body := 200, `{"data":{"resultType":"streams","result":[]}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		if status == http.StatusFound {
			w.Header().Set("Location", "http://127.0.0.1:1/elsewhere")
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	fetch := func(cfg Config) error {
		cfg.URL = srv.URL + "/"
		c, err := NewClient(cfg)
		require.NoError(t, err)
		defer c.Close()
		_, err = c.Fetch(context.Background(), Query{Scope: routeScope(), Start: time.Unix(1, 0), End: time.Unix(2, 0), Limit: 1})
		return err
	}
	require.NoError(t, fetch(Config{Type: TypeLoki, AuthType: "bearer", Token: "tok", Tenant: "team-a"}))
	assert.Equal(t, "/loki/api/v1/query_range", got.URL.Path)
	assert.Empty(t, got.URL.RawQuery, "filters are personal data and stay out of access logs")
	assert.Equal(t, "Bearer tok", got.Header.Get("Authorization"))
	assert.Equal(t, "team-a", got.Header.Get("X-Scope-OrgID"))

	body = ""
	require.NoError(t, fetch(Config{Type: TypeVictoriaLogs, AuthType: "basic", Username: "u", Password: "p", Tenant: "12:7"}))
	u, p, _ := got.BasicAuth()
	assert.Equal(t, "u/p", u+"/"+p)
	assert.Equal(t, "12/7", got.Header.Get("AccountID")+"/"+got.Header.Get("ProjectID"))

	for code, want := range map[int]error{401: ErrAuth, 403: ErrAuth, 400: ErrRejected, 302: ErrRejected, 503: ErrUnreachable, 504: ErrTimeout} {
		status = code
		assert.ErrorIs(t, fetch(Config{Type: TypeLoki}), want, code)
	}
	status, body = 200, `<html>/login?token=s3cret</html>`
	for _, typ := range []string{TypeLoki, TypeVictoriaLogs} {
		err := fetch(Config{Type: typ})
		assert.ErrorIs(t, err, ErrRejected)
		assert.NotContains(t, err.Error(), "s3cret")
	}
	_, err := NewClient(Config{Type: TypeLoki, CACert: "nope"})
	assert.Error(t, err)
}

func TestMissingFields(t *testing.T) {
	rec := func(f map[string]string) Record { return Record{Fields: f} }
	oldPreset := rec(map[string]string{"status": "200", "upstream_cluster": "httproute/gw/checkout/rule/0"})
	assert.Equal(t, []string{":authority", "response_code", "route_name"}, MissingFields([]Record{oldPreset}))
	// A field counts as present when any line has it.
	assert.Equal(t, []string{"route_name"}, MissingFields([]Record{
		rec(map[string]string{":authority": "shop.example.com"}),
		rec(map[string]string{"response_code": "200"}),
	}))
	// Envoy writes "-" for an empty value, so the field is in the format.
	assert.Empty(t, MissingFields([]Record{rec(map[string]string{":authority": "a", "response_code": "200", "route_name": "-"})}))
	assert.Equal(t, []string{":authority", "response_code", "route_name"}, MissingFields(nil))
}
