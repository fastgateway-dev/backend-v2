package capabilities

import (
	"strconv"
	"strings"
)

// Capability names. Use these instead of string literals at call sites.
const (
	CapStreams   = "streams"
	CapL4RouteV1 = "l4RouteV1"

	// CapHTTP3WithClientValidation is HTTP/3 together with mutual TLS.
	CapHTTP3WithClientValidation = "http3WithClientValidation"

	// CapWAFGoBuild is a proxy that can run the WAF build made with standard
	// Go. It needs Envoy 1.39, which Envoy Gateway ships from 1.9: older Envoys
	// fail to load it, and a WAF that does not load blocks the route.
	CapWAFGoBuild = "wafGoBuild"

	// CapDynamicModules is an Envoy Gateway that can load dynamic modules.
	CapDynamicModules = "dynamicModules"

	// Envoy Gateway 1.10 capabilities.
	CapHealthCheckOptions    = "healthCheckOptions"
	CapRetryAfterToggle      = "rateLimitRetryAfterToggle"
	CapCORSOriginRegex       = "corsOriginRegex"
	CapUDPClientIPRules      = "udpClientIPRules"
	CapWasmVMSharing         = "wasmVMSharing"
	CapWAFRequestBody        = "wafRequestBody"
	CapEG110StrictValidation = "eg110StrictValidation"
	CapMLDSACertificates     = "mldsaCertificates"
)

// Versions holds the detected cluster versions a capability reasons about.
// An empty field means that version could not be detected.
type Versions struct {
	EnvoyGateway string
	GatewayAPI   string
}

// Capability is a named, version-derived feature decision. Source selects the
// version string the capability reasons about; the capability is true when
// that version parses and is >= MinMajor.MinMinor, and DefaultWhenUnknown when
// the version is absent/unparseable.
type Capability struct {
	Name               string
	Source             func(Versions) string
	MinMajor           int
	MinMinor           int
	Exposed            bool // surface in GET /projects/{id}/capabilities?
	DefaultWhenUnknown bool
}

func envoyGatewayVersion(v Versions) string { return v.EnvoyGateway }

// eg110 builds a capability that needs Envoy Gateway 1.10. It stays off when
// the version is unknown, so no 1.10 field reaches a cluster that may be older.
func eg110(name string, exposed bool) Capability {
	return Capability{
		Name:               name,
		Source:             envoyGatewayVersion,
		MinMajor:           1,
		MinMinor:           10,
		Exposed:            exposed,
		DefaultWhenUnknown: false,
	}
}

// Registry is the single source of truth for version-derived capabilities.
var Registry = []Capability{
	{
		Name:               CapStreams,
		Source:             func(v Versions) string { return v.EnvoyGateway },
		MinMajor:           1,
		MinMinor:           8,
		Exposed:            true,
		DefaultWhenUnknown: true,
	},
	{
		Name:               CapL4RouteV1,
		Source:             func(v Versions) string { return v.GatewayAPI },
		MinMajor:           1,
		MinMinor:           6,
		Exposed:            false,
		DefaultWhenUnknown: true,
	},
	{
		Name:               CapHTTP3WithClientValidation,
		Source:             envoyGatewayVersion,
		MinMajor:           1,
		MinMinor:           8,
		Exposed:            false,
		DefaultWhenUnknown: true,
	},
	{
		Name:               CapWAFGoBuild,
		Source:             envoyGatewayVersion,
		MinMajor:           1,
		MinMinor:           9,
		Exposed:            false,
		DefaultWhenUnknown: false,
	},
	{
		Name:               CapDynamicModules,
		Source:             envoyGatewayVersion,
		MinMajor:           1,
		MinMinor:           8,
		Exposed:            true,
		DefaultWhenUnknown: false,
	},
	eg110(CapHealthCheckOptions, true),
	eg110(CapRetryAfterToggle, true),
	eg110(CapCORSOriginRegex, true),
	eg110(CapUDPClientIPRules, true),
	eg110(CapWasmVMSharing, true),
	eg110(CapWAFRequestBody, true),
	eg110(CapEG110StrictValidation, false),
	eg110(CapMLDSACertificates, true),
}

// Evaluate returns every capability's value for v.
func Evaluate(v Versions) map[string]bool {
	out := make(map[string]bool, len(Registry))
	for _, c := range Registry {
		out[c.Name] = evalOne(c, v)
	}
	return out
}

// Lookup returns the capability with the given name.
func Lookup(name string) (Capability, bool) {
	for _, c := range Registry {
		if c.Name == name {
			return c, true
		}
	}
	return Capability{}, false
}

func evalOne(c Capability, v Versions) bool {
	maj, min, ok := parseMajorMinor(c.Source(v))
	if !ok {
		return c.DefaultWhenUnknown
	}
	return maj > c.MinMajor || (maj == c.MinMajor && min >= c.MinMinor)
}

// VersionKnown reports whether v parses as major.minor, i.e. whether a
// capability would compare it rather than fall back to DefaultWhenUnknown.
func VersionKnown(v string) bool {
	_, _, ok := parseMajorMinor(v)
	return ok
}

// parseMajorMinor extracts major and minor ints from a semver-ish string,
// tolerating a leading "v". Returns ok=false for empty/unparseable input.
func parseMajorMinor(v string) (maj, min int, ok bool) {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	parts := strings.SplitN(v, ".", 3)
	if len(parts) < 2 {
		return 0, 0, false
	}
	maj, err1 := strconv.Atoi(parts[0])
	min, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil {
		return 0, 0, false
	}
	return maj, min, true
}
