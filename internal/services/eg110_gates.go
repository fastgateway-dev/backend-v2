// Gates for values that only Envoy Gateway 1.10 and later accept, and checks
// for values it no longer accepts.

package services

import (
	"context"
	"errors"
	"fmt"
	"regexp"

	"github.com/fastgateway-dev/backend-v2/internal/capabilities"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/routeplan"
	"github.com/google/uuid"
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
	if lua == nil || lua.Type != "Inline" {
		return nil
	}
	if name, found := models.LuaBannedGlobal(lua.Inline); found {
		return fmt.Errorf("lua script uses %q, which Envoy Gateway 1.10 or later does not allow", name)
	}
	return nil
}

// strictEG110 reports whether the project's cluster enforces the stricter
// Envoy Gateway 1.10 rules. A nil caps skips them.
func strictEG110(ctx context.Context, caps l4VersionResolver, projectID uuid.UUID) bool {
	return caps != nil && caps.Has(ctx, projectID, capabilities.CapEG110StrictValidation)
}

// validateStrictEG110 applies the Envoy Gateway 1.10 OIDC issuer and Lua rules
// to a route write when the project's cluster enforces them.
func (w *routeWrite) validateStrictEG110(projectID uuid.UUID, sp *routeplan.SecurityPolicyInput, ext *routeplan.EnvoyExtensionPolicyInput) error {
	if !strictEG110(context.Background(), w.capabilities, projectID) {
		return nil
	}
	if sp != nil && sp.OIDC != nil {
		if err := validateOIDCIssuerStrict(sp.OIDC.Issuer); err != nil {
			return err
		}
	}
	if ext != nil {
		return validateLuaStrict(ext.Lua)
	}
	return nil
}
