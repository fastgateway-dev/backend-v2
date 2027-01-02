//go:build e2e

package security

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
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
	if _, err := waitForHTTPStatus(ctx, post(sqlInjection, "x"), routeLiveTimeout, 403); err != nil {
		t.Fatalf("SQL injection in a form: %v", err)
	}

	// The WAF is live now, so it holds the start of every body. Repeated,
	// because a limit that is too small only fails for some of the uploads: it
	// depends on how the body arrives.
	upload := post("hello", strings.Repeat("hello world ", 8500))
	var failed []string
	for i := range 30 {
		resp, err := upload(ctx)
		if err != nil {
			t.Fatalf("100 KB upload %d: %v", i, err)
		}
		if resp.StatusCode != 200 {
			failed = append(failed, fmt.Sprintf("%d: status %d %s", i, resp.StatusCode, truncate(resp.Body, 100)))
		}
	}
	if len(failed) > 0 {
		t.Fatalf("%d of 30 uploads of 100 KB failed: %v\nEnvoy log for this route:\n%s", len(failed), failed, envoyLog(ctx, name))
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
	// First, so that the 200 below is not just a WAF that is still loading.
	if _, err := waitForHTTPStatus(ctx, get("<script>alert(1)</script>"), routeLiveTimeout, 403); err != nil {
		t.Fatalf("XSS: %v", err)
	}
	resp, err := get(sqlInjection)(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 {
		t.Fatalf("SQL injection with its protection off: status %d, want 200", resp.StatusCode)
	}
}

// envoyLog returns the lines of Envoy's log that name the route: its access log,
// and the WAF rules that matched.
func envoyLog(ctx context.Context, route string) string {
	pods := env.Kube.Clientset.CoreV1().Pods("envoy-gateway-system")
	list, err := pods.List(ctx, metav1.ListOptions{LabelSelector: "gateway.envoyproxy.io/owning-gateway-namespace=" + env.Cfg.Namespace})
	if err != nil {
		return err.Error()
	}
	var lines []string
	for _, pod := range list.Items {
		logs, err := pods.GetLogs(pod.Name, &corev1.PodLogOptions{Container: "envoy", TailLines: new(int64(2000))}).DoRaw(ctx)
		if err != nil {
			return err.Error()
		}
		for line := range strings.Lines(string(logs)) {
			if strings.Contains(line, route) {
				lines = append(lines, truncate([]byte(line), 700))
			}
		}
	}
	return strings.Join(lines[max(0, len(lines)-40):], "\n")
}
