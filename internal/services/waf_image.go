package services

import (
	"context"

	"github.com/fastgateway-dev/backend-v2/internal/capabilities"
	"github.com/fastgateway-dev/backend-v2/internal/routeplan"
	"github.com/google/uuid"
)

// wafConfigFor picks the WAF image for the project's cluster. Deploys,
// previews and approval diffs all go through it, so they show the same image.
func wafConfigFor(caps l4VersionResolver, projectID uuid.UUID, cfg routeplan.WAFConfig) routeplan.WAFConfig {
	return cfg.ForCluster(caps != nil && caps.Has(context.Background(), projectID, capabilities.CapWAFGoBuild))
}
