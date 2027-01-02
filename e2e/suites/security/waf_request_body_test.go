//go:build e2e

package security

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/fastgateway-dev/backend-v2/e2e/harness"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/services"
)

const sqlInjection = "' union select password from users--"

// podinfoRoute is a route whose backend answers any method with 200: nginx
// answers a POST with its own 405.
func podinfoRoute(t *testing.T, name, path string) services.CreateRouteInput {
	t.Helper()
	return services.CreateRouteInput{
		Name:   name,
		TeamID: teamID(t),
		Config: models.RouteConfig{
			RouteType: models.RouteTypeBackend,
			Matches:   []models.RouteMatch{{Path: &models.PathMatch{Type: "Prefix", Value: path}}},
			Backends: []models.RouteBackend{
				{Type: models.BackendTypeKubernetes, Namespace: backendNamespace, Service: "podinfo", Port: 9898, Weight: 100},
			},
			URLRewrite: rewriteTo("/status/200"),
		},
	}
}

// TestWAFRequestBody checks that a new WAF finds an attack in a form, that
// uploads above Envoy Gateway's 32 KiB default still work, and that turning the
// WAF off removes it and the request buffer it needed.
func TestWAFRequestBody(t *testing.T) {
	harness.SkipIfBelowEG110(t, env.Cfg.EnvoyGatewayVersion)
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), 3*routeLiveTimeout)
	defer cancel()

	name, path := uniquePath(t)
	input := podinfoRoute(t, name, path)
	input.WafPolicy = wafPolicy() // says nothing about bodies: on is the default
	route := harness.NewFixture(t, env).Route(input)
	routeID := route.ID.String()

	// The fixture waits for the policies in input. This one is not in it.
	if err := harness.WaitForPolicyAccepted(ctx, env.Kube, harness.BackendTrafficPolicyGVR, env.Cfg.Namespace, routeID, time.Minute); err != nil {
		t.Fatal(err)
	}
	btp, err := env.Kube.GetUnstructuredByLabel(ctx, harness.BackendTrafficPolicyGVR, env.Cfg.Namespace, "fastgateway.dev/route-id="+routeID)
	if err != nil {
		t.Fatal(err)
	}
	if mode, _, _ := unstructured.NestedString(btp.Object, "spec", "requestBuffer", "mode"); mode != "LimitOnly" {
		t.Fatalf("live BackendTrafficPolicy: requestBuffer.mode = %q, want LimitOnly: %v", mode, btp.Object["spec"])
	}

	post := func(value, padding string) func(context.Context) (*harness.Response, error) {
		body := []byte("q=" + url.QueryEscape(value) + "&p=" + url.QueryEscape(padding))
		return func(ctx context.Context) (*harness.Response, error) {
			return env.GW.HTTP(ctx, "POST", path, harness.WithHeader("Content-Type", "application/x-www-form-urlencoded"), harness.WithBody(body))
		}
	}
	// The backend first: until Envoy has it, every answer is a 503, which the WAF
	// turns into a 403 at this paranoia level (rule 950100).
	if _, err := waitForHTTPStatus(ctx, post("hello", "x"), routeLiveTimeout, 200); err != nil {
		t.Fatalf("normal form: %v", err)
	}
	if _, err := waitForHTTPStatus(ctx, post(sqlInjection, "x"), routeLiveTimeout, 403); err != nil {
		t.Fatalf("SQL injection in a form: %v", err)
	}

	// The WAF is live now, so it holds the start of every body. Repeated,
	// because a limit that is too small only fails for some of the uploads: it
	// depends on how the body arrives.
	upload := post("hello", strings.Repeat("hello world ", 8500))
	var failed []string
	for i := range 30 {
		resp, err := harness.FirstResponse(ctx, upload)
		switch {
		case err != nil:
			failed = append(failed, fmt.Sprintf("%d at %s: %v", i, time.Now().UTC().Format("15:04:05.000"), err))
		case resp.StatusCode != 200:
			failed = append(failed, fmt.Sprintf("%d: status %d %s", i, resp.StatusCode, truncate(resp.Body, 100)))
		}
	}
	if len(failed) > 0 {
		t.Fatalf("%d of 30 uploads of 100 KB failed: %s\nEnvoy log for this route:\n%s", len(failed), strings.Join(failed, "; "), env.Kube.EnvoyRouteLog(ctx, env.Cfg.Namespace, name))
	}

	// Turning the WAF off sends no wafPolicy.
	if _, err := env.Editor.UpdateRoute(ctx, env.ProjectID, env.DomainID, routeID, services.UpdateRouteInput{
		Config: input.Config, ChangeDescription: "e2e: turn the WAF off",
	}); err != nil {
		t.Fatalf("update route: %v", err)
	}
	if err := env.Approver.ApproveAllStages(ctx, env.ProjectID, routeID); err != nil {
		t.Fatalf("approve update: %v", err)
	}
	if err := env.Editor.DeployRoute(ctx, env.ProjectID, env.DomainID, routeID); err != nil {
		t.Fatalf("deploy update: %v", err)
	}
	if _, err := waitForHTTPStatus(ctx, post(sqlInjection, "x"), routeLiveTimeout, 200); err != nil {
		t.Fatalf("WAF turned off, but: %v", err)
	}
	if left, err := env.Kube.GetUnstructuredByLabel(ctx, harness.BackendTrafficPolicyGVR, env.Cfg.Namespace, "fastgateway.dev/route-id="+routeID); err == nil {
		t.Fatalf("BackendTrafficPolicy %s is still there", left.GetName())
	} else if !strings.Contains(err.Error(), "no backendtrafficpolicies found") {
		t.Fatal(err)
	}
}

// TestWAFDisabledProtection checks that a protection that is off lets its attack
// through, and that the others stay on.
func TestWAFDisabledProtection(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), 2*routeLiveTimeout)
	defer cancel()

	name, path := uniquePath(t)
	input := podinfoRoute(t, name, path)
	input.WafPolicy = wafPolicy()
	input.WafPolicy.ParanoiaLevel = nil
	input.WafPolicy.DisabledProtections = []string{"sql-injection"}
	harness.NewFixture(t, env).Route(input)

	get := func(value string) func(context.Context) (*harness.Response, error) {
		return func(ctx context.Context) (*harness.Response, error) {
			return env.GW.HTTP(ctx, "GET", path+"?q="+url.QueryEscape(value))
		}
	}
	if _, err := waitForHTTPStatus(ctx, get("hello"), routeLiveTimeout, 200); err != nil {
		t.Fatalf("normal request: %v", err)
	}
	// First, so that the 200 below is not just a WAF that is still loading.
	if _, err := waitForHTTPStatus(ctx, get("<script>alert(1)</script>"), routeLiveTimeout, 403); err != nil {
		t.Fatalf("XSS: %v", err)
	}
	resp, err := harness.FirstResponse(ctx, get(sqlInjection))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 {
		t.Fatalf("SQL injection with its protection off: status %d, want 200", resp.StatusCode)
	}
}
