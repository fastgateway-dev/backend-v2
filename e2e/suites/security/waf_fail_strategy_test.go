//go:build e2e

package security

import (
	"context"
	"testing"
	"time"

	"github.com/fastgateway-dev/backend-v2/e2e/harness"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/services"
)

// TestWAFFailStrategy deploys two routes whose WAF can't start, because of an
// unknown directive. The one created without a strategy must fail open and
// serve requests; the FailClosed one must answer 503.
//
// The open route goes first: once the later route answers 503, the earlier
// one's broken WAF is live too, so its 200 is not just a WAF still loading.
func TestWAFFailStrategy(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), 2*routeLiveTimeout+2*time.Minute)
	defer cancel()

	fx := harness.NewFixture(t, env)
	paths := map[string]string{}
	for _, strategy := range []string{"", models.WafFailClosed} {
		name, path := uniquePath(t)
		if strategy != "" {
			name, path = name+"-closed", path+"-closed"
		}
		waf := wafPolicy()
		waf.CustomDirectives = []string{"SecRuleThatDoesNotExist"}
		waf.FailStrategy = strategy
		route := fx.Route(services.CreateRouteInput{
			Name:   name,
			TeamID: teamID(t),
			Config: models.RouteConfig{
				RouteType: models.RouteTypeBackend,
				Matches:   []models.RouteMatch{{Path: &models.PathMatch{Type: "Prefix", Value: path}}},
				Backends: []models.RouteBackend{
					{Type: models.BackendTypeKubernetes, Namespace: backendNamespace, Service: nginxService, Port: nginxPort, Weight: 100},
				},
				URLRewrite: rewriteTo("/"),
			},
			WafPolicy: waf,
		})
		paths[strategy] = path
		if err := harness.WaitForPolicyAccepted(ctx, env.Kube, harness.EnvoyExtensionPolicyGVR, env.Cfg.Namespace, route.ID.String(), time.Minute); err != nil {
			t.Fatal(err)
		}
	}

	get := func(strategy string) func(context.Context) (*harness.Response, error) {
		return func(ctx context.Context) (*harness.Response, error) { return env.GW.HTTP(ctx, "GET", paths[strategy]) }
	}
	if _, err := waitForHTTPStatus(ctx, get(models.WafFailClosed), routeLiveTimeout, 503); err != nil {
		t.Fatalf("fail closed route: %v", err)
	}
	if _, err := waitForHTTPStatus(ctx, get(""), routeLiveTimeout, 200); err != nil {
		t.Fatalf("fail open route: %v", err)
	}
}
