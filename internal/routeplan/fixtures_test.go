package routeplan

import (
	"strings"

	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/google/uuid"
)

// envoyExtensionPolicyFixture is one BuildEnvoyExtensionPolicyK8sConfig input,
// snapshotted through the builder it names. Build closes over its own inputs
// so each fixture is a self-contained description of one branch through the
// builder.
type envoyExtensionPolicyFixture struct {
	Name  string
	Build func() any
}

// fixtureRoute is the shared base route for every fixture. Fixed UUIDs keep
// the golden output stable.
func fixtureRoute() *models.Route {
	return &models.Route{
		ID:           uuid.MustParse("11111111-1111-1111-1111-111111111111"),
		K8sRouteName: "example-route",
		Protocol:     models.RouteProtocolHTTP,
	}
}

// fixtureRouteDomain is the shared domain for every fixture.
func fixtureRouteDomain() *models.Domain {
	return &models.Domain{
		ID:        uuid.MustParse("22222222-2222-2222-2222-222222222222"),
		Namespace: "gateway-ns",
	}
}

// fixtureLuaPolicy is an EnvoyExtensionPolicy configured with only a Lua
// extension.
func fixtureLuaPolicy() *models.EnvoyExtensionPolicy {
	return &models.EnvoyExtensionPolicy{
		Config: models.EnvoyExtensionPolicyConfig{
			Lua: &models.LuaExtensionConfig{
				Type:   "Inline",
				Inline: "return 1",
			},
		},
	}
}

// fixtureWafPolicy is a WafPolicy configured in blocking mode.
func fixtureWafPolicy() *models.WafPolicy {
	return &models.WafPolicy{
		Config: models.WafPolicyConfig{
			Mode: "block",
		},
	}
}

// fixtureWAFConfig is the shared coraza-proxy-wasm image reference for every
// fixture that exercises the WAF branch.
func fixtureWAFConfig() WAFConfig {
	return WAFConfig{Image: "example.com/coraza-proxy-wasm", Tag: "9.9.9"}
}

// fixtureLuaInput is the *EnvoyExtensionPolicyInput* counterpart of
// fixtureLuaPolicy, for the input-shaped wrapper GenerateEnvoyExtensionPolicyYAMLWithWaf.
func fixtureLuaInput() *EnvoyExtensionPolicyInput {
	return &EnvoyExtensionPolicyInput{
		Lua: &models.LuaExtensionConfig{
			Type:   "Inline",
			Inline: "return 1",
		},
	}
}

// fixtureWasmInput is an EnvoyExtensionPolicyInput configured with only a
// Wasm extension.
func fixtureWasmInput() *EnvoyExtensionPolicyInput {
	return &EnvoyExtensionPolicyInput{
		Wasm: &models.WasmExtensionConfig{
			Name: "my-wasm",
			Code: models.WasmCodeSource{
				Type:  "Image",
				Image: &models.WasmImageSource{URL: "ghcr.io/example/wasm:v1"},
			},
		},
	}
}

// fixtureWafInput is the *WafPolicyInput* counterpart of fixtureWafPolicy, for
// the input-shaped wrapper GenerateEnvoyExtensionPolicyYAMLWithWaf.
func fixtureWafInput() *WafPolicyInput {
	return &WafPolicyInput{Mode: "block"}
}

// envoyExtensionPolicyYAMLFixture is one call to a surviving
// EnvoyExtensionPolicy YAML-string wrapper (GenerateAPIKeyEnvoyExtensionPolicyYAML,
// GenerateEnvoyExtensionPolicyYAMLWithWaf, GenerateEnvoyExtensionPolicyYAMLFromSnapshot),
// snapshotted as its rendered YAML text. The 4 fixtures in
// envoyExtensionPolicyFixtures() above cover BuildEnvoyExtensionPolicyK8sConfig's
// *config struct*; these cover the wrappers' *YAML string* output, which
// nothing golden-tested before Phase 2I.
type envoyExtensionPolicyYAMLFixture struct {
	Name  string
	Build func() string
}

// envoyExtensionPolicyYAMLFixtures returns every golden fixture for the three
// surviving EnvoyExtensionPolicy YAML wrappers.
func envoyExtensionPolicyYAMLFixtures() []envoyExtensionPolicyYAMLFixture {
	return []envoyExtensionPolicyYAMLFixture{
		// GenerateAPIKeyEnvoyExtensionPolicyYAML: per-client route, Lua only.
		{
			Name: "apikey-eep-lua",
			Build: func() string {
				route := fixtureRoute()
				clientRouteName := route.K8sRouteName + "-ak-33333333"
				return GenerateAPIKeyEnvoyExtensionPolicyYAML(route, fixtureRouteDomain(), fixtureLuaPolicy(), clientRouteName, false)
			},
		},
		// GenerateEnvoyExtensionPolicyYAMLWithWaf: Lua only, no WAF in scope.
		{
			Name: "withwaf-eep-lua-only",
			Build: func() string {
				return GenerateEnvoyExtensionPolicyYAMLWithWaf(fixtureRoute(), fixtureRouteDomain(), fixtureLuaInput(), nil, WAFConfig{})
			},
		},
		// GenerateEnvoyExtensionPolicyYAMLWithWaf: a dynamic module next to the WAF.
		{
			Name: "withwaf-eep-dynamic-module-and-waf",
			Build: func() string {
				config := `{"header":"x-tenant","limit":10}`
				input := &EnvoyExtensionPolicyInput{DynamicModule: &models.DynamicModuleExtensionConfig{
					URL: "https://example.com/filter.so", SHA256: strings.Repeat("a", 64), FilterName: "tenant", Config: &config,
				}}
				return GenerateEnvoyExtensionPolicyYAMLWithWaf(fixtureRoute(), fixtureRouteDomain(), input, fixtureWafInput(), fixtureWAFConfig())
			},
		},
		// GenerateEnvoyExtensionPolicyYAMLWithWaf: Wasm only, no WAF in scope.
		{
			Name: "withwaf-eep-wasm-only",
			Build: func() string {
				return GenerateEnvoyExtensionPolicyYAMLWithWaf(fixtureRoute(), fixtureRouteDomain(), fixtureWasmInput(), nil, WAFConfig{})
			},
		},
		// GenerateEnvoyExtensionPolicyYAMLWithWaf: WAF only, no generic
		// extensions in scope.
		{
			Name: "withwaf-eep-waf-only",
			Build: func() string {
				return GenerateEnvoyExtensionPolicyYAMLWithWaf(fixtureRoute(), fixtureRouteDomain(), nil, fixtureWafInput(), fixtureWAFConfig())
			},
		},
		// GenerateEnvoyExtensionPolicyYAMLWithWaf: Lua and WAF together --
		// exercises both halves of the input->model conversion in one call.
		{
			Name: "withwaf-eep-lua-and-waf",
			Build: func() string {
				return GenerateEnvoyExtensionPolicyYAMLWithWaf(fixtureRoute(), fixtureRouteDomain(), fixtureLuaInput(), fixtureWafInput(), fixtureWAFConfig())
			},
		},
	}
}

// envoyExtensionPolicyFixtures returns every golden fixture for
// BuildEnvoyExtensionPolicyK8sConfig, covering both call sites it unifies:
// the base route (route_deploy.go, with and without WAF) and a per-client
// route (route_clients_apikey.go, which never has a WAF policy in scope).
func envoyExtensionPolicyFixtures() []envoyExtensionPolicyFixture {
	return []envoyExtensionPolicyFixture{
		// Base route, Lua only -- no WafPolicy in scope, mirroring a route
		// with a generic EnvoyExtensionPolicy but no WAF configured.
		{
			Name: "envoyextensionpolicy-base-route-lua-only",
			Build: func() any {
				route := fixtureRoute()
				return BuildEnvoyExtensionPolicyK8sConfig(route, fixtureRouteDomain(), route.K8sRouteName, fixtureLuaPolicy(), nil, WAFConfig{}, false)
			},
		},
		// Base route, WAF only -- no EnvoyExtensionPolicy in scope, mirroring
		// a route with WAF enabled but no Lua/Wasm/ExtProc extensions.
		{
			Name: "envoyextensionpolicy-base-route-waf-only",
			Build: func() any {
				route := fixtureRoute()
				return BuildEnvoyExtensionPolicyK8sConfig(route, fixtureRouteDomain(), route.K8sRouteName, nil, fixtureWafPolicy(), fixtureWAFConfig(), false)
			},
		},
		// Base route, both Lua and WAF configured together -- the branch that
		// appends the coraza-waf wasm entry alongside a generic extension.
		{
			Name: "envoyextensionpolicy-base-route-lua-and-waf",
			Build: func() any {
				route := fixtureRoute()
				return BuildEnvoyExtensionPolicyK8sConfig(route, fixtureRouteDomain(), route.K8sRouteName, fixtureLuaPolicy(), fixtureWafPolicy(), fixtureWAFConfig(), false)
			},
		},
		// Per-client route -- targetRouteName carries the "-ak-" client
		// suffix, and wafPolicy is nil because that call site never has a WAF
		// policy in scope.
		{
			Name: "envoyextensionpolicy-per-client-route",
			Build: func() any {
				route := fixtureRoute()
				clientID := uuid.MustParse("33333333-3333-3333-3333-333333333333")
				targetRouteName := route.K8sRouteName + "-ak-" + clientID.String()[:8]
				return BuildEnvoyExtensionPolicyK8sConfig(route, fixtureRouteDomain(), targetRouteName, fixtureLuaPolicy(), nil, WAFConfig{}, false)
			},
		},
	}
}
