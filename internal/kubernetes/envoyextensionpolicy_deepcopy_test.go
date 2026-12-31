package kubernetes_test

import (
	"testing"

	"github.com/fastgateway-dev/backend-v2/internal/kubernetes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// An unstructured object may only hold JSON-compatible types: slices must be
// []interface{}. A []map[string]interface{} anywhere in the spec makes
// DeepCopy panic, which the fake dynamic client and any client-go code path
// that copies the object both do.
func TestBuildEnvoyExtensionPolicy_DeepCopies(t *testing.T) {
	wasmConfig := `{"key":"value"}`
	eep := kubernetes.BuildEnvoyExtensionPolicy(&kubernetes.EnvoyExtensionPolicyK8sConfig{
		Name:      "eep",
		Namespace: "ns",
		RouteID:   "11111111-2222-3333-4444-555555555555",
		TargetRef: kubernetes.EnvoyExtensionPolicyTargetRef{Group: "gateway.networking.k8s.io", Kind: "HTTPRoute", Name: "rt"},
		Lua:       []kubernetes.LuaExtensionPolicyConfig{{Type: "Inline", Inline: "function envoy_on_request(h) end"}},
		Wasm: []kubernetes.WasmExtensionPolicyConfig{{
			Name:   "w",
			Config: &wasmConfig,
			Code: kubernetes.WasmCodeSourcePolicyConfig{
				Type: "HTTP",
				HTTP: &kubernetes.WasmHTTPSourcePolicyConfig{URL: "https://example.com/w.wasm", SHA256: "abc"},
			},
		}},
		ExtProc: []kubernetes.ExtProcPolicyConfig{{BackendRef: kubernetes.ExtProcBackendRefPolicyConfig{Name: "svc", Port: 9000}}},
	})
	require.NotNil(t, eep)

	var copied *unstructured.Unstructured
	require.NotPanics(t, func() { copied = eep.DeepCopy() })

	for _, field := range []string{"targetRefs", "lua", "wasm", "extProc"} {
		items, found, err := unstructured.NestedSlice(copied.Object, "spec", field)
		require.NoError(t, err, field)
		require.True(t, found, field)
		assert.Len(t, items, 1, field)
	}
	refs, _, _ := unstructured.NestedSlice(copied.Object, "spec", "targetRefs")
	assert.Equal(t, "rt", refs[0].(map[string]interface{})["name"])
}

// specMaps reads a spec list the way it is stored in an unstructured object,
// as []interface{} of maps.
func specMaps(t *testing.T, v interface{}) []map[string]interface{} {
	t.Helper()
	items, ok := v.([]interface{})
	require.True(t, ok, "expected []interface{}, got %T", v)
	out := make([]map[string]interface{}, 0, len(items))
	for _, item := range items {
		m, ok := item.(map[string]interface{})
		require.True(t, ok, "expected map item, got %T", item)
		out = append(out, m)
	}
	return out
}
