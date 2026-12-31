// Gates for values that only Envoy Gateway 1.10 and later accept.

package services

import (
	"context"
	"errors"
	"fmt"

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
