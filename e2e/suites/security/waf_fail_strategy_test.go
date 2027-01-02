//go:build e2e

package security

import (
	"context"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/fastgateway-dev/backend-v2/e2e/harness"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/services"
)

// TestWAFFailStrategy checks that the strategy reaches the live policy, and
// that a healthy WAF blocks attacks with either one.
//
// It does not break a WAF to see the strategy at work. The way to do that from
// here, an invalid directive, makes Envoy reject the whole listener update, so
// no later change reaches the Gateway that all these tests share.
func TestWAFFailStrategy(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		strategy string
		failOpen bool
	}{
		"default": {"", true},
		"closed":  {models.WafFailClosed, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), routeLiveTimeout+2*time.Minute)
			defer cancel()

			routeName, path := uniquePath(t)
			waf := wafPolicy()
			waf.FailStrategy = tc.strategy
			route := harness.NewFixture(t, env).Route(services.CreateRouteInput{
				Name:   routeName,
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

			routeID := route.ID.String()
			if err := harness.WaitForPolicyAccepted(ctx, env.Kube, harness.EnvoyExtensionPolicyGVR, env.Cfg.Namespace, routeID, time.Minute); err != nil {
				t.Fatal(err)
			}
			eep, err := env.Kube.GetUnstructuredByLabel(ctx, harness.EnvoyExtensionPolicyGVR, env.Cfg.Namespace, "fastgateway.dev/route-id="+routeID)
			if err != nil {
				t.Fatal(err)
			}
			wasm, _, err := unstructured.NestedSlice(eep.Object, "spec", "wasm")
			if err != nil || len(wasm) != 1 {
				t.Fatalf("live EnvoyExtensionPolicy: %d wasm entries, want 1 (err: %v)", len(wasm), err)
			}
			// Kubernetes fills in false when the field is left out.
			if got, _, err := unstructured.NestedBool(wasm[0].(map[string]any), "failOpen"); err != nil || got != tc.failOpen {
				t.Fatalf("live EnvoyExtensionPolicy: failOpen = %v, want %v (err: %v)", got, tc.failOpen, err)
			}

			attack := func(ctx context.Context) (*harness.Response, error) {
				return env.GW.HTTP(ctx, "GET", path+"?id=1%27%20OR%20%271%27=%271")
			}
			if _, err := waitForHTTPStatus(ctx, attack, routeLiveTimeout, 403); err != nil {
				t.Fatalf("SQL injection: %v", err)
			}
		})
	}
}
