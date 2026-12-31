//go:build e2e

package traffic

import (
	"context"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/fastgateway-dev/backend-v2/e2e/harness"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/routeplan"
)

// TestHealthCheckOptionsAccepted proves Envoy Gateway 1.10 accepts the active
// health check's protocol and disableConnectionReuse options: both reach the
// live BackendTrafficPolicy, it is Accepted, and traffic still flows.
func TestHealthCheckOptionsAccepted(t *testing.T) {
	harness.SkipIfBelowEG110(t, env.Cfg.EnvoyGatewayVersion)
	t.Parallel()

	timeout, interval := "2s", "3s"
	protocol := "HTTP1"
	disableReuse := true

	_, path, cfg := backendRouteConfig(t)
	cfg.BackendTrafficPolicy = &routeplan.BackendTrafficPolicyInput{
		HealthCheck: &models.HealthCheckConfig{
			Active: &models.ActiveHealthCheckConfig{
				Type:                   "HTTP",
				Timeout:                &timeout,
				Interval:               &interval,
				DisableConnectionReuse: &disableReuse,
				HTTP: &models.HTTPActiveHealthCheckConfig{
					Path:             "/",
					ExpectedStatuses: []int{200},
					Protocol:         &protocol,
				},
			},
		},
	}
	route := harness.NewFixture(t, env).Route(cfg)
	routeID := route.ID.String()

	ctx, cancel := context.WithTimeout(context.Background(), routeLiveTimeout+time.Minute)
	defer cancel()

	if err := harness.WaitForPolicyAccepted(ctx, env.Kube, harness.BackendTrafficPolicyGVR, env.Cfg.Namespace, routeID, time.Minute); err != nil {
		t.Fatal(err)
	}
	btp, err := env.Kube.GetUnstructuredByLabel(ctx, harness.BackendTrafficPolicyGVR, env.Cfg.Namespace, "fastgateway.dev/route-id="+routeID)
	if err != nil {
		t.Fatal(err)
	}
	if got, _, _ := unstructured.NestedBool(btp.Object, "spec", "healthCheck", "active", "disableConnectionReuse"); !got {
		t.Errorf("live BackendTrafficPolicy lacks healthCheck.active.disableConnectionReuse: %v", btp.Object["spec"])
	}
	if got, _, _ := unstructured.NestedString(btp.Object, "spec", "healthCheck", "active", "http", "protocol"); got != protocol {
		t.Errorf("live BackendTrafficPolicy healthCheck.active.http.protocol = %q, want %q", got, protocol)
	}

	resp, err := harness.WaitForRouteLive(ctx, func(ctx context.Context) (*harness.Response, error) {
		return env.GW.HTTP(ctx, "GET", path)
	}, routeLiveTimeout)
	if err != nil {
		t.Fatalf("route never became live: %v", err)
	}
	if resp.StatusCode != 200 {
		t.Fatalf("got status %d, want 200 (body: %s)", resp.StatusCode, truncate(resp.Body, 300))
	}
}

// TestCORSOriginRegex proves a CORS origin regex admits a matching origin's
// preflight and no other.
func TestCORSOriginRegex(t *testing.T) {
	harness.SkipIfBelowEG110(t, env.Cfg.EnvoyGatewayVersion)
	t.Parallel()

	_, path, cfg := backendRouteConfig(t)
	cfg.SecurityPolicy = &routeplan.SecurityPolicyInput{
		CORS: &models.CORSConfig{
			AllowOriginRegexes: []string{`^https://[a-z]+\.example\.com$`},
			AllowMethods:       []string{"GET"},
		},
	}
	harness.NewFixture(t, env).Route(cfg)

	ctx, cancel := context.WithTimeout(context.Background(), 2*routeLiveTimeout)
	defer cancel()

	preflight := func(origin string) func(context.Context) (*harness.Response, error) {
		return func(ctx context.Context) (*harness.Response, error) {
			return env.GW.HTTP(ctx, "OPTIONS", path,
				harness.WithHeader("Origin", origin),
				harness.WithHeader("Access-Control-Request-Method", "GET"),
			)
		}
	}

	const allowed = "https://app.example.com"
	if _, err := harness.WaitForRouteLive(ctx, preflight(allowed), routeLiveTimeout); err != nil {
		t.Fatalf("route never became live: %v", err)
	}
	if _, err := harness.WaitForResponse(ctx, preflight(allowed), func(r *harness.Response) bool {
		return r.Header.Get("Access-Control-Allow-Origin") == allowed
	}, routeLiveTimeout); err != nil {
		t.Fatalf("preflight from %s never got Access-Control-Allow-Origin: %v", allowed, err)
	}

	// Checked only after the allowed origin proves the policy is enforced.
	resp, err := preflight("https://evil.test")(ctx)
	if err != nil {
		t.Fatalf("preflight from https://evil.test: %v", err)
	}
	if got := resp.Header.Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("preflight from https://evil.test got Access-Control-Allow-Origin %q, want none", got)
	}
}
