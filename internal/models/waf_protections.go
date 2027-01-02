package models

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// WafProtection is a group of OWASP CRS rules that a user can turn off by name.
type WafProtection struct {
	Name       string   // API value
	RuleRanges []string // CRS rule IDs, as SecRuleRemoveById takes them
}

// WafProtections lists every protection. Both WAF builds have all of these
// rule groups.
var WafProtections = []WafProtection{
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
}

// ErrInvalidWafProtection rejects an unknown name in DisabledProtections.
var ErrInvalidWafProtection = errors.New("disabledProtections has an unknown value")

// ValidateWafProtections checks a WafPolicyConfig.DisabledProtections.
func ValidateWafProtections(names []string) error {
	valid := make([]string, len(WafProtections))
	for i, p := range WafProtections {
		valid[i] = p.Name
	}
	for _, name := range names {
		if !slices.Contains(valid, name) {
			return fmt.Errorf("%w: %q, use one of %s", ErrInvalidWafProtection, name, strings.Join(valid, ", "))
		}
	}
	return nil
}
