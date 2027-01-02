package routeplan

import (
	"fmt"

	"github.com/fastgateway-dev/backend-v2/internal/kubernetes"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"sigs.k8s.io/yaml"
)

// WafRequestBufferLimit is how much of a request body Envoy may hold on a route
// whose WAF reads bodies. Envoy Gateway's default of 32 KiB makes Envoy answer
// larger uploads with a 413, because the WAF holds the body until it has read
// enough. Most of a large upload still streams through.
const WafRequestBufferLimit = "1Mi"

// BuildRouteTrafficPolicyConfig returns the BackendTrafficPolicy of an HTTP or
// gRPC route, or nil if it needs none. It is the route's own policy btp, plus
// the request buffer when the WAF reads bodies and nothing else sets one.
// domainBTP is the domain's policy; it only matters when the WAF reads bodies.
func BuildRouteTrafficPolicyConfig(route *models.Route, domain *models.Domain, btp *models.BackendTrafficPolicy, waf *models.WafPolicyConfig, domainBTP *models.BackendTrafficPolicyConfig) *kubernetes.BackendTrafficPolicyConfig {
	config := BuildBackendTrafficPolicyConfig(route, domain, btp)
	if !waf.InspectsRequestBody() || GetRouteKind(route.Protocol) != GetRouteKind(models.RouteProtocolHTTP) {
		return config
	}
	// LimitOnly raises the limit without holding every body in full, which
	// would break WebSocket and streaming. Both values need Envoy Gateway 1.10.
	buffer := &kubernetes.RequestBufferPolicyConfig{Limit: WafRequestBufferLimit, Mode: "LimitOnly"}

	if config != nil {
		// A route policy replaces the domain's, so the domain's buffer does not
		// help here.
		if config.RequestBuffer == nil {
			config.RequestBuffer = buffer
		}
		return config
	}
	if domainBTP != nil && domainBTP.RequestBuffer != nil {
		return nil
	}
	config = buildBackendTrafficPolicyConfigFromInput(route.K8sRouteName, route.Protocol, route.ID.String(), domain.Namespace, domain.ID.String(), &BackendTrafficPolicyInput{})
	config.RequestBuffer = buffer
	// Merge, so that the domain's other settings still apply to this route.
	config.MergeType = "StrategicMerge"
	return config
}

// GenerateRouteTrafficPolicyYAML renders BuildRouteTrafficPolicyConfig for
// previews and approvals. It returns "" when the route needs no policy.
func GenerateRouteTrafficPolicyYAML(route *models.Route, domain *models.Domain, btp *models.BackendTrafficPolicy, waf *models.WafPolicyConfig, domainBTP *models.BackendTrafficPolicyConfig) string {
	policy := kubernetes.BuildBackendTrafficPolicy(BuildRouteTrafficPolicyConfig(route, domain, btp, waf, domainBTP))
	if policy == nil {
		return ""
	}
	out, err := yaml.Marshal(policy.Object)
	if err != nil {
		return fmt.Sprintf("# Error generating BackendTrafficPolicy YAML: %v", err)
	}
	return string(out)
}
