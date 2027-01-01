package services

import (
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/fastgateway-dev/backend-v2/internal/kubernetes"
	"github.com/fastgateway-dev/backend-v2/internal/models"
)

// ErrInvalidMetricsLabelFilter is returned when a project's metrics label
// filter has a name or value that can't be used in a query.
var ErrInvalidMetricsLabelFilter = errors.New("invalid metricsLabelFilters")

const maxMetricsLabelFilterValue = 256

var promLabelNameRegex = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)

// perClientClusterSuffix matches the part PerClientHTTPRouteName adds to a
// route's Kubernetes name: each API key, JWT or mTLS client of a route has an
// HTTPRoute, and so Envoy clusters, of its own.
const perClientClusterSuffix = kubernetes.PerClientSuffix + `[0-9a-f]{8}`

var perClientNameRegex = regexp.MustCompile(`^(.+)` + perClientClusterSuffix + `$`)

// validateMetricsLabelFilters checks the labels added to every metrics query
// of a project. Names FastGateway selects on itself are refused.
func validateMetricsLabelFilters(filters models.Labels) error {
	if len(filters) > models.MaxLabels {
		return fmt.Errorf("%w: at most %d labels are allowed", ErrInvalidMetricsLabelFilter, models.MaxLabels)
	}
	for name, value := range filters {
		if !promLabelNameRegex.MatchString(name) {
			return fmt.Errorf("%w: label name %q must use letters, digits and underscores, and not start with a digit", ErrInvalidMetricsLabelFilter, name)
		}
		if name == "le" || strings.HasPrefix(name, "__") || strings.HasPrefix(name, "envoy_") {
			return fmt.Errorf("%w: label name %q is reserved", ErrInvalidMetricsLabelFilter, name)
		}
		// An empty value would match series that do NOT have the label.
		if value == "" || len(value) > maxMetricsLabelFilterValue {
			return fmt.Errorf("%w: the value of %q must be 1 to %d characters", ErrInvalidMetricsLabelFilter, name, maxMetricsLabelFilterValue)
		}
		if !utf8.ValidString(value) || strings.ContainsFunc(value, unicode.IsControl) {
			return fmt.Errorf("%w: the value of %q contains characters that are not allowed", ErrInvalidMetricsLabelFilter, name)
		}
	}
	return nil
}

// metricsFilterMatchers renders the project's label filter as PromQL matchers
// in a stable order, each preceded by a comma.
func metricsFilterMatchers(filters models.Labels) string {
	names := make([]string, 0, len(filters))
	for name := range filters {
		names = append(names, name)
	}
	sort.Strings(names)
	var b strings.Builder
	for _, name := range names {
		b.WriteString("," + name + "=" + strconv.Quote(filters[name]))
	}
	return b.String()
}

// routeObjectName is the Kubernetes name of a route's HTTPRoute, GRPCRoute,
// TCPRoute or UDPRoute ("<name>-<8 hex of the route UUID>", see
// kubernetes.RouteK8sName), which is what Envoy Gateway names its clusters
// after. Using models.Route.Name instead selects nothing, and an empty
// Prometheus result looks the same as "no traffic yet".
//
// K8sRouteName is empty only for rows written before that column existed.
func routeObjectName(route models.Route) string {
	if route.K8sRouteName != "" {
		return route.K8sRouteName
	}
	return route.Name
}

// routesClusterSelector selects the Envoy clusters of the given routes of one
// namespace, including those of their clients, limited by the label filter.
//
// Envoy Gateway names a cluster "<kind>/<namespace>/<name>/rule/<n>" with the
// lowercased route kind, so a gRPC route's are "grpcroute/...".
func routesClusterSelector(namespace string, routes []models.Route, filters models.Labels) string {
	names := make([]string, len(routes))
	for i, r := range routes {
		kind := "httproute"
		if r.Protocol == models.RouteProtocolGRPC {
			kind = "grpcroute"
		}
		names[i] = kind + "/" + regexp.QuoteMeta(namespace+"/"+routeObjectName(r))
	}
	sort.Strings(names)
	pattern := "(" + strings.Join(names, "|") + ")(" + perClientClusterSuffix + ")?/rule/.*"
	return "envoy_cluster_name=~" + strconv.Quote(pattern) + metricsFilterMatchers(filters)
}

// topRoutes sums per-cluster samples into per-route values, so that a route's
// rules and clients count towards it, and returns the five highest. With
// total set, a value is the percentage of it.
func topRoutes(samples, total *PromInstantResult, namespace string, routes []models.Route) []TopRouteEntry {
	byName := make(map[string]int, len(routes))
	for i, r := range routes {
		byName[routeObjectName(r)] = i
	}
	sum := func(res *PromInstantResult) map[int]float64 {
		out := map[int]float64{}
		if res == nil {
			return out
		}
		for _, s := range res.Samples {
			parts := strings.SplitN(s.Labels["envoy_cluster_name"], "/", 4)
			if len(parts) < 4 || parts[1] != namespace {
				continue
			}
			i, ok := byName[parts[2]]
			if !ok {
				m := perClientNameRegex.FindStringSubmatch(parts[2])
				if m == nil {
					continue
				}
				if i, ok = byName[m[1]]; !ok {
					continue
				}
			}
			out[i] += s.Value
		}
		return out
	}

	values := sum(samples)
	if total != nil {
		totals := sum(total)
		for i, v := range values {
			if totals[i] <= 0 {
				delete(values, i)
				continue
			}
			values[i] = 100 * v / totals[i]
		}
	}

	out := make([]TopRouteEntry, 0, len(values))
	for i, v := range values {
		out = append(out, TopRouteEntry{RouteID: routes[i].ID, RouteName: routes[i].Name, Value: v})
	}
	sort.Slice(out, func(a, b int) bool {
		if out[a].Value != out[b].Value {
			return out[a].Value > out[b].Value
		}
		return out[a].RouteName < out[b].RouteName
	})
	if len(out) > 5 {
		out = out[:5]
	}
	return out
}
