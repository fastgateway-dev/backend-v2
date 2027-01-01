//go:build e2e

package security

import (
	"context"
	"fmt"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/fastgateway-dev/backend-v2/e2e/harness"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/services"
)

// TestWAFSharedVMKeepsRulesApart deploys two WAF routes that share one Wasm
// VM (vmSharingScope: Namespace), one only detecting and one blocking. The same
// attack must pass the first and be blocked on the second, which proves each
// route keeps its own rules inside the shared VM.
//
// The detecting route goes first: once the later route answers 403, the
// earlier one's WAF is live too, so its 200 is not just a WAF still loading.
func TestWAFSharedVMKeepsRulesApart(t *testing.T) {
	harness.SkipIfBelowEG110(t, env.Cfg.EnvoyGatewayVersion)
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), 2*routeLiveTimeout+2*time.Minute)
	defer cancel()

	fx := harness.NewFixture(t, env)
	paths := map[string]string{}
	for _, mode := range []string{"detect", "block"} {
		name, path := uniquePath(t)
		name, path = name+"-"+mode, path+"-"+mode
		waf := wafPolicy()
		waf.Mode = mode
		waf.VMSharingScope = models.WasmVMSharingNamespace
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
		paths[mode] = path

		routeID := route.ID.String()
		if err := harness.WaitForPolicyAccepted(ctx, env.Kube, harness.EnvoyExtensionPolicyGVR, env.Cfg.Namespace, routeID, time.Minute); err != nil {
			t.Fatal(err)
		}
		eep, err := env.Kube.GetUnstructuredByLabel(ctx, harness.EnvoyExtensionPolicyGVR, env.Cfg.Namespace, "fastgateway.dev/route-id="+routeID)
		if err != nil {
			t.Fatal(err)
		}
		if err := checkSharedVM(eep); err != nil {
			t.Fatalf("%s route: %v", mode, err)
		}
	}

	attack := func(mode string) func(context.Context) (*harness.Response, error) {
		return func(ctx context.Context) (*harness.Response, error) {
			return env.GW.HTTP(ctx, "GET", paths[mode]+"?id=1%27%20OR%20%271%27=%271")
		}
	}
	if _, err := waitForHTTPStatus(ctx, attack("block"), routeLiveTimeout, 403); err != nil {
		t.Fatalf("blocking route: %v", err)
	}
	if _, err := waitForHTTPStatus(ctx, attack("detect"), routeLiveTimeout, 200); err != nil {
		t.Fatalf("detecting route: %v", err)
	}
}

// checkSharedVM reports an error unless the policy's only Wasm entry shares
// its VM within the namespace.
func checkSharedVM(eep *unstructured.Unstructured) error {
	wasm, _, err := unstructured.NestedSlice(eep.Object, "spec", "wasm")
	if err != nil {
		return err
	}
	if len(wasm) != 1 {
		return fmt.Errorf("live EnvoyExtensionPolicy has %d wasm entries, want 1", len(wasm))
	}
	entry, ok := wasm[0].(map[string]any)
	if !ok || entry["vmSharingScope"] != models.WasmVMSharingNamespace {
		return fmt.Errorf("live EnvoyExtensionPolicy lacks vmSharingScope %s: %v", models.WasmVMSharingNamespace, wasm[0])
	}
	return nil
}
