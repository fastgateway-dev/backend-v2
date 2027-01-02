//go:build e2e

package domain

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/fastgateway-dev/backend-v2/e2e/harness"
	"github.com/fastgateway-dev/backend-v2/internal/kubernetes"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/routeplan"
	"github.com/fastgateway-dev/backend-v2/internal/services"
)

// moduleRoute is a route on nginx, with the extensions in ext.
func moduleRoute(t *testing.T, ext *routeplan.EnvoyExtensionPolicyInput) (services.CreateRouteInput, string) {
	name, path := uniquePath(t)
	return services.CreateRouteInput{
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
		ExtensionPolicy: ext,
	}, path
}

// waitForModule waits until path answers 200 from the given version of the
// module, or from none when version is empty.
func waitForModule(t *testing.T, ctx context.Context, path, version string) {
	t.Helper()
	resp, err := harness.WaitForResponse(ctx, func(ctx context.Context) (*harness.Response, error) {
		return env.GW.HTTP(ctx, "GET", path)
	}, func(r *harness.Response) bool {
		return r.StatusCode == 200 && r.Header.Get(harness.DynamicModuleHeader) == version
	}, routeLiveTimeout)
	if err == nil {
		return
	}
	if resp != nil {
		t.Fatalf("%s: status %d, %s %q, want 200 and %q: %v", path, resp.StatusCode, harness.DynamicModuleHeader, resp.Header.Get(harness.DynamicModuleHeader), version, err)
	}
	t.Fatalf("%s: %v", path, err)
}

// gatewayPods returns the restart count of every Envoy container of the shared
// domain, by pod.
func gatewayPods(t *testing.T, ctx context.Context, domain harness.Domain) map[string]int32 {
	t.Helper()
	pods, err := env.Kube.Clientset.CoreV1().Pods(kubernetes.EnvoyGatewayNamespace).List(ctx, metav1.ListOptions{
		LabelSelector: fmt.Sprintf("gateway.envoyproxy.io/owning-gateway-name=%s,gateway.envoyproxy.io/owning-gateway-namespace=%s", domain.K8sGatewayName, domain.Namespace),
	})
	if err != nil || len(pods.Items) == 0 {
		t.Fatalf("list gateway pods: %d found, %v", len(pods.Items), err)
	}
	restarts := map[string]int32{}
	for _, p := range pods.Items {
		for _, c := range p.Status.ContainerStatuses {
			restarts[p.Name+"/"+c.Name] = c.RestartCount
		}
	}
	return restarts
}

// requireRegistered checks how many files the gateway template lists.
func requireRegistered(t *testing.T, ctx context.Context, template models.DomainTemplate, want int) {
	t.Helper()
	proxy, err := env.Kube.GetUnstructured(ctx, kubernetes.EnvoyProxyGVR, kubernetes.EnvoyGatewayNamespace, template.K8sEnvoyProxyName)
	if err != nil {
		t.Fatal(err)
	}
	modules, _, err := unstructured.NestedSlice(proxy.Object, "spec", "dynamicModules")
	if err != nil || len(modules) != want {
		t.Fatalf("EnvoyProxy %s lists %d dynamic modules, want %d (err: %v)", template.K8sEnvoyProxyName, len(modules), want, err)
	}
}

func sharedDomain(t *testing.T, ctx context.Context) (harness.Domain, models.DomainTemplate) {
	t.Helper()
	domain, err := env.Admin.GetDomainByName(ctx, env.ProjectID, env.Cfg.DomainName)
	if err != nil {
		t.Fatal(err)
	}
	if domain.DomainTemplateID == nil {
		t.Fatal("the shared domain has no gateway template")
	}
	var template models.DomainTemplate
	if _, err := env.Admin.Do(ctx, http.MethodGet, "/projects/"+env.ProjectID+"/domain-templates/"+domain.DomainTemplateID.String(), nil, &template); err != nil {
		t.Fatal(err)
	}
	return domain, template
}

// TestDynamicModuleOnRoute takes a module through its life on one route:
// deployed, replaced, stopped by an admin, allowed again and removed. None of
// it may restart the gateway.
//
// Not parallel, like the rest of this package: all routes of the gateway share
// the list of modules.
func TestDynamicModuleOnRoute(t *testing.T) {
	harness.SkipIfNoDynamicModules(t, env.Cfg.EnvoyGatewayVersion)
	ctx, cancel := context.WithTimeout(context.Background(), 6*routeLiveTimeout)
	defer cancel()
	domain, template := sharedDomain(t, ctx)
	before := gatewayPods(t, ctx, domain)

	with := func(version string) *routeplan.EnvoyExtensionPolicyInput {
		return &routeplan.EnvoyExtensionPolicyInput{DynamicModule: harness.DynamicModule(t, version)}
	}
	cfg, path := moduleRoute(t, with("v1"))
	route := harness.NewFixture(t, env).Route(cfg)
	waitForModule(t, ctx, path, "v1")
	requireRegistered(t, ctx, template, 1)

	update := func(ext *routeplan.EnvoyExtensionPolicyInput) {
		t.Helper()
		id := route.ID.String()
		if _, err := env.Editor.UpdateRoute(ctx, env.ProjectID, env.DomainID, id, services.UpdateRouteInput{Config: cfg.Config, ExtensionPolicy: ext, ChangeDescription: "e2e: dynamic module"}); err != nil {
			t.Fatalf("update route: %v", err)
		}
		if err := env.Approver.ApproveAllStages(ctx, env.ProjectID, id); err != nil {
			t.Fatalf("approve route: %v", err)
		}
		if err := env.Editor.DeployRoute(ctx, env.ProjectID, env.DomainID, id); err != nil {
			t.Fatalf("deploy route: %v", err)
		}
	}
	update(with("v2"))
	waitForModule(t, ctx, path, "v2")
	requireRegistered(t, ctx, template, 1)

	modulePath := "/projects/" + env.ProjectID + "/domain-templates/" + template.ID.String() + "/dynamic-modules/" + harness.DynamicModule(t, "v2").SHA256
	if _, err := env.Admin.Do(ctx, http.MethodPost, modulePath+"/stop", nil, nil); err != nil {
		t.Fatalf("stop: %v", err)
	}
	waitForModule(t, ctx, path, "")
	requireRegistered(t, ctx, template, 0)
	if _, err := env.Admin.Do(ctx, http.MethodPost, modulePath+"/allow", nil, nil); err != nil {
		t.Fatalf("allow: %v", err)
	}
	waitForModule(t, ctx, path, "v2")

	update(&routeplan.EnvoyExtensionPolicyInput{})
	waitForModule(t, ctx, path, "")
	requireRegistered(t, ctx, template, 0)

	if after := gatewayPods(t, ctx, domain); !maps.Equal(before, after) {
		t.Fatalf("the gateway was restarted: %v before, %v after", before, after)
	}
}

// TestDynamicModuleOnDomain checks that a domain's module runs on its routes,
// except on those with an extension of their own.
func TestDynamicModuleOnDomain(t *testing.T) {
	harness.SkipIfNoDynamicModules(t, env.Cfg.EnvoyGatewayVersion)
	ctx, cancel := context.WithTimeout(context.Background(), 4*routeLiveTimeout)
	defer cancel()
	_, template := sharedDomain(t, ctx)

	cleanupDomainSettings(t, false)
	t.Cleanup(func() { cleanupDomainSettings(t, true) })
	if _, err := updateDomainSettings(ctx, env.ProjectID, env.DomainID, services.UpdateDomainSettingsInput{
		ExtensionPolicy: &models.EnvoyExtensionPolicyConfig{DynamicModule: harness.DynamicModule(t, "v1")},
	}); err != nil {
		t.Fatalf("update domain settings: %v", err)
	}
	requireRegistered(t, ctx, template, 1)

	fixture := harness.NewFixture(t, env)
	plainCfg, plain := moduleRoute(t, nil)
	fixture.Route(plainCfg)
	waitForModule(t, ctx, plain, "v1")

	luaCfg, lua := moduleRoute(t, &routeplan.EnvoyExtensionPolicyInput{Lua: &models.LuaExtensionConfig{
		Type: "Inline", Inline: `function envoy_on_response(h) h:headers():add("x-own-lua", "yes") end`,
	}})
	ownRoute := fixture.Route(luaCfg)
	resp, err := harness.WaitForResponse(ctx, func(ctx context.Context) (*harness.Response, error) {
		return env.GW.HTTP(ctx, "GET", lua)
	}, func(r *harness.Response) bool { return r.StatusCode == 200 && r.Header.Get("x-own-lua") == "yes" }, routeLiveTimeout)
	if err != nil {
		t.Fatalf("route with its own script: %v", err)
	}
	if got := resp.Header.Get(harness.DynamicModuleHeader); got != "" {
		t.Fatalf("the domain's module ran on a route with its own script: %s %q", harness.DynamicModuleHeader, got)
	}

	// The settings page names that route.
	var settings struct {
		Skipping []models.RouteRef `json:"routesSkippingDynamicModule"`
	}
	if _, err := env.Admin.Do(ctx, http.MethodGet, "/projects/"+env.ProjectID+"/domains/"+env.DomainID+"/settings", nil, &settings); err != nil {
		t.Fatal(err)
	}
	listed := false
	for _, r := range settings.Skipping {
		listed = listed || r.ID == ownRoute.ID
	}
	if !listed {
		t.Fatalf("routesSkippingDynamicModule = %v, want it to include %s", settings.Skipping, ownRoute.ID)
	}

	if _, err := updateDomainSettings(ctx, env.ProjectID, env.DomainID, services.UpdateDomainSettingsInput{}); err != nil {
		t.Fatalf("remove the domain's settings: %v", err)
	}
	waitForModule(t, ctx, plain, "")
	requireRegistered(t, ctx, template, 0)
}
