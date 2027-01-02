package routeplan

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/fastgateway-dev/backend-v2/internal/models"
)

// CorazaDirectivesConfig is the JSON config format for coraza-proxy-wasm
type CorazaDirectivesConfig struct {
	DirectivesMap     map[string][]string `json:"directives_map"`
	DefaultDirectives string              `json:"default_directives"`
}

// wafBodyDirectives make the WAF read the first 16 KB of a request body and
// leave the rest unchecked. Coraza only parses XML and JSON when a rule asks for
// it. A longer limit needs more CPU per request, and more than
// WafRequestBufferLimit would make Envoy answer large uploads with a 413.
var wafBodyDirectives = []string{
	`SecRequestBodyAccess On`,
	`SecRequestBodyLimit 16384`,
	`SecRequestBodyLimitAction ProcessPartial`,
	`SecRule REQUEST_HEADERS:Content-Type "@rx ^[^a-z]*(?:application(?:/soap\+|/)|text/)xml" "id:890001,phase:1,t:none,t:lowercase,pass,nolog,ctl:requestBodyProcessor=XML"`,
	`SecRule REQUEST_HEADERS:Content-Type "@rx ^[^a-z]*application/(?:[^\s;,]*[+])?json" "id:890002,phase:1,t:none,t:lowercase,pass,nolog,ctl:requestBodyProcessor=JSON"`,
	// The cut can land inside a character or its %XX code. Don't let the CRS
	// encoding rules count that against the request.
	`SecRule INBOUND_DATA_ERROR "@eq 1" "id:890003,phase:2,t:none,pass,nolog,ctl:ruleRemoveById=920240,ctl:ruleRemoveById=920250"`,
}

// CorazaDirectives lists the directives that a WAF runs with, in order.
func CorazaDirectives(config *models.WafPolicyConfig) []string {
	directives := []string{}

	// 1. SecRuleEngine based on mode
	if config.Mode == "block" {
		directives = append(directives, "SecRuleEngine On")
	} else {
		directives = append(directives, "SecRuleEngine DetectionOnly")
	}

	// 2. Request body checks
	if config.InspectsRequestBody() {
		directives = append(directives, wafBodyDirectives...)
	}

	// 3. Paranoia level (default 1)
	paranoiaLevel := 1
	if config.ParanoiaLevel != nil {
		paranoiaLevel = *config.ParanoiaLevel
	}
	directives = append(directives, fmt.Sprintf(
		`SecAction "id:900000,phase:1,pass,t:none,nolog,setvar:tx.blocking_paranoia_level=%d"`,
		paranoiaLevel,
	))

	// 4. Anomaly threshold (default 5)
	anomalyThreshold := 5
	if config.AnomalyThreshold != nil {
		anomalyThreshold = *config.AnomalyThreshold
	}
	directives = append(directives, fmt.Sprintf(
		`SecAction "id:900110,phase:1,pass,t:none,nolog,setvar:tx.inbound_anomaly_score_threshold=%d"`,
		anomalyThreshold,
	))

	// 5. OWASP CRS rulesets, without the protections that are off
	for _, ruleset := range config.Rulesets {
		if ruleset == "owasp-crs" {
			directives = append(directives, "Include @crs-setup-conf")
			directives = append(directives, "Include @owasp_crs/*.conf")
			for _, protection := range models.WafProtections {
				if slices.Contains(config.DisabledProtections, protection.Name) {
					for _, ids := range protection.RuleRanges {
						directives = append(directives, "SecRuleRemoveById "+ids)
					}
				}
			}
			break
		}
	}

	// 6. Disabled rule IDs
	for _, ruleID := range config.DisabledRuleIDs {
		directives = append(directives, fmt.Sprintf("SecRuleRemoveById %d", ruleID))
	}

	// 7. Custom directives (trimmed, non-empty only)
	for _, directive := range config.CustomDirectives {
		trimmed := strings.TrimSpace(directive)
		if trimmed != "" {
			directives = append(directives, trimmed)
		}
	}

	return directives
}

// BuildCorazaDirectives builds coraza directives JSON from WafPolicyConfig
// Returns empty string if config is nil or empty
func BuildCorazaDirectives(config *models.WafPolicyConfig) (string, error) {
	if config == nil || config.IsEmpty() {
		return "", nil
	}

	// Build the coraza config structure
	corazaConfig := CorazaDirectivesConfig{
		DirectivesMap: map[string][]string{
			"default": CorazaDirectives(config),
		},
		DefaultDirectives: "default",
	}

	// Marshal to JSON
	jsonBytes, err := json.Marshal(corazaConfig)
	if err != nil {
		return "", fmt.Errorf("failed to marshal coraza config: %w", err)
	}

	return string(jsonBytes), nil
}
