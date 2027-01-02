//go:build e2e

package domain

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/fastgateway-dev/backend-v2/e2e/harness"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/routeplan"
	"github.com/fastgateway-dev/backend-v2/internal/services"
)

// TestWAFRequestBufferKeepsDomainTrafficPolicy checks that the policy FastGateway
// adds to a route whose WAF reads bodies does not replace the domain's: a 100 KB
// upload only gets through with the route's buffer, and a response is only
// compressed by the domain's setting.
//
// Not parallel: it changes the domain that all these tests share.
func TestWAFRequestBufferKeepsDomainTrafficPolicy(t *testing.T) {
	harness.SkipIfBelowEG110(t, env.Cfg.EnvoyGatewayVersion)

	ctx, cancel := context.WithTimeout(context.Background(), 2*routeLiveTimeout)
	defer cancel()

	cleanupDomainSettings(t, false)
	t.Cleanup(func() { cleanupDomainSettings(t, true) })
	if _, err := updateDomainSettings(ctx, env.ProjectID, env.DomainID, services.UpdateDomainSettingsInput{
		BackendTrafficPolicy: &models.BackendTrafficPolicyConfig{Compression: []models.CompressionConfig{{Type: "Gzip"}}},
	}); err != nil {
		t.Fatalf("update domain settings: %v", err)
	}

	name, path := uniquePath(t)
	route := harness.NewFixture(t, env).Route(services.CreateRouteInput{
		Name:   name,
		TeamID: teamID(t),
		Config: models.RouteConfig{
			RouteType: models.RouteTypeBackend,
			Matches:   []models.RouteMatch{{Path: &models.PathMatch{Type: "Prefix", Value: path}}},
			Backends: []models.RouteBackend{
				{Type: models.BackendTypeKubernetes, Namespace: backendNamespace, Service: "podinfo", Port: 9898, Weight: 100},
			},
			URLRewrite: rewriteTo("/"),
		},
		WafPolicy: &routeplan.WafPolicyInput{Mode: "block", Rulesets: []string{"owasp-crs"}},
	})
	if err := harness.WaitForPolicyAccepted(ctx, env.Kube, harness.BackendTrafficPolicyGVR, env.Cfg.Namespace, route.ID.String(), time.Minute); err != nil {
		t.Fatal(err)
	}

	post := func(body string) func(context.Context) (*harness.Response, error) {
		return func(ctx context.Context) (*harness.Response, error) {
			return env.GW.HTTP(ctx, "POST", path+"/status/200",
				harness.WithHeader("Content-Type", "application/x-www-form-urlencoded"), harness.WithBody([]byte(body)))
		}
	}
	if _, err := waitForHTTPStatus(ctx, post("q=hello"), routeLiveTimeout, 200); err != nil {
		t.Fatalf("normal form: %v", err)
	}
	if _, err := waitForHTTPStatus(ctx, post("q=%27+union+select+password+from+users--"), routeLiveTimeout, 403); err != nil {
		t.Fatalf("SQL injection in a form: %v", err)
	}
	// The WAF reads bodies now, so this needs the route's own setting.
	upload := post("q=" + strings.Repeat("hello+world+", 8500))
	var failed []string
	for i := range 30 {
		resp, err := harness.FirstResponse(ctx, upload)
		switch {
		case err != nil:
			failed = append(failed, fmt.Sprintf("%d at %s: %v", i, time.Now().UTC().Format("15:04:05.000"), err))
		case resp.StatusCode != 200:
			failed = append(failed, fmt.Sprintf("%d: status %d", i, resp.StatusCode))
		}
	}
	if len(failed) > 0 {
		t.Fatalf("%d of 30 uploads of 100 KB failed: %s\nEnvoy log for this route:\n%s", len(failed), strings.Join(failed, "; "), env.Kube.EnvoyRouteLog(ctx, env.Cfg.Namespace, name))
	}

	get := func(ctx context.Context) (*harness.Response, error) {
		return env.GW.HTTP(ctx, "GET", path+"/api/info", harness.WithHeader("Accept-Encoding", "gzip"))
	}
	resp, err := harness.WaitForResponse(ctx, get, func(r *harness.Response) bool {
		return r.StatusCode == 200 && r.Header.Get("Content-Encoding") == "gzip"
	}, routeLiveTimeout)
	if err != nil {
		if resp != nil {
			t.Fatalf("the domain's compression is gone: status %d, Content-Encoding %q: %v", resp.StatusCode, resp.Header.Get("Content-Encoding"), err)
		}
		t.Fatalf("the domain's compression is gone: %v", err)
	}
}
