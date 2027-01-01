// Gates for values that only Envoy Gateway 1.10 and later accept, and checks
// for values it no longer accepts.

package services

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"

	"github.com/fastgateway-dev/backend-v2/internal/capabilities"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/routeplan"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// ErrNeedsEnvoyGateway110 marks a write rejected because it sets a value the
// project's cluster is too old for. checkGates prefixes the field name.
var ErrNeedsEnvoyGateway110 = errors.New("requires Envoy Gateway 1.10 or later")

// gatedValue is one input value that needs a cluster capability.
type gatedValue struct {
	Capability string // capabilities.Cap* name
	Field      string // field name reported to the caller
	Set        bool   // the new value is non-empty
	Changed    bool   // it differs from the stored value; on create, equals Set
}

// checkGates rejects the first value that is newly set or changed while the
// project's cluster lacks its capability. Unchanged values pass, so objects
// saved before a cluster change stay editable. A nil caps skips the check.
func checkGates(ctx context.Context, caps l4VersionResolver, projectID uuid.UUID, vals []gatedValue) error {
	if caps == nil {
		return nil
	}
	for _, v := range vals {
		if v.Set && v.Changed && !caps.Has(ctx, projectID, v.Capability) {
			return fmt.Errorf("%s %w", v.Field, ErrNeedsEnvoyGateway110)
		}
	}
	return nil
}

// oidcIssuerStrictPattern is the pattern Envoy Gateway 1.10's CRD puts on an
// OIDC issuer: https, with no user info, query or fragment.
var oidcIssuerStrictPattern = regexp.MustCompile(`^https://[^/?#@]+(/[^?#]*)?$`)

// validateOIDCIssuerStrict rejects an issuer Envoy Gateway 1.10 would refuse.
func validateOIDCIssuerStrict(issuer string) error {
	if !oidcIssuerStrictPattern.MatchString(issuer) {
		return fmt.Errorf("OIDC issuer must match %s on Envoy Gateway 1.10 or later", oidcIssuerStrictPattern)
	}
	return nil
}

// validateLuaStrict rejects an inline Lua script Envoy Gateway 1.10 would
// refuse. A referenced script (ValueRef) cannot be inspected here.
func validateLuaStrict(lua *models.LuaExtensionConfig) error {
	if !inlineLua(lua) {
		return nil
	}
	if name, found := models.LuaBannedGlobal(lua.Inline); found {
		return fmt.Errorf("lua script uses %q, which Envoy Gateway 1.10 or later does not allow", name)
	}
	return nil
}

// inlineLua reports whether lua carries a script that can be inspected.
func inlineLua(lua *models.LuaExtensionConfig) bool {
	return lua != nil && lua.Type == "Inline"
}

// strictEG110 reports whether the project's cluster enforces the stricter
// Envoy Gateway 1.10 rules. A nil caps skips them.
func strictEG110(ctx context.Context, caps l4VersionResolver, projectID uuid.UUID) bool {
	return caps != nil && caps.Has(ctx, projectID, capabilities.CapEG110StrictValidation)
}

// validateStrictEG110 applies the Envoy Gateway 1.10 OIDC issuer and Lua rules
// to a route write when the project's cluster enforces them.
func (w *routeWrite) validateStrictEG110(projectID uuid.UUID, sp *routeplan.SecurityPolicyInput, ext *routeplan.EnvoyExtensionPolicyInput) error {
	hasOIDC := sp != nil && sp.OIDC != nil
	hasLua := ext != nil && inlineLua(ext.Lua)
	if (!hasOIDC && !hasLua) || !strictEG110(context.Background(), w.capabilities, projectID) {
		return nil
	}
	if hasOIDC {
		if err := validateOIDCIssuerStrict(sp.OIDC.Issuer); err != nil {
			return err
		}
	}
	if ext != nil {
		return validateLuaStrict(ext.Lua)
	}
	return nil
}

// checkHealthCheckOptions gates the active health check options that need
// Envoy Gateway 1.10. routeID names the route whose stored policy the input is
// compared with; it is nil on create.
func (w *routeWrite) checkHealthCheckOptions(projectID uuid.UUID, routeID *uuid.UUID, btp *routeplan.BackendTrafficPolicyInput) error {
	if w.capabilities == nil || btp == nil || !healthCheckOptionsSet(btp.HealthCheck) {
		return nil
	}
	var stored *models.HealthCheckConfig
	if routeID != nil {
		policy, err := w.backendTrafficPolicyRepo.GetByRouteID(*routeID)
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		if err == nil && policy != nil {
			stored = policy.Config.HealthCheck
		}
	}
	disableReuse, protocol, hostname := healthCheckOptions(btp.HealthCheck)
	storedReuse, storedProtocol, storedHostname := healthCheckOptions(stored)
	// Each option is gated on its own, so removing or keeping one never counts
	// as a change to another.
	gate := func(field string, set bool, value, storedValue any) gatedValue {
		return gatedValue{
			Capability: capabilities.CapHealthCheckOptions,
			Field:      "healthCheck.active." + field,
			Set:        set,
			Changed:    !reflect.DeepEqual(value, storedValue),
		}
	}
	return checkGates(context.Background(), w.capabilities, projectID, []gatedValue{
		gate("disableConnectionReuse", disableReuse != nil, disableReuse, storedReuse),
		gate("http.protocol", protocol != nil, protocol, storedProtocol),
		gate("grpc.hostname", hostname != nil, hostname, storedHostname),
	})
}

// healthCheckOptions returns the active health check fields that need Envoy
// Gateway 1.10, nil for each one that is unset.
func healthCheckOptions(hc *models.HealthCheckConfig) (disableReuse *bool, protocol, hostname *string) {
	if hc == nil || hc.Active == nil {
		return nil, nil, nil
	}
	if hc.Active.HTTP != nil {
		protocol = hc.Active.HTTP.Protocol
	}
	if hc.Active.GRPC != nil {
		hostname = hc.Active.GRPC.Hostname
	}
	return hc.Active.DisableConnectionReuse, protocol, hostname
}

// healthCheckOptionsSet reports whether any of those fields is set.
func healthCheckOptionsSet(hc *models.HealthCheckConfig) bool {
	disableReuse, protocol, hostname := healthCheckOptions(hc)
	return disableReuse != nil || protocol != nil || hostname != nil
}

// checkCORSOriginRegexes gates cors.allowOriginRegexes; reordering them is not
// a change. routeID names the route
// whose stored policy the input is compared with; it is nil on create.
func (w *routeWrite) checkCORSOriginRegexes(projectID uuid.UUID, routeID *uuid.UUID, sp *routeplan.SecurityPolicyInput) error {
	if w.capabilities == nil || sp == nil || sp.CORS == nil || len(sp.CORS.AllowOriginRegexes) == 0 {
		return nil
	}
	var stored []string
	if routeID != nil {
		policy, err := w.securityPolicyRepo.GetByRouteID(*routeID)
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		if err == nil && policy != nil && policy.Config.CORS != nil {
			stored = policy.Config.CORS.AllowOriginRegexes
		}
	}
	return checkGates(context.Background(), w.capabilities, projectID, []gatedValue{{
		Capability: capabilities.CapCORSOriginRegex,
		Field:      "cors.allowOriginRegexes",
		Set:        true,
		Changed:    !sameElements(sp.CORS.AllowOriginRegexes, stored),
	}})
}

// checkWAFVMSharing rejects an unknown wafPolicy.vmSharingScope and gates
// Namespace, the only value Envoy Gateway before 1.10 can't do. routeID names
// the route whose stored policy the input is compared with; it is nil on create.
func (w *routeWrite) checkWAFVMSharing(projectID uuid.UUID, routeID *uuid.UUID, waf *routeplan.WafPolicyInput) error {
	if waf == nil {
		return nil
	}
	if err := models.ValidateVMSharingScope(waf.VMSharingScope); err != nil {
		return fmt.Errorf("wafPolicy.%w", err)
	}
	if w.capabilities == nil || waf.VMSharingScope != models.WasmVMSharingNamespace {
		return nil
	}
	var stored string
	if routeID != nil {
		policy, err := w.wafPolicyRepo.GetByRouteID(*routeID)
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		if err == nil && policy != nil {
			stored = policy.Config.VMSharingScope
		}
	}
	return checkGates(context.Background(), w.capabilities, projectID, []gatedValue{{
		Capability: capabilities.CapWasmVMSharing,
		Field:      "wafPolicy.vmSharingScope",
		Set:        true,
		Changed:    stored != models.WasmVMSharingNamespace,
	}})
}

// checkUDPClientIPRules gates config.clientIPRules on UDP routes; TCP needs no
// gate beyond streams themselves. stored is the rules of the route being
// updated, nil on create. rules must already be normalized.
func (w *routeWrite) checkUDPClientIPRules(projectID uuid.UUID, protocol models.RouteProtocol, rules, stored *models.L4ClientIPRules) error {
	if protocol != models.RouteProtocolUDP || rules.IsEmpty() {
		return nil
	}
	return checkGates(context.Background(), w.capabilities, projectID, []gatedValue{{
		Capability: capabilities.CapUDPClientIPRules,
		Field:      "config.clientIPRules",
		Set:        true,
		Changed:    !sameClientIPRules(rules, stored),
	}})
}

// sameElements reports whether a and b hold the same values in any order.
// Neither slice is modified.
func sameElements(a, b []string) bool {
	return slices.Equal(slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b)))
}

// sameClientIPRules compares normalized rules with stored ones, ignoring order
// within each list. The stored rules are normalized on a copy so the stored
// route is not modified.
func sameClientIPRules(rules, stored *models.L4ClientIPRules) bool {
	if stored == nil {
		return false
	}
	normalized := *stored
	// Entries that no longer validate are compared as stored.
	_ = normalized.Normalize()
	return sameElements(rules.Allow, normalized.Allow) && sameElements(rules.Deny, normalized.Deny)
}
