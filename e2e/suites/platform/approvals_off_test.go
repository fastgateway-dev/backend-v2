//go:build e2e

package platform

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/fastgateway-dev/backend-v2/e2e/harness"
	"github.com/fastgateway-dev/backend-v2/internal/routeplan"
	"github.com/fastgateway-dev/backend-v2/internal/services"
)

func setApprovalEnabled(ctx context.Context, enabled bool) error {
	_, err := env.Admin.Do(ctx, http.MethodPatch, "/projects/"+env.ProjectID, services.UpdateProjectInput{ApprovalEnabled: &enabled}, nil)
	return err
}

// TestRouteLifecycleWithApprovalsOff creates, edits and deletes a route in a
// project that has approvals turned off, and checks each change in the gateway.
//
// Not parallel: it changes the shared project. Go starts the parallel tests of
// this package only when the serial ones are done, and the suites run one at a
// time (-p 1).
func TestRouteLifecycleWithApprovalsOff(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*routeLiveTimeout+60*time.Second)
	defer cancel()

	t.Cleanup(func() {
		if err := setApprovalEnabled(context.Background(), true); err != nil {
			t.Errorf("cleanup: turn approvals on again: %v", err)
		}
	})
	if err := setApprovalEnabled(ctx, false); err != nil {
		t.Fatalf("turn approvals off: %v", err)
	}

	_, path, cfg := versionedRouteConfig(t, "1")
	allow := func(cidr string) *routeplan.SecurityPolicyInput {
		return &routeplan.SecurityPolicyInput{Authorization: &routeplan.AuthorizationInput{AllowedCIDRs: []string{cidr}}}
	}
	probe := func(ctx context.Context) (*harness.Response, error) { return env.GW.HTTP(ctx, "GET", path) }

	// Create: the allowlist lets nobody in, so a 403 proves that it was saved.
	cfg.SecurityPolicy = allow("192.0.2.0/24")
	route, err := env.Editor.CreateRoute(ctx, env.ProjectID, env.DomainID, cfg)
	if err != nil {
		t.Fatalf("create route: %v", err)
	}
	id, deleted := route.ID.String(), false
	t.Cleanup(func() {
		if deleted {
			return
		}
		// Approvals are still off: this cleanup runs before the one above.
		if err := env.Editor.DeleteRoute(context.Background(), env.ProjectID, env.DomainID, id); err != nil {
			t.Errorf("cleanup: delete route: %v", err)
		}
		if err := env.Editor.DeployRoute(context.Background(), env.ProjectID, env.DomainID, id); err != nil {
			t.Errorf("cleanup: deploy delete: %v", err)
		}
	})
	if err := env.Editor.DeployRoute(ctx, env.ProjectID, env.DomainID, id); err != nil {
		t.Fatalf("deploy create: %v", err)
	}
	if _, err := waitForHTTPStatus(ctx, probe, routeLiveTimeout, 403); err != nil {
		t.Fatalf("new route must have its IP allowlist: %v", err)
	}

	// Edit: let everybody in, and change a header.
	cfg.Config.ResponseHeaderModifier.Set[0].Value = "2"
	if _, err := env.Editor.UpdateRoute(ctx, env.ProjectID, env.DomainID, id, services.UpdateRouteInput{
		Config: cfg.Config, SecurityPolicy: allow("0.0.0.0/0"),
	}); err != nil {
		t.Fatalf("update route: %v", err)
	}
	if err := env.Editor.DeployRoute(ctx, env.ProjectID, env.DomainID, id); err != nil {
		t.Fatalf("deploy update: %v", err)
	}
	resp, err := waitForHTTPStatus(ctx, probe, routeLiveTimeout, 200)
	if err != nil {
		t.Fatalf("edited route must have the new allowlist: %v", err)
	}
	if got := resp.Header.Get("X-E2E-Version"); got != "2" {
		t.Errorf("X-E2E-Version = %q after the edit, want 2", got)
	}

	// Delete: the route must leave the gateway.
	if err := env.Editor.DeleteRoute(ctx, env.ProjectID, env.DomainID, id); err != nil {
		t.Fatalf("delete route: %v", err)
	}
	if err := env.Editor.DeployRoute(ctx, env.ProjectID, env.DomainID, id); err != nil {
		t.Fatalf("deploy delete: %v", err)
	}
	deleted = true
	if _, err := waitForHTTPStatus(ctx, probe, routeLiveTimeout, 404); err != nil {
		t.Fatalf("deleted route is still served: %v", err)
	}
}
