package routeplan_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/fastgateway-dev/backend-v2/internal/kubernetes"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/routeplan"
)

func TestBuildL4SecurityPolicyConfig(t *testing.T) {
	allow, deny := []string{"10.0.0.0/8"}, []string{"10.1.0.0/16"}
	allowRule := kubernetes.AuthorizationRulePolicyConfig{Action: "Allow", ClientCIDRs: allow}
	denyRule := kubernetes.AuthorizationRulePolicyConfig{Action: "Deny", ClientCIDRs: deny}

	cases := map[string]struct {
		rules         models.L4ClientIPRules
		defaultAction string
		want          []kubernetes.AuthorizationRulePolicyConfig
	}{
		"deny only":  {models.L4ClientIPRules{Deny: deny}, "Allow", []kubernetes.AuthorizationRulePolicyConfig{denyRule}},
		"allow only": {models.L4ClientIPRules{Allow: allow}, "Deny", []kubernetes.AuthorizationRulePolicyConfig{allowRule}},
		"both":       {models.L4ClientIPRules{Allow: allow, Deny: deny}, "Deny", []kubernetes.AuthorizationRulePolicyConfig{denyRule, allowRule}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			route, stream := l4TestRoute(models.RouteProtocolTCP, 5432), l4TestStream()
			route.Config.ClientIPRules = &tc.rules

			cfg := routeplan.BuildL4SecurityPolicyConfig(&route, &stream)

			require.NotNil(t, cfg)
			assert.Equal(t, kubernetes.SecurityPolicyName("pg-route"), cfg.Name)
			assert.Equal(t, "streams", cfg.Namespace)
			assert.Equal(t, route.ID.String(), cfg.RouteID)
			assert.Equal(t, stream.ID.String(), cfg.GatewayID)
			assert.Equal(t, kubernetes.SecurityPolicyTargetRef{Group: "gateway.networking.k8s.io", Kind: "TCPRoute", Name: "pg-route"}, cfg.TargetRef)
			require.NotNil(t, cfg.Authorization)
			assert.Equal(t, tc.defaultAction, cfg.Authorization.DefaultAction)
			assert.Equal(t, tc.want, cfg.Authorization.Rules)

			// The rendered manifest keeps the actions and their order.
			obj := kubernetes.BuildSecurityPolicy(cfg)
			require.NotNil(t, obj)
			authz := obj.Object["spec"].(map[string]interface{})["authorization"].(map[string]interface{})
			assert.Equal(t, tc.defaultAction, authz["defaultAction"])
			rendered := authz["rules"].([]interface{})
			require.Len(t, rendered, len(tc.want))
			for i, rule := range tc.want {
				assert.Equal(t, rule.Action, rendered[i].(map[string]interface{})["action"])
			}
		})
	}

	t.Run("no rules gives no policy", func(t *testing.T) {
		route, stream := l4TestRoute(models.RouteProtocolTCP, 5432), l4TestStream()
		assert.Nil(t, routeplan.BuildL4SecurityPolicyConfig(&route, &stream))
		route.Config.ClientIPRules = &models.L4ClientIPRules{}
		assert.Nil(t, routeplan.BuildL4SecurityPolicyConfig(&route, &stream))
	})

	t.Run("UDP route targets UDPRoute", func(t *testing.T) {
		route, stream := l4TestRoute(models.RouteProtocolUDP, 53), l4TestStream()
		route.Config.ClientIPRules = &models.L4ClientIPRules{Deny: deny}
		cfg := routeplan.BuildL4SecurityPolicyConfig(&route, &stream)
		require.NotNil(t, cfg)
		assert.Equal(t, "UDPRoute", cfg.TargetRef.Kind)
		assert.Equal(t, "gateway.networking.k8s.io", cfg.TargetRef.Group)
	})
}
