package accesslog

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"sort"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The same cases against real servers. Set LOKI_TEST_URL and
// VICTORIALOGS_TEST_URL to disposable ones to run them:
//
//	docker run -d -p 3100:3100 grafana/loki:3.5.8
//	docker run -d -p 9428:9428 victoriametrics/victoria-logs:latest
func TestLive(t *testing.T) {
	targets := []struct {
		name, env, typ string
		push           func(t *testing.T, url, run string, base time.Time, lines []string)
	}{
		{"loki", "LOKI_TEST_URL", TypeLoki, pushLoki},
		{"victorialogs, parsed fields", "VICTORIALOGS_TEST_URL", TypeVictoriaLogs, pushVL(true)},
		{"victorialogs, JSON in _msg", "VICTORIALOGS_TEST_URL", TypeVictoriaLogs, pushVL(false)},
	}
	for _, tgt := range targets {
		t.Run(tgt.name, func(t *testing.T) {
			url := os.Getenv(tgt.env)
			if url == "" {
				t.Skip(tgt.env + " is not set")
			}
			runLive(t, tgt.typ, url, tgt.push)
		})
	}
}

func liveLine(id, route, host, path string, status int, extra map[string]any) string {
	m := map[string]any{
		"start_time": "2027-01-01T00:00:00.000Z", "method": "GET", fieldPath: path, fieldStatus: status,
		fieldFlags: "-", fieldCodeDetails: "via_upstream", fieldDuration: 12, fieldRequestID: id,
		fieldAuthority: host, fieldRouteName: nil, fieldClientAddress: "10.0.0.1:1234", "user-agent": "curl",
		fieldUpstreamHost: nil,
	}
	if route != "" {
		m[fieldRouteName], m[fieldUpstreamHost] = route, "10.1.1.1:80"
	}
	for k, v := range extra {
		m[k] = v
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func runLive(t *testing.T, typ, url string, push func(*testing.T, string, string, time.Time, []string)) {
	const own = "httproute/gw/checkout-0f0f0f0f/rule/0/match/0/shop"
	const shop = "shop.example.com"
	run := "run-" + uuid.NewString()[:8]
	base := time.Now().Add(-time.Minute)
	push(t, url, run, base, []string{
		liveLine("own", own, shop, "/login?token=s3cret", 200, map[string]any{"authorization": "Bearer x"}),
		liveLine("client", "httproute/gw/checkout-0f0f0f0f-ak-1a2b3c4d/rule/0/match/0/shop", shop+":8443", "/pay", 503, map[string]any{fieldFlags: "UH"}),
		liveLine("unmatched", "", shop, "/nothing", 404, map[string]any{fieldFlags: "NR"}),
		liveLine("grpc", "grpcroute/gw/greeter-deadbeef/rule/0/match/0/shop", shop, "/hello.Greeter/Say", 200, map[string]any{"method": "POST"}),
		liveLine("same-host-other-route", "httproute/gw/other-00000000/rule/0", shop, "/x", 200, nil),
		liveLine("longer-name", "httproute/gw/checkout-0f0f0f0f2/rule/0", "other.example.com", "/x", 200, nil),
		liveLine("name-in-path", "httproute/gw/admin-cafecafe/rule/0", "admin.example.com", "/"+own, 200, map[string]any{"user-agent": shop + " " + own}),
		liveLine(`odd "id" \ & é`, own, shop, "/a b/\"q\"/`x`/{y}|z", 200, nil),
		"not json: " + own + " " + shop,
	})
	// The same requests from another cluster that shares the log system.
	push(t, url, run+"-other", base, []string{liveLine("other-cluster", own, shop, "/x", 200, nil)})

	settled := false
	read := func(labels map[string]string, s Scope, f Filters, reveal bool) []Entry {
		t.Helper()
		require.NoError(t, f.Validate(reveal))
		c, err := NewClient(Config{Type: typ, URL: url, Labels: labels})
		require.NoError(t, err)
		defer c.Close()
		q := Query{Scope: s, Filters: f, Reveal: reveal, Start: base.Add(-time.Hour), End: time.Now()}
		records, err := c.Fetch(context.Background(), func() Query { q.Limit = 100; return q }())
		require.NoError(t, err)
		page, err := Read(context.Background(), c, q, nil)
		require.NoError(t, err)
		// The query alone must already be right about the filters: what it
		// misses can't be added by the check, and what it adds costs pages.
		// Not while the lines are still coming in: the two reads can differ then.
		if s.Hostname == "" && settled {
			assert.Len(t, records, len(page.Entries), "records the check had to drop")
		}
		return page.Entries
	}
	ids := func(es []Entry) []string {
		out := []string{}
		for _, e := range es {
			out = append(out, e.Details[fieldRequestID])
		}
		sort.Strings(out)
		return out
	}
	labels := map[string]string{"run": run}
	const odd = `odd "id" \ & é`
	require.Eventually(t, func() bool { return len(read(labels, routeScope(), Filters{}, false)) == 3 }, 15*time.Second, 300*time.Millisecond)
	settled = true

	assert.Equal(t, []string{"client", odd, "own"}, ids(read(labels, routeScope(), Filters{}, false)))
	assert.Equal(t, []string{"client", "grpc", odd, "own", "unmatched"}, ids(read(labels, domainScope(), Filters{}, false)))
	assert.Empty(t, read(map[string]string{"run": run[:len(run)-1]}, routeScope(), Filters{}, false), "labels are compared for equality")

	for _, s := range []Scope{routeScope(), domainScope()} {
		assert.Equal(t, []string{"client"}, ids(read(labels, s, Filters{Status: "5xx"}, false)))
		assert.Equal(t, []string{"client"}, ids(read(labels, s, Filters{Status: "503", Method: "get"}, false)))
		assert.Equal(t, []string{"own"}, ids(read(labels, s, Filters{Path: "/log"}, false)))
		assert.Empty(t, read(labels, s, Filters{Path: "s3cret"}, false), "a hidden value can't be searched for")
		assert.Equal(t, []string{"own"}, ids(read(labels, s, Filters{Path: "?token=s3"}, true)))
		assert.Equal(t, []string{odd}, ids(read(labels, s, Filters{RequestID: odd, Path: "b/\"q\"/`x`/{y}|"}, false)))
		assert.Equal(t, []string{"client"}, ids(read(labels, s, Filters{RequestID: "client"}, false)))
	}

	entries := read(labels, routeScope(), Filters{Path: "/login"}, false)
	require.Len(t, entries, 1)
	assert.NotContains(t, fmt.Sprintf("%+v", entries), "s3cret")
	assert.Empty(t, entries[0].OtherFields)
	assert.Contains(t, read(labels, routeScope(), Filters{Path: "/login"}, true)[0].OtherFields, "authorization")

	// Paging over more than a page, with many requests per timestamp.
	var many []string
	for i := 0; i < 230; i++ {
		many = append(many, liveLine(fmt.Sprintf("m-%03d", i), own, shop, "/many", 200, nil))
	}
	push(t, url, run+"-many", base.Add(-10*time.Minute), many)
	c, err := NewClient(Config{Type: typ, URL: url, Labels: map[string]string{"run": run + "-many"}})
	require.NoError(t, err)
	defer c.Close()
	q := Query{Scope: domainScope(), Start: base.Add(-time.Hour), End: time.Now()}
	collect := func() (map[string]int, int) {
		seen, pages := map[string]int{}, 0
		var cur *Cursor
		for {
			page, err := Read(context.Background(), c, q, cur)
			require.NoError(t, err)
			pages++
			for _, e := range page.Entries {
				seen[e.Details[fieldRequestID]]++
			}
			if page.Next == nil || pages > 5 {
				return seen, pages
			}
			cur = page.Next
		}
	}
	require.Eventually(t, func() bool { seen, _ := collect(); return len(seen) == 230 }, 15*time.Second, 300*time.Millisecond)
	seen, pages := collect()
	assert.Equal(t, 3, pages)
	for id, n := range seen {
		assert.Equal(t, 1, n, id)
	}

	probe, err := c.Probe(context.Background(), base.Add(-time.Hour), time.Now())
	require.NoError(t, err)
	require.NotEmpty(t, probe)
	assert.True(t, probe[0].Readable())
}

// lineTime puts seven lines on each timestamp.
func lineTime(base time.Time, i int) time.Time { return base.Add(-time.Duration(i/7) * time.Second) }

func pushLoki(t *testing.T, url, run string, base time.Time, lines []string) {
	values := [][]string{}
	for i, l := range lines {
		values = append(values, []string{fmt.Sprint(lineTime(base, i).UnixNano()), l})
	}
	b, _ := json.Marshal(map[string]any{"streams": []any{map[string]any{"stream": map[string]string{"run": run}, "values": values}}})
	send(t, url+"/loki/api/v1/push", "application/json", b)
}

func pushVL(parsed bool) func(*testing.T, string, string, time.Time, []string) {
	return func(t *testing.T, url, run string, base time.Time, lines []string) {
		var buf bytes.Buffer
		for i, l := range lines {
			row := map[string]any{}
			if !parsed || json.Unmarshal([]byte(l), &row) != nil {
				row = map[string]any{"_msg": l}
			}
			row["_time"], row["run"] = lineTime(base, i).UTC().Format(time.RFC3339Nano), run
			b, _ := json.Marshal(row)
			buf.Write(append(b, '\n'))
		}
		send(t, url+"/insert/jsonline?_stream_fields=run", "application/stream+json", buf.Bytes())
	}
}

func send(t *testing.T, url, contentType string, body []byte) {
	resp, err := http.Post(url, contentType, bytes.NewReader(body))
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Less(t, resp.StatusCode, 300)
}
