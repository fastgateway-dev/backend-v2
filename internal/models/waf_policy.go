package models

import (
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// WafPolicy represents WAF (Web Application Firewall) policy configuration
type WafPolicy struct {
	ID        uuid.UUID       `gorm:"type:uuid;primary_key;default:gen_random_uuid()" json:"id"`
	RouteID   uuid.UUID       `gorm:"type:uuid;uniqueIndex;not null" json:"routeId"`
	ProjectID uuid.UUID       `gorm:"type:uuid;not null;index" json:"projectId"`
	Config    WafPolicyConfig `gorm:"type:jsonb" json:"config"`
	CreatedAt time.Time       `gorm:"not null;default:now()" json:"createdAt"`
	UpdatedAt time.Time       `gorm:"not null;default:now()" json:"updatedAt"`

	// Relationships
	Route   *Route   `gorm:"foreignKey:RouteID" json:"route,omitempty"`
	Project *Project `gorm:"foreignKey:ProjectID" json:"project,omitempty"`
}

// TableName returns the table name for WafPolicy
func (WafPolicy) TableName() string {
	return "waf_policies"
}

// Values of WafPolicyConfig.VMSharingScope. They are Envoy Gateway's own names.
const (
	WasmVMSharingPolicy    = "Policy"    // each route has its own Wasm VM; the default
	WasmVMSharingNamespace = "Namespace" // routes that set it share a VM within a Kubernetes namespace
)

// Values of WafPolicyConfig.FailStrategy. Envoy Gateway has only these two: it
// does not offer Envoy's reload-after-crash policy.
const (
	WafFailOpen   = "FailOpen"   // requests pass without the WAF
	WafFailClosed = "FailClosed" // requests get a 5xx
)

// WafPolicyConfig holds WAF configuration using coraza-proxy-wasm
type WafPolicyConfig struct {
	Mode             string   `json:"mode"`                       // "block" or "detect"
	Rulesets         []string `json:"rulesets,omitempty"`         // e.g., ["owasp-crs"]
	AnomalyThreshold *int     `json:"anomalyThreshold,omitempty"` // default: 5
	ParanoiaLevel    *int     `json:"paranoiaLevel,omitempty"`    // 1-4, default: 1
	DisabledRuleIDs  []int    `json:"disabledRuleIDs,omitempty"`  // rule IDs to skip
	CustomDirectives []string `json:"customDirectives,omitempty"` // raw SecRule directives

	// VMSharingScope says which routes share the Wasm VM that runs the WAF.
	// Empty means WasmVMSharingPolicy. WasmVMSharingNamespace requires Envoy
	// Gateway 1.10 or later. Each route keeps its own rules, but when a shared
	// VM crashes, all of its routes fail.
	VMSharingScope string `json:"vmSharingScope,omitempty"`

	// FailStrategy says what happens to requests when the WAF can't load or
	// crashes. New policies get WafFailOpen. Empty means WafFailClosed: that is
	// how policies saved before the field existed behave. It does not help with
	// an invalid custom directive: Envoy then rejects the whole listener update.
	FailStrategy string `json:"failStrategy,omitempty"`

	// DisabledProtections names the WafProtections that are off. It stores what
	// is off, so a policy from before the field existed has all of them on.
	DisabledProtections []string `json:"disabledProtections,omitempty"`

	// InspectRequestBody makes the WAF read the start of request bodies. Nil
	// means off: that is how policies saved before the field existed behave. It
	// requires Envoy Gateway 1.10 or later and an HTTP route.
	InspectRequestBody *bool `json:"inspectRequestBody,omitempty"`
}

// InspectsRequestBody reports whether the WAF reads request bodies.
func (c *WafPolicyConfig) InspectsRequestBody() bool {
	return c != nil && c.HasContent() && c.InspectRequestBody != nil && *c.InspectRequestBody
}

// Value implements the driver.Valuer interface
func (c WafPolicyConfig) Value() (driver.Value, error) {
	return json.Marshal(c)
}

// Scan implements the sql.Scanner interface
func (c *WafPolicyConfig) Scan(value interface{}) error {
	if value == nil {
		*c = WafPolicyConfig{}
		return nil
	}
	bytes, ok := value.([]byte)
	if !ok {
		return errors.New("type assertion to []byte failed")
	}
	return json.Unmarshal(bytes, c)
}

// IsEmpty checks if the config has no WAF configuration
func (c *WafPolicyConfig) IsEmpty() bool {
	return c.Mode == ""
}

// HasContent returns true if WAF is configured
func (c *WafPolicyConfig) HasContent() bool {
	return !c.IsEmpty()
}

// Validate validates the WAF policy config
func (c *WafPolicyConfig) Validate() error {
	if c.Mode == "" {
		return errors.New("mode is required")
	}
	if c.Mode != "block" && c.Mode != "detect" {
		return fmt.Errorf("mode must be 'block' or 'detect', got %q", c.Mode)
	}
	if c.ParanoiaLevel != nil {
		if *c.ParanoiaLevel < 1 || *c.ParanoiaLevel > 4 {
			return fmt.Errorf("paranoiaLevel must be between 1 and 4, got %d", *c.ParanoiaLevel)
		}
	}
	if c.AnomalyThreshold != nil {
		if *c.AnomalyThreshold < 1 {
			return fmt.Errorf("anomalyThreshold must be at least 1, got %d", *c.AnomalyThreshold)
		}
	}
	if err := ValidateVMSharingScope(c.VMSharingScope); err != nil {
		return err
	}
	if err := ValidateWafProtections(c.DisabledProtections); err != nil {
		return err
	}
	return ValidateWafFailStrategy(c.FailStrategy)
}

// ErrInvalidVMSharingScope rejects an unknown VMSharingScope.
var ErrInvalidVMSharingScope = fmt.Errorf("vmSharingScope must be %q or %q", WasmVMSharingPolicy, WasmVMSharingNamespace)

// ValidateVMSharingScope checks a WafPolicyConfig.VMSharingScope.
func ValidateVMSharingScope(scope string) error {
	switch scope {
	case "", WasmVMSharingPolicy, WasmVMSharingNamespace:
		return nil
	}
	return ErrInvalidVMSharingScope
}

// ErrInvalidWafFailStrategy rejects an unknown FailStrategy.
var ErrInvalidWafFailStrategy = fmt.Errorf("failStrategy must be %q or %q", WafFailOpen, WafFailClosed)

// ValidateWafFailStrategy checks a WafPolicyConfig.FailStrategy.
func ValidateWafFailStrategy(strategy string) error {
	switch strategy {
	case "", WafFailOpen, WafFailClosed:
		return nil
	}
	return ErrInvalidWafFailStrategy
}
