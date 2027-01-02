package routeplan

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/fastgateway-dev/backend-v2/internal/models"
)

func TestCorazaDirectives(t *testing.T) {
	on, off := true, false
	three, seven := 3, 7

	t.Run("a policy without the new fields does not change", func(t *testing.T) {
		want := []string{
			`SecRuleEngine On`,
			`SecAction "id:900000,phase:1,pass,t:none,nolog,setvar:tx.blocking_paranoia_level=1"`,
			`SecAction "id:900110,phase:1,pass,t:none,nolog,setvar:tx.inbound_anomaly_score_threshold=5"`,
			`Include @crs-setup-conf`,
			`Include @owasp_crs/*.conf`,
		}
		assert.Equal(t, want, CorazaDirectives(&models.WafPolicyConfig{Mode: "block", Rulesets: []string{"owasp-crs"}}))
		assert.Equal(t, want, CorazaDirectives(&models.WafPolicyConfig{Mode: "block", Rulesets: []string{"owasp-crs"}, InspectRequestBody: &off}))
	})

	t.Run("everything set", func(t *testing.T) {
		assert.Equal(t, []string{
			`SecRuleEngine DetectionOnly`,
			`SecRequestBodyAccess On`,
			`SecRequestBodyLimit 16384`,
			`SecRequestBodyLimitAction ProcessPartial`,
			`SecRule REQUEST_HEADERS:Content-Type "@rx ^[^a-z]*(?:application(?:/soap\+|/)|text/)xml" "id:890001,phase:1,t:none,t:lowercase,pass,nolog,ctl:requestBodyProcessor=XML"`,
			`SecRule REQUEST_HEADERS:Content-Type "@rx ^[^a-z]*application/(?:[^\s;,]*[+])?json" "id:890002,phase:1,t:none,t:lowercase,pass,nolog,ctl:requestBodyProcessor=JSON"`,
			`SecRule INBOUND_DATA_ERROR "@eq 1" "id:890003,phase:2,t:none,pass,nolog,ctl:ruleRemoveById=920240,ctl:ruleRemoveById=920250"`,
			`SecAction "id:900000,phase:1,pass,t:none,nolog,setvar:tx.blocking_paranoia_level=3"`,
			`SecAction "id:900110,phase:1,pass,t:none,nolog,setvar:tx.inbound_anomaly_score_threshold=7"`,
			`Include @crs-setup-conf`,
			`Include @owasp_crs/*.conf`,
			`SecRuleRemoveById 911000-911999`,
			`SecRuleRemoveById 920000-922999`,
			`SecRuleRemoveById 933000-933999`,
			`SecRuleRemoveById 942100`,
			`SecRequestBodyAccess Off`,
		}, CorazaDirectives(&models.WafPolicyConfig{
			Mode: "detect", Rulesets: []string{"owasp-crs"}, ParanoiaLevel: &three, AnomalyThreshold: &seven,
			InspectRequestBody:  &on,
			DisabledProtections: []string{"php", "malformed-requests", "php"}, // any order, twice
			DisabledRuleIDs:     []int{942100},
			CustomDirectives:    []string{"SecRequestBodyAccess Off"}, // last, so it wins
		}))
	})

	t.Run("no ranges without the rule set", func(t *testing.T) {
		for _, d := range CorazaDirectives(&models.WafPolicyConfig{Mode: "block", DisabledProtections: []string{"php"}}) {
			assert.NotContains(t, d, "SecRuleRemoveById")
		}
	})
}

func TestWafPolicyInput_ToConfig(t *testing.T) {
	on, two := true, 2
	input := WafPolicyInput{
		Mode: "block", Rulesets: []string{"owasp-crs"}, AnomalyThreshold: &two, ParanoiaLevel: &two,
		DisabledRuleIDs: []int{1}, CustomDirectives: []string{"x"}, VMSharingScope: "Policy", FailStrategy: "FailOpen",
		DisabledProtections: []string{"php"}, InspectRequestBody: &on,
	}
	assert.Equal(t, models.WafPolicyConfig{
		Mode: "block", Rulesets: []string{"owasp-crs"}, AnomalyThreshold: &two, ParanoiaLevel: &two,
		DisabledRuleIDs: []int{1}, CustomDirectives: []string{"x"}, VMSharingScope: "Policy", FailStrategy: "FailOpen",
		DisabledProtections: []string{"php"}, InspectRequestBody: &on,
	}, input.ToConfig())
}
