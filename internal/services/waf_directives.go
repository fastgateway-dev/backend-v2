package services

import (
	"errors"
	"fmt"

	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/routeplan"
	"github.com/fastgateway-dev/backend-v2/internal/wafcheck"
)

// ErrInvalidWafDirectives rejects directives that the WAF can't load.
var ErrInvalidWafDirectives = errors.New("the WAF can't load these directives")

// checkWafDirectives refuses a WAF that would not start. Envoy rejects the
// update of the whole listener for one of those, so it would stop every later
// change to the Gateway and not only this route.
func checkWafDirectives(waf *routeplan.WafPolicyInput) error {
	// The other settings are validated on their own and can't break the WAF.
	if waf == nil || waf.Mode == "" || (len(waf.CustomDirectives) == 0 && len(waf.DisabledRuleIDs) == 0) {
		return nil
	}
	err := wafcheck.Check(routeplan.CorazaDirectives(&models.WafPolicyConfig{
		Mode:             waf.Mode,
		Rulesets:         waf.Rulesets,
		AnomalyThreshold: waf.AnomalyThreshold,
		ParanoiaLevel:    waf.ParanoiaLevel,
		DisabledRuleIDs:  waf.DisabledRuleIDs,
		CustomDirectives: waf.CustomDirectives,
	}))
	if err != nil {
		return fmt.Errorf("wafPolicy: %w: %w", ErrInvalidWafDirectives, err)
	}
	return nil
}
