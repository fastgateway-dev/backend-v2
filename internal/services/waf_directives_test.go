package services

import (
	"testing"

	"github.com/fastgateway-dev/backend-v2/internal/routeplan"
	"github.com/stretchr/testify/assert"
)

func TestCheckWafDirectives(t *testing.T) {
	waf := func(ids []int, custom ...string) *routeplan.WafPolicyInput {
		return &routeplan.WafPolicyInput{Mode: "block", Rulesets: []string{"owasp-crs"}, DisabledRuleIDs: ids, CustomDirectives: custom}
	}
	assert.NoError(t, checkWafDirectives(nil))
	assert.NoError(t, checkWafDirectives(waf(nil)))
	assert.NoError(t, checkWafDirectives(waf([]int{942100}, `SecRuleUpdateTargetById 942110 "!ARGS:comment"`)))

	err := checkWafDirectives(waf(nil, "SecRulee"))
	assert.ErrorIs(t, err, ErrInvalidWafDirectives)
	assert.EqualError(t, err, `wafPolicy: the WAF can't load these directives: unknown directive "secrulee"`)

	assert.ErrorIs(t, checkWafDirectives(waf([]int{-5})), ErrInvalidWafDirectives)
}
