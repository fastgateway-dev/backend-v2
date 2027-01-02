package routeplan

import (
	"testing"

	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/stretchr/testify/assert"
)

func TestWAFFailStrategy_Rendered(t *testing.T) {
	entry := wasmEntries(t, nil, &WafPolicyInput{Mode: "block", FailStrategy: models.WafFailOpen})[0].(map[string]any)
	assert.Equal(t, true, entry["failOpen"])
	assert.NotContains(t, entry["config"], "failStrategy")

	// Closed is Envoy Gateway's default, so existing routes render as before.
	for _, strategy := range []string{"", models.WafFailClosed} {
		entry := wasmEntries(t, nil, &WafPolicyInput{Mode: "block", FailStrategy: strategy})[0].(map[string]any)
		assert.NotContains(t, entry, "failOpen", strategy)
	}
}
