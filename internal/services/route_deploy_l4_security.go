package services

import (
	"context"

	"github.com/fastgateway-dev/backend-v2/internal/kubernetes"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/routeplan"
)

// applyL4SecurityPolicy makes the cluster match the L4 route's client IP
// rules: it creates or updates the SecurityPolicy when the route has rules and
// deletes it when it has none, so removed rules stop applying.
func (d *routeDeploy) applyL4SecurityPolicy(ctx context.Context, route *models.Route, stream *models.Stream) error {
	cfg := routeplan.BuildL4SecurityPolicyConfig(route, stream)
	if cfg == nil {
		return d.removeL4SecurityPolicy(ctx, route, stream)
	}
	return d.k8sPolicies.UpdateSecurityPolicy(ctx, stream.ProjectID, cfg)
}

// removeL4SecurityPolicy deletes the L4 route's SecurityPolicy (a missing
// object is not an error: the applier tolerates NotFound). The rules live in
// route.Config, so there is no database record to remove.
func (d *routeDeploy) removeL4SecurityPolicy(ctx context.Context, route *models.Route, stream *models.Stream) error {
	return d.k8sPolicies.DeleteSecurityPolicy(ctx, stream.ProjectID, stream.Namespace, kubernetes.SecurityPolicyName(route.K8sRouteName))
}
