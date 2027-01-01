package models

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestWafPolicyConfig_ValidateVMSharingScope(t *testing.T) {
	for _, scope := range []string{"", WasmVMSharingPolicy, WasmVMSharingNamespace} {
		assert.NoError(t, (&WafPolicyConfig{Mode: "block", VMSharingScope: scope}).Validate(), scope)
	}
	for _, scope := range []string{"namespace", "Gateway", " "} {
		assert.EqualError(t, (&WafPolicyConfig{Mode: "block", VMSharingScope: scope}).Validate(),
			`vmSharingScope must be "Policy" or "Namespace"`, scope)
	}
}
