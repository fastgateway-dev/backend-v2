package routeplan

import (
	"github.com/fastgateway-dev/backend-v2/internal/kubernetes"
	"github.com/fastgateway-dev/backend-v2/internal/models"
)

// BuildL4SecurityPolicyConfig assembles the SecurityPolicy that applies an L4
// route's client IP rules to its TCPRoute or UDPRoute. It returns nil when the
// route has no rules.
//
// Rules are matched in order, so deny comes before allow and carves exceptions
// out of it. With an allow list everything else is denied; a deny-only policy
// allows everything else.
//
// Pure: no receiver, no repository access, no clock, no environment.
func BuildL4SecurityPolicyConfig(route *models.Route, stream *models.Stream) *kubernetes.SecurityPolicyConfig {
	rules := route.Config.ClientIPRules
	if rules.IsEmpty() {
		return nil
	}

	auth := &kubernetes.AuthorizationPolicyConfig{DefaultAction: "Allow"}
	if len(rules.Deny) > 0 {
		auth.Rules = append(auth.Rules, kubernetes.AuthorizationRulePolicyConfig{Action: "Deny", ClientCIDRs: rules.Deny})
	}
	if len(rules.Allow) > 0 {
		auth.DefaultAction = "Deny"
		auth.Rules = append(auth.Rules, kubernetes.AuthorizationRulePolicyConfig{Action: "Allow", ClientCIDRs: rules.Allow})
	}

	kind := "TCPRoute"
	if route.Protocol == models.RouteProtocolUDP {
		kind = "UDPRoute"
	}

	return &kubernetes.SecurityPolicyConfig{
		Name:      kubernetes.SecurityPolicyName(route.K8sRouteName),
		Namespace: stream.Namespace,
		GatewayID: stream.ID.String(),
		RouteID:   route.ID.String(),
		TargetRef: kubernetes.SecurityPolicyTargetRef{
			Group: "gateway.networking.k8s.io",
			Kind:  kind,
			Name:  route.K8sRouteName,
		},
		Authorization: auth,
	}
}
