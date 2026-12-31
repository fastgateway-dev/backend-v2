// Package cleanup holds the shared contract for deletes that remove objects
// from a cluster (or a DNS provider) before removing the database row that
// records them.
package cleanup

import (
	"errors"
	"fmt"
)

// ErrClusterCleanup marks a delete that stopped because removing the
// entity's objects from a cluster (or its DNS record from a provider) failed.
// The database row is kept so the delete can be retried: removing it first
// would leave the cluster objects behind with nothing left that knows they
// exist. Handlers map it to 502 Bad Gateway.
var ErrClusterCleanup = errors.New("cluster cleanup failed; the delete did not complete, retry it")

// Errors collects the failures of the independent cleanup steps of one
// delete, so every step still runs (removing as much as it can) and the
// caller decides once, at the end, whether the row may go.
type Errors struct {
	errs []error
}

// Add records err, prefixed with what, when it is non-nil.
func (c *Errors) Add(what string, err error) {
	if err != nil {
		c.errs = append(c.errs, fmt.Errorf("%s: %w", what, err))
	}
}

// Err returns nil when every step succeeded, else ErrClusterCleanup joined
// with each step's failure.
func (c *Errors) Err() error {
	if len(c.errs) == 0 {
		return nil
	}
	return Wrap(errors.Join(c.errs...))
}

// Wrap marks err as a cleanup failure; nil stays nil.
func Wrap(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%w: %w", ErrClusterCleanup, err)
}
