package domainplan

import (
	"testing"

	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuildEnvoyExtensionPolicyConfig_WasmFailOpen(t *testing.T) {
	for _, open := range []bool{true, false} {
		config := BuildEnvoyExtensionPolicyConfig(&models.Domain{K8sGatewayName: "gw"}, &models.EnvoyExtensionPolicyConfig{
			Wasm: &models.WasmExtensionConfig{Name: "filter", FailOpen: open},
		}, false)
		require.Len(t, config.Wasm, 1)
		assert.Equal(t, open, config.Wasm[0].FailOpen)
	}
}
