package routeplan

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/yaml"

	"github.com/fastgateway-dev/backend-v2/internal/models"
)

// wasmEntries renders the policy and returns its wasm list.
func wasmEntries(t *testing.T, ext *EnvoyExtensionPolicyInput, waf *WafPolicyInput) []any {
	t.Helper()
	out := GenerateEnvoyExtensionPolicyYAMLWithWaf(&models.Route{K8sRouteName: "r"}, &models.Domain{Namespace: "ns"}, ext, waf, fixtureWAFConfig())
	var eep map[string]any
	require.NoError(t, yaml.Unmarshal([]byte(out), &eep))
	return eep["spec"].(map[string]any)["wasm"].([]any)
}

func TestWAFVMSharingScope_Rendered(t *testing.T) {
	entry := wasmEntries(t, nil, &WafPolicyInput{Mode: "block", VMSharingScope: models.WasmVMSharingNamespace})[0].(map[string]any)
	assert.Equal(t, "Namespace", entry["vmSharingScope"])
	// The scope is not a rule: Coraza must not see it.
	assert.NotContains(t, entry["config"], "vmSharingScope")

	// Policy is Envoy Gateway's default. Versions before 1.10 don't know the
	// field, so it is left out.
	for _, scope := range []string{"", models.WasmVMSharingPolicy} {
		entry := wasmEntries(t, nil, &WafPolicyInput{Mode: "block", VMSharingScope: scope})[0].(map[string]any)
		assert.NotContains(t, entry, "vmSharingScope", scope)
	}
}
