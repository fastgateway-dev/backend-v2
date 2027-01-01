//go:build e2e

package harness

import (
	"context"
	"fmt"
	"net/http"

	"github.com/fastgateway-dev/backend-v2/internal/services"
)

// GetDomainEntrypoint fetches GET /projects/:projectId/domains/:domainId/entrypoint.
func (a *API) GetDomainEntrypoint(ctx context.Context, projectID, domainID string) (services.DomainEntrypoint, error) {
	var out services.DomainEntrypoint
	_, err := a.Do(ctx, http.MethodGet, fmt.Sprintf("/projects/%s/domains/%s/entrypoint", projectID, domainID), nil, &out)
	return out, err
}
