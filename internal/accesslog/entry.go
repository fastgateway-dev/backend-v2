package accesslog

import (
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Names in Envoy Gateway's default JSON access log, the same in 1.7 to 1.10.
const (
	fieldStartTime       = "start_time"
	fieldMethod          = "method"
	fieldPath            = "x-envoy-origin-path"
	fieldStatus          = "response_code"
	fieldFlags           = "response_flags"
	fieldCodeDetails     = "response_code_details"
	fieldDuration        = "duration"
	fieldClientAddress   = "downstream_remote_address"
	fieldRequestID       = "x-request-id"
	fieldAuthority       = ":authority"
	fieldRouteName       = "route_name"
	fieldUpstreamHost    = "upstream_host"
	fieldUpstreamCluster = "upstream_cluster"
)

// detailFields are shown to everyone in the details of an entry. A field that
// is in neither list is unknown: a custom format may log a token there.
var detailFields = map[string]bool{
	"protocol": true, "connection_termination_details": true,
	"upstream_transport_failure_reason": true, "bytes_received": true, "bytes_sent": true,
	"x-envoy-upstream-service-time": true, "x-forwarded-for": true, "user-agent": true,
	fieldRequestID: true, fieldAuthority: true, fieldUpstreamHost: true, fieldUpstreamCluster: true,
	"upstream_local_address": true, "downstream_local_address": true,
	fieldClientAddress: true, "requested_server_name": true, fieldRouteName: true,
	fieldFlags: true, fieldCodeDetails: true, fieldStartTime: true,
}

var mainFields = map[string]bool{fieldMethod: true, fieldPath: true, fieldStatus: true, fieldDuration: true}

// Entry is one request, as the API returns it.
type Entry struct {
	Time       time.Time `json:"time"`
	Method     string    `json:"method"`
	Path       string    `json:"path"`
	Status     int       `json:"status"`
	DurationMs *float64  `json:"durationMs,omitempty"`
	ClientIP   string    `json:"clientIp"`
	// Reason says in plain words why the gateway answered as it did.
	Reason     string     `json:"reason,omitempty"`
	ReasonCode string     `json:"reasonCode,omitempty"`
	RouteID    *uuid.UUID `json:"routeId,omitempty"`
	RouteName  string     `json:"routeName,omitempty"`
	// ClientKey is the start of the ID of the API key, JWT or mTLS client.
	ClientKey  string `json:"-"`
	ClientName string `json:"clientName,omitempty"`
	// Details are known fields; OtherFields are set only when values are shown.
	Details     map[string]string `json:"details"`
	OtherFields map[string]string `json:"otherFields,omitempty"`
}

// Record is one log line as the log system returned it.
type Record struct {
	Time   time.Time
	Fields map[string]string
}

func (r Record) entry(route *Route, client string, reveal bool) Entry {
	f := r.Fields
	e := Entry{
		Time: r.Time, Method: f[fieldMethod], Path: f[fieldPath], ClientIP: hostOnly(f[fieldClientAddress]),
		ClientKey: client, Details: map[string]string{},
	}
	if t, err := time.Parse(time.RFC3339Nano, f[fieldStartTime]); err == nil {
		e.Time = t
	}
	e.Status, _ = strconv.Atoi(f[fieldStatus])
	if d, err := strconv.ParseFloat(f[fieldDuration], 64); err == nil {
		e.DurationMs = &d
	}
	if route != nil {
		e.RouteID, e.RouteName = &route.ID, route.Name
	}
	e.Reason, e.ReasonCode = reason(e.Status, f[fieldFlags], f[fieldCodeDetails])
	if !reveal {
		e.Path = hideQueryValues(e.Path)
	}
	for name, v := range f {
		switch {
		case mainFields[name]:
		case detailFields[name]:
			e.Details[name] = v
		case reveal:
			if e.OtherFields == nil {
				e.OtherFields = map[string]string{}
			}
			e.OtherFields[name] = v
		}
	}
	return e
}

const hidden = "***"

// hideQueryValues keeps the path and the names of the parameters. A part
// without a value may itself be the secret, such as base64 that ends in "=", so
// all of it goes.
func hideQueryValues(path string) string {
	base, query, found := strings.Cut(path, "?")
	if !found || query == "" {
		return path
	}
	parts := strings.Split(query, "&")
	for i, p := range parts {
		if name, value, _ := strings.Cut(p, "="); strings.Trim(value, "=") != "" {
			parts[i] = name + "=" + hidden
		} else if p != "" {
			parts[i] = hidden
		}
	}
	return base + "?" + strings.Join(parts, "&")
}

func hostOnly(address string) string {
	i := strings.LastIndex(address, ":")
	if i < 0 || (strings.Count(address, ":") > 1 && !strings.HasPrefix(address, "[")) {
		return address
	}
	return strings.Trim(address[:i], "[]")
}

// Envoy's response_code_details, by what they contain. First match wins.
var detailReasons = []struct{ contains, reason string }{
	{"jwt_authn", "JWT rejected"},
	{"api_key", "API key rejected"},
	{"basic_auth", "Username or password rejected"},
	{"rbac_access_denied", "Denied by an access rule"},
	{"ext_authz", "Denied by the external authorization service"},
	{"oauth", "OIDC sign-in failed"},
	{"rate_limited", "Rate limited"},
	{"fault_filter_abort", "Fault injected on purpose"},
	{"wasm", "Stopped by the WAF or another Wasm extension"},
	{"route_not_found", "No route matched"},
	{"request_payload_too_large", "Request body too large"},
	{"request_overall_timeout", "Request took too long"},
}

// Envoy's response flags that say who or what ended the request.
var flagReasons = map[string]string{
	"UH": "No healthy backend", "UF": "Could not connect to the backend", "UO": "Circuit breaker open",
	"NR": "No route matched", "NC": "Backend not found", "URX": "Retries or connection attempts used up",
	"UT": "Backend took too long", "UC": "Backend closed the connection", "UR": "Backend reset the request",
	"LR": "Gateway reset the request", "LH": "Backend failed its health check", "DC": "Client disconnected",
	"DI": "Delay injected on purpose", "FI": "Fault injected on purpose", "RL": "Rate limited",
	"UAEX": "Denied by the external authorization service", "RLSE": "Rate limit service failed",
	"IH": "Invalid request header", "SI": "No data for too long", "DT": "Request took too long",
	"UMSDR": "Backend took too long", "DPE": "Invalid request from the client",
	"UPE": "Invalid response from the backend", "OM": "Gateway overloaded", "DF": "Backend name not found in DNS",
}

// reason explains a response. An unknown code is returned without words
// rather than guessed at.
func reason(status int, flags, details string) (text, code string) {
	code = strings.Trim(strings.Join([]string{flags, details}, " "), " ")
	for _, d := range detailReasons {
		if strings.Contains(details, d.contains) {
			return d.reason, code
		}
	}
	for _, flag := range strings.Split(flags, ",") {
		if r := flagReasons[flag]; r != "" {
			return r, code
		}
	}
	switch {
	case details == "via_upstream" && status >= 400:
		return "Returned by the backend", code
	case details == "via_upstream":
		return "", ""
	case details == "direct_response" && status >= 300 && status < 400:
		return "Redirected by the gateway", code
	case details == "direct_response":
		return "Answered by the gateway", code
	}
	return "", code
}
