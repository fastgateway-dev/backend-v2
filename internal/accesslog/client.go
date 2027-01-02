package accesslog

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Types of log system.
const (
	TypeLoki         = "loki"
	TypeVictoriaLogs = "victorialogs"
)

const (
	requestTimeout   = 10 * time.Second
	maxResponseBytes = 20 << 20
)

// Config is a project's connection to its log system.
type Config struct {
	Type          string
	URL           string
	AuthType      string // "none", "basic" or "bearer"
	Username      string
	Password      string
	Token         string
	TLSSkipVerify bool
	CACert        string
	Tenant        string
	// Labels limit every query, to tell clusters that share the system apart.
	Labels map[string]string
}

// Kinds of failure, for a message that doesn't reveal the address or the
// answer of the log system.
var (
	ErrUnreachable = errors.New("the log system can't be reached")
	ErrAuth        = errors.New("the log system refused the login")
	ErrTimeout     = errors.New("the log system took too long")
	ErrRejected    = errors.New("the log system refused the query")
	ErrTooLarge    = errors.New("the log system's answer is too large")
)

// Error is a failure of the log system. Detail is for project admins only.
type Error struct {
	Kind   error
	Detail string
}

func (e *Error) Error() string { return e.Kind.Error() + ": " + e.Detail }
func (e *Error) Unwrap() error { return e.Kind }

// Client queries one log system.
type Client struct {
	cfg  Config
	http *http.Client
}

// NewClient returns a client. Call Close when done with it.
func NewClient(cfg Config) (*Client, error) {
	if cfg.Type != TypeLoki && cfg.Type != TypeVictoriaLogs {
		return nil, fmt.Errorf("unknown log system %q", cfg.Type)
	}
	tlsCfg := &tls.Config{InsecureSkipVerify: cfg.TLSSkipVerify} //nolint:gosec // the project admin's choice
	if cfg.CACert != "" {
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM([]byte(cfg.CACert)) {
			return nil, errors.New("the CA certificate is not valid PEM")
		}
		tlsCfg.RootCAs = pool
	}
	return &Client{cfg: cfg, http: &http.Client{
		Timeout:   requestTimeout,
		Transport: &http.Transport{TLSClientConfig: tlsCfg, Proxy: http.ProxyFromEnvironment},
		// A redirect would take the credentials and the query elsewhere.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

// Close releases the client's connections.
func (c *Client) Close() { c.http.CloseIdleConnections() }

// Fetch returns the newest records the query selects, newest first. They are
// not checked yet; see Read.
func (c *Client) Fetch(ctx context.Context, q Query) ([]Record, error) {
	if c.cfg.Type == TypeLoki {
		return c.lokiQuery(ctx, lokiQuery(c.cfg.Labels, q), q.Start, q.End, q.Limit)
	}
	return c.victoriaLogsQuery(ctx, victoriaLogsQuery(q), q.Start, q.End, q.Limit)
}

// Probe returns some recent lines that look like Envoy access logs.
func (c *Client) Probe(ctx context.Context, start, end time.Time) ([]Record, error) {
	const limit = 20
	if c.cfg.Type == TypeLoki {
		return c.lokiQuery(ctx, lokiSelector(c.cfg.Labels)+" |~ `route_name|httproute/|grpcroute/`", start, end, limit)
	}
	return c.victoriaLogsQuery(ctx, `(route_name:* or _msg:~"route_name|httproute/|grpcroute/") | unpack_json from _msg keep_original_fields`, start, end, limit)
}

// Readable reports whether the record has the fields a page needs.
func (r Record) Readable() bool {
	return r.Fields[fieldAuthority] != "" && r.Fields[fieldStatus] != ""
}

// MissingFields lists the fields route and domain pages need that none of
// the records has.
func MissingFields(records []Record) []string {
	missing := []string{}
	for _, name := range []string{fieldAuthority, fieldStatus, fieldRouteName} {
		found := false
		for _, r := range records {
			found = found || r.Fields[name] != ""
		}
		if !found {
			missing = append(missing, name)
		}
	}
	return missing
}

// NamesRoute reports whether the record says which route the request used.
func (r Record) NamesRoute() bool { return routeNameRegex.MatchString(r.Fields[fieldRouteName]) }

func (c *Client) post(ctx context.Context, path string, form url.Values, headers map[string]string) ([]byte, error) {
	target := strings.TrimRight(c.cfg.URL, "/") + path
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, &Error{ErrUnreachable, err.Error()}
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	switch c.cfg.AuthType {
	case "basic":
		req.SetBasicAuth(c.cfg.Username, c.cfg.Password)
	case "bearer":
		req.Header.Set("Authorization", "Bearer "+c.cfg.Token)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, transportError(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, transportError(err)
	}
	if len(body) > maxResponseBytes {
		return nil, &Error{ErrTooLarge, fmt.Sprintf("more than %d MB", maxResponseBytes>>20)}
	}
	if resp.StatusCode != http.StatusOK {
		kind := ErrRejected
		switch resp.StatusCode {
		case http.StatusUnauthorized, http.StatusForbidden:
			kind = ErrAuth
		case http.StatusGatewayTimeout, http.StatusRequestTimeout:
			kind = ErrTimeout
		case http.StatusBadGateway, http.StatusServiceUnavailable:
			kind = ErrUnreachable
		}
		return nil, &Error{kind, fmt.Sprintf("HTTP %d: %s", resp.StatusCode, excerpt(body))}
	}
	return body, nil
}

func transportError(err error) error {
	var ne net.Error
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()) {
		return &Error{ErrTimeout, err.Error()}
	}
	return &Error{ErrUnreachable, err.Error()}
}

func excerpt(body []byte) string {
	s := strings.Join(strings.Fields(strings.ToValidUTF8(string(body), "")), " ")
	if r := []rune(s); len(r) > 300 {
		s = string(r[:300]) + "…"
	}
	return s
}

// fields flattens a JSON log line. Envoy writes null or "-" for "nothing".
func fields(raw map[string]any) map[string]string {
	out := make(map[string]string, len(raw))
	for name, v := range raw {
		var s string
		switch x := v.(type) {
		case nil:
			continue
		case string:
			s = x
		case json.Number:
			s = x.String()
		default:
			b, err := json.Marshal(x)
			if err != nil {
				continue
			}
			s = string(b)
		}
		if s != "" && s != "-" {
			out[name] = s
		}
	}
	return out
}

func decodeObject(line string) (map[string]any, bool) {
	dec := json.NewDecoder(strings.NewReader(line))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil || m == nil {
		return nil, false
	}
	return m, true
}

func newestFirst(records []Record) []Record {
	sort.SliceStable(records, func(i, j int) bool { return records[i].Time.After(records[j].Time) })
	return records
}

// ---- Loki ----

func lokiSelector(labels map[string]string) string {
	names := make([]string, 0, len(labels))
	for name := range labels {
		names = append(names, name)
	}
	sort.Strings(names)
	for i, name := range names {
		names[i] = name + "=" + strconv.Quote(labels[name])
	}
	return "{" + strings.Join(names, ",") + "}"
}

var plainText = regexp.MustCompile(`^[A-Za-z0-9._:/-]+$`)

// lokiQuery narrows by plain text first, which is cheap, and then compares the
// parsed fields, which is exact. Loki anchors =~ on both sides.
func lokiQuery(labels map[string]string, q Query) string {
	type cond struct{ label, field, expr string }
	var narrow []string
	var conds []cond
	add := func(field, op, value string) {
		label := "f" + strconv.Itoa(len(conds))
		if op == "=~" {
			// Loki prints some patterns again between backticks and then
			// can't read its own text if they contain one.
			value = strings.ReplaceAll(value, "`", `\x60`)
		}
		conds = append(conds, cond{label, field, label + op + strconv.Quote(value)})
	}
	if q.Scope.Hostname != "" {
		narrow = append(narrow, "|~ "+strconv.Quote("(?i)"+hostPattern(q.Scope.Hostname)))
		add(fieldAuthority, "=~", "(?i)"+hostPattern(q.Scope.Hostname)+portPattern)
	} else {
		for _, r := range q.Scope.Routes {
			narrow = append(narrow, "|= "+strconv.Quote(r.Kind+"/"+r.Namespace+"/"+r.Object))
			add(fieldRouteName, "=~", r.routePattern()+".*")
		}
	}
	if s := q.Filters.Status; s != "" {
		add(fieldStatus, "=~", statusPattern(s))
	}
	if m := q.Filters.Method; m != "" {
		add(fieldMethod, "=~", "(?i)"+regexpQuote(m))
	}
	if id := q.Filters.RequestID; id != "" {
		if plainText.MatchString(id) { // looks the same inside JSON
			narrow = append(narrow, "|= "+strconv.Quote(id))
		}
		add(fieldRequestID, "=", id)
	}
	if p := q.Filters.Path; p != "" {
		add(fieldPath, "=~", pathPattern(p, q.Reveal))
	}

	extract := make([]string, len(conds))
	compare := make([]string, len(conds))
	for i, c := range conds {
		extract[i] = c.label + "=" + strconv.Quote("["+strconv.Quote(c.field)+"]")
		compare[i] = "| " + c.expr
	}
	return lokiSelector(labels) + " " + strings.Join(narrow, " ") +
		" | json " + strings.Join(extract, ", ") + ` | __error__="" ` + strings.Join(compare, " ")
}

func (c *Client) lokiQuery(ctx context.Context, query string, start, end time.Time, limit int) ([]Record, error) {
	headers := map[string]string{}
	if c.cfg.Tenant != "" {
		headers["X-Scope-OrgID"] = c.cfg.Tenant
	}
	body, err := c.post(ctx, "/loki/api/v1/query_range", url.Values{
		"query": {query}, "limit": {strconv.Itoa(limit)}, "direction": {"backward"},
		"start": {strconv.FormatInt(start.UnixNano(), 10)}, "end": {strconv.FormatInt(end.UnixNano(), 10)},
	}, headers)
	if err != nil {
		return nil, err
	}
	var parsed struct {
		Data struct {
			ResultType string `json:"resultType"`
			Result     []struct {
				Values [][]json.RawMessage `json:"values"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil || parsed.Data.ResultType != "streams" {
		return nil, &Error{ErrRejected, "the answer is not a Loki log result"}
	}
	var out []Record
	for _, stream := range parsed.Data.Result {
		for _, v := range stream.Values {
			var ts, line string
			if len(v) < 2 || json.Unmarshal(v[0], &ts) != nil || json.Unmarshal(v[1], &line) != nil {
				continue
			}
			ns, err := strconv.ParseInt(ts, 10, 64)
			if err != nil {
				continue
			}
			obj, _ := decodeObject(line)
			out = append(out, Record{Time: time.Unix(0, ns).UTC(), Fields: fields(obj)})
		}
	}
	return newestFirst(out), nil
}

// ---- VictoriaLogs ----

// victoriaLogsQuery works whether the collector parsed the JSON into fields or
// left it in _msg. Values are compared after unpacking.
func victoriaLogsQuery(q Query) string {
	var narrow string
	var conds []string
	re := func(field, pattern string) string {
		return strconv.Quote(field) + ":~" + strconv.Quote(pattern)
	}
	if q.Scope.Hostname != "" {
		p := "(?i)" + hostPattern(q.Scope.Hostname)
		narrow = "(" + re(fieldAuthority, p) + " or " + re("_msg", p) + ")"
		conds = append(conds, re(fieldAuthority, "(?i)^"+hostPattern(q.Scope.Hostname)+portPattern+"$"))
	} else {
		for _, r := range q.Scope.Routes {
			p := regexpQuote(r.Kind + "/" + r.Namespace + "/" + r.Object)
			narrow = "(" + re(fieldRouteName, p) + " or " + re("_msg", p) + ")"
			conds = append(conds, re(fieldRouteName, "^"+r.routePattern()))
		}
	}
	if s := q.Filters.Status; s != "" {
		conds = append(conds, re(fieldStatus, "^"+statusPattern(s)+"$"))
	}
	if m := q.Filters.Method; m != "" {
		conds = append(conds, re(fieldMethod, "(?i)^"+regexpQuote(m)+"$"))
	}
	if id := q.Filters.RequestID; id != "" {
		conds = append(conds, strconv.Quote(fieldRequestID)+":="+strconv.Quote(id))
	}
	if p := q.Filters.Path; p != "" {
		conds = append(conds, re(fieldPath, "^"+pathPattern(p, q.Reveal)+"$"))
	}
	return narrow + " | unpack_json from _msg keep_original_fields | filter " + strings.Join(conds, " ")
}

func (c *Client) victoriaLogsQuery(ctx context.Context, query string, start, end time.Time, limit int) ([]Record, error) {
	headers := map[string]string{}
	if c.cfg.Tenant != "" {
		account, project, _ := strings.Cut(c.cfg.Tenant, ":")
		headers["AccountID"] = account
		if project != "" {
			headers["ProjectID"] = project
		}
	}
	form := url.Values{
		"query": {query}, "limit": {strconv.Itoa(limit)}, "timeout": {"10s"},
		"start": {strconv.FormatInt(start.UnixNano(), 10)}, "end": {strconv.FormatInt(end.UnixNano(), 10)},
	}
	if len(c.cfg.Labels) > 0 {
		b, err := json.Marshal(c.cfg.Labels)
		if err != nil {
			return nil, err
		}
		form.Set("extra_filters", string(b))
	}
	body, err := c.post(ctx, "/select/logsql/query", form, headers)
	if err != nil {
		return nil, err
	}
	var out []Record
	for _, line := range strings.Split(string(body), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		obj, ok := decodeObject(line)
		t, err := time.Parse(time.RFC3339Nano, fmt.Sprint(obj["_time"]))
		if !ok || err != nil {
			return nil, &Error{ErrRejected, "the answer is not a VictoriaLogs result"}
		}
		if msg, _ := obj["_msg"].(string); strings.HasPrefix(msg, "{") {
			delete(obj, "_msg") // its fields are unpacked beside it
		}
		delete(obj, "_time")
		delete(obj, "_stream")
		delete(obj, "_stream_id")
		out = append(out, Record{Time: t, Fields: fields(obj)})
	}
	return newestFirst(out), nil
}
