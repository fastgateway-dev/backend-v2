// Package accesslog reads Envoy access logs from Grafana Loki or VictoriaLogs.
//
// It builds the queries itself from typed filters, and checks every entry that
// comes back against the page it is for, so that a mistake in a query can't
// show one project's requests to another.
package accesslog

import (
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/fastgateway-dev/backend-v2/internal/kubernetes"
	"github.com/google/uuid"
)

// Route is a route whose requests may be shown.
type Route struct {
	ID        uuid.UUID
	Name      string // display name
	Kind      string // "httproute" or "grpcroute", as Envoy Gateway writes it
	Namespace string
	Object    string // name of the Kubernetes object
}

// Scope says which requests belong to a page. Exactly one of the two pages is
// meant: a route's (Hostname empty, one route) or a domain's.
type Scope struct {
	Routes   []Route
	Hostname string
}

// Filters are the person's own filters. Empty means "any".
type Filters struct {
	Status    string // "503" or a class such as "5xx"
	Method    string
	Path      string // contained in the path
	RequestID string
}

// Query is one request to a log system.
type Query struct {
	Scope   Scope
	Filters Filters
	// Reveal allows query string values to be shown, and so to be searched.
	Reveal     bool
	Start, End time.Time // End is exclusive
	Limit      int
}

var (
	statusRegex = regexp.MustCompile(`^([1-5]xx|[0-9]{3}|0)$`)
	methodRegex = regexp.MustCompile(`^[A-Za-z-]{1,32}$`)
)

// Validate explains what is wrong with the filters, in words for the person
// who typed them.
func (f Filters) Validate(reveal bool) error {
	if f.Status != "" && !statusRegex.MatchString(f.Status) {
		return fmt.Errorf("status must be a code such as 503 or a class such as 5xx")
	}
	if f.Method != "" && !methodRegex.MatchString(f.Method) {
		return fmt.Errorf("method must be an HTTP method")
	}
	for name, v := range map[string]string{"path": f.Path, "requestId": f.RequestID} {
		if len(v) > 512 || !utf8.ValidString(v) || strings.ContainsFunc(v, unicode.IsControl) {
			return fmt.Errorf("%s is too long or has characters that are not allowed", name)
		}
	}
	// Searching "/login?token=a", then "...=b", would find a hidden value.
	if !reveal && strings.Contains(f.Path, "?") {
		return fmt.Errorf("the path filter can't include a query string while its values are hidden")
	}
	return nil
}

const clientSuffix = kubernetes.PerClientSuffix + `[0-9a-f]{8}`

var (
	routeNameRegex  = regexp.MustCompile(`^(httproute|grpcroute)/([^/]+)/([^/]+)/rule/`)
	clientNameRegex = regexp.MustCompile(`^(.+)` + kubernetes.PerClientSuffix + `([0-9a-f]{8})$`)
)

// routePattern matches the start of Envoy's route name for the route and its
// clients, each of which has an HTTPRoute of its own.
func (r Route) routePattern() string {
	return regexp.QuoteMeta(r.Kind+"/"+r.Namespace+"/"+r.Object) + "(" + clientSuffix + ")?/rule/"
}

// hostPattern matches the hostname without a port. A wildcard matches any
// number of leading labels, as in the Gateway API.
func hostPattern(hostname string) string {
	if rest, ok := strings.CutPrefix(hostname, "*."); ok {
		return `[^/:\s]+\.` + regexp.QuoteMeta(rest)
	}
	return regexp.QuoteMeta(hostname)
}

const portPattern = `(:[0-9]+)?`

func statusPattern(status string) string {
	if class, ok := strings.CutSuffix(status, "xx"); ok {
		return class + "[0-9][0-9]"
	}
	return status
}

// pathPattern matches a whole path that contains the text. While values are
// hidden, only the part before the query string is searched.
func pathPattern(text string, reveal bool) string {
	if reveal {
		return ".*" + regexp.QuoteMeta(text) + ".*"
	}
	return `[^?]*` + regexp.QuoteMeta(text) + ".*"
}

// match reports whether the record belongs to the page, and to which route and
// client. It is the check that keeps projects apart, and does not rely on the
// query having selected correctly.
func (s Scope) match(f map[string]string) (route *Route, client string, ok bool) {
	name := f[fieldRouteName]
	if name == "" {
		name = f[fieldUpstreamCluster]
	}
	if name != "" {
		route, client = s.find(name)
		if route == nil {
			return nil, "", false
		}
	} else if s.Hostname == "" || f[fieldUpstreamHost] != "" || !matchedNoRoute(f) {
		// Envoy must say that there was no route. That none is named is not
		// enough: a custom format may just not log it, and then the request
		// could be anybody's.
		return nil, "", false
	}
	if s.Hostname != "" {
		re, err := regexp.Compile(`(?i)^` + hostPattern(s.Hostname) + portPattern + `$`)
		if err != nil || !re.MatchString(f[fieldAuthority]) {
			return nil, "", false
		}
	}
	return route, client, true
}

func matchedNoRoute(f map[string]string) bool {
	for _, flag := range strings.Split(f[fieldFlags], ",") {
		if flag == "NR" {
			return true
		}
	}
	return f[fieldCodeDetails] == "route_not_found"
}

func (s Scope) find(routeName string) (*Route, string) {
	m := routeNameRegex.FindStringSubmatch(routeName)
	if m == nil {
		return nil, ""
	}
	lookup := func(object string) *Route {
		for i := range s.Routes {
			r := &s.Routes[i]
			if r.Kind == m[1] && r.Namespace == m[2] && r.Object == object {
				return r
			}
		}
		return nil
	}
	if r := lookup(m[3]); r != nil {
		return r, ""
	}
	if c := clientNameRegex.FindStringSubmatch(m[3]); c != nil {
		return lookup(c[1]), c[2]
	}
	return nil, ""
}

// matchFilters repeats the person's filters, with the same meaning in both
// log systems.
func (q Query) matchFilters(f map[string]string) bool {
	is := func(pattern, v string) bool {
		ok, err := regexp.MatchString(`(?s)^(?:`+pattern+`)$`, v)
		return err == nil && ok
	}
	x := q.Filters
	return (x.Status == "" || is(statusPattern(x.Status), f[fieldStatus])) &&
		(x.Method == "" || strings.EqualFold(x.Method, f[fieldMethod])) &&
		(x.RequestID == "" || x.RequestID == f[fieldRequestID]) &&
		(x.Path == "" || is(pathPattern(x.Path, q.Reveal), f[fieldPath]))
}
