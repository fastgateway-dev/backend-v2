package routeplan

import (
	"testing"

	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The Wasm extension and the WAF are both wasm entries; each keeps its own choice.
func TestWasmFailOpen_Rendered(t *testing.T) {
	render := func(extOpen bool, wafStrategy string) (ext, waf map[string]any) {
		entries := wasmEntries(t, &EnvoyExtensionPolicyInput{Wasm: &models.WasmExtensionConfig{
			Name:     "filter",
			Code:     models.WasmCodeSource{Type: "Image", Image: &models.WasmImageSource{URL: "oci://example.com/filter:1"}},
			FailOpen: extOpen,
		}}, &WafPolicyInput{Mode: "block", FailStrategy: wafStrategy})
		require.Len(t, entries, 2)
		return entries[0].(map[string]any), entries[1].(map[string]any)
	}

	ext, waf := render(true, models.WafFailClosed)
	assert.Equal(t, true, ext["failOpen"])
	assert.NotContains(t, waf, "failOpen")

	ext, waf = render(false, models.WafFailOpen)
	assert.NotContains(t, ext, "failOpen", "left out when off, so existing routes render as before")
	assert.Equal(t, true, waf["failOpen"])
}

func TestWasmFailOpen_PerClientRoute(t *testing.T) {
	config := BuildEnvoyExtensionPolicyK8sConfig(&models.Route{K8sRouteName: "r"}, &models.Domain{Namespace: "ns"}, "r-ak-12345678",
		&models.EnvoyExtensionPolicy{Config: models.EnvoyExtensionPolicyConfig{Wasm: &models.WasmExtensionConfig{Name: "filter", FailOpen: true}}}, nil, WAFConfig{}, false)
	require.Len(t, config.Wasm, 1)
	assert.True(t, config.Wasm[0].FailOpen)
}
