package routeplan

import (
	"testing"

	"github.com/fastgateway-dev/backend-v2/internal/kubernetes"
	"github.com/fastgateway-dev/backend-v2/internal/models"

	"github.com/stretchr/testify/require"
)

// TestGoldenEnvoyExtensionPolicyConfigs snapshots
// BuildEnvoyExtensionPolicyK8sConfig, the builder that unifies the two
// EnvoyExtensionPolicyK8sConfig call sites in route_deploy.go and
// route_clients_apikey.go (Phase 2H).
//
// Regenerate with:
//
//	go test ./internal/routeplan/ -run TestGolden -update-golden
func TestGoldenEnvoyExtensionPolicyConfigs(t *testing.T) {
	for _, tc := range envoyExtensionPolicyFixtures() {
		t.Run(tc.Name, func(t *testing.T) {
			got := tc.Build()
			require.NotNil(t, got, "fixture %s built a nil config", tc.Name)
			assertGolden(t, tc.Name, got)
		})
	}
}

// TestGoldenFixtureNamesAreUnique guards against two fixtures silently sharing
// one golden file -- the second would overwrite the first under -update-golden
// and the pair would assert against each other's output.
func TestGoldenFixtureNamesAreUnique(t *testing.T) {
	seen := make(map[string]bool)
	for _, tc := range envoyExtensionPolicyFixtures() {
		require.False(t, seen[tc.Name], "duplicate fixture name %q", tc.Name)
		seen[tc.Name] = true
	}
}

// TestGoldenSecurityPolicyCORSOriginRegexes covers allowOriginRegexes on the
// general-mode and client-mode assembly paths.
func TestGoldenSecurityPolicyCORSOriginRegexes(t *testing.T) {
	policy := &models.SecurityPolicy{Config: models.SecurityPolicyConfig{CORS: &models.CORSConfig{
		AllowOriginRegexes: []string{`^https://[a-z]+\.example\.com$`},
		AllowMethods:       []string{"GET"},
	}}}
	for name, config := range map[string]*kubernetes.SecurityPolicyConfig{
		"securitypolicy-general-cors-origin-regex": SecurityPolicyConfigFromDB(fixtureRoute(), fixtureRouteDomain(), policy),
		"securitypolicy-client-cors-origin-regex":  SecurityPolicyConfigForDeploy(fixtureRoute(), fixtureRouteDomain(), policy, nil),
	} {
		t.Run(name, func(t *testing.T) {
			require.NotNil(t, config)
			built := kubernetes.BuildSecurityPolicy(config)
			require.NotNil(t, built)
			assertGolden(t, name, built.Object)
		})
	}
}
