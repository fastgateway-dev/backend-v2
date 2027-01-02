package models

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The names are API values: clients store them, so they must not change.
func TestWafProtections(t *testing.T) {
	assert.Equal(t, []WafProtection{
		{"sql-injection", []string{"942000-942999"}},
		{"xss", []string{"941000-941999"}},
		{"command-injection", []string{"932000-932999"}},
		{"file-access", []string{"930000-931999"}},
		{"scanners", []string{"913000-913999"}},
		{"malformed-requests", []string{"911000-911999", "920000-922999"}},
		{"session-fixation", []string{"943000-943999"}},
		{"php", []string{"933000-933999"}},
		{"java", []string{"944000-944999"}},
		{"other-languages", []string{"934000-934999"}},
	}, WafProtections)
}

func TestValidateWafProtections(t *testing.T) {
	require.NoError(t, ValidateWafProtections(nil))
	require.NoError(t, ValidateWafProtections([]string{"php", "sql-injection"}))

	err := ValidateWafProtections([]string{"php", "sqli"})
	require.ErrorIs(t, err, ErrInvalidWafProtection)
	assert.Contains(t, err.Error(), `"sqli"`)
	assert.Contains(t, err.Error(), "sql-injection", "the message lists the valid names")

	config := WafPolicyConfig{Mode: "block", DisabledProtections: []string{"sqli"}}
	assert.ErrorIs(t, config.Validate(), ErrInvalidWafProtection)
}

func TestWafPolicyConfig_InspectsRequestBody(t *testing.T) {
	on, off := true, false
	assert.False(t, (*WafPolicyConfig)(nil).InspectsRequestBody())
	assert.False(t, (&WafPolicyConfig{Mode: "block"}).InspectsRequestBody(), "saved before the field existed")
	assert.False(t, (&WafPolicyConfig{Mode: "block", InspectRequestBody: &off}).InspectsRequestBody())
	assert.False(t, (&WafPolicyConfig{InspectRequestBody: &on}).InspectsRequestBody(), "no WAF")
	assert.True(t, (&WafPolicyConfig{Mode: "detect", InspectRequestBody: &on}).InspectsRequestBody())
}
