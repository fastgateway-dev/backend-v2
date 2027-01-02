package kubernetes_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/fastgateway-dev/backend-v2/internal/kubernetes"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func modulePolicy(stopped bool) *kubernetes.EnvoyExtensionPolicyK8sConfig {
	cfg := `{"limit":9007199254740993,"mode":"on"}`
	return &kubernetes.EnvoyExtensionPolicyK8sConfig{
		Name: "eep", Namespace: "ns", GatewayID: "gw", RouteID: "route",
		TargetRef:     kubernetes.EnvoyExtensionPolicyTargetRef{Group: "gateway.networking.k8s.io", Kind: "HTTPRoute", Name: "rt"},
		DynamicModule: &kubernetes.DynamicModulePolicyConfig{Name: "fg-1", FilterName: "auth", Config: &cfg, Stopped: stopped},
	}
}

func TestBuildEnvoyExtensionPolicy_DynamicModule(t *testing.T) {
	eep := kubernetes.BuildEnvoyExtensionPolicy(modulePolicy(false)).DeepCopy()
	items, found, err := unstructured.NestedSlice(eep.Object, "spec", "dynamicModule")
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, []any{map[string]any{
		"name": "fg-1", "filterName": "auth",
		"config": map[string]any{"limit": int64(9007199254740993), "mode": "on"},
	}}, items, "large numbers keep every digit")
	assert.Empty(t, eep.GetAnnotations())
}

// A stopped module's policy stays, so the domain's extensions don't start to
// apply to the route.
func TestBuildEnvoyExtensionPolicy_StoppedDynamicModule(t *testing.T) {
	eep := kubernetes.BuildEnvoyExtensionPolicy(modulePolicy(true)).DeepCopy()
	require.NotNil(t, eep)
	spec := eep.Object["spec"].(map[string]any)
	assert.NotContains(t, spec, "dynamicModule")
	assert.Len(t, spec["targetRefs"], 1)

	running := kubernetes.BuildEnvoyExtensionPolicy(modulePolicy(false)).Object["spec"].(map[string]any)["dynamicModule"].([]any)
	want, err := json.Marshal(running[0])
	require.NoError(t, err)
	assert.Equal(t, string(want), eep.GetAnnotations()[kubernetes.StoppedDynamicModuleAnnotation])
}

func TestBuildEnvoyExtensionPolicy_DynamicModuleWithoutOptions(t *testing.T) {
	for _, config := range []*string{nil, ptr("null")} {
		eep := kubernetes.BuildEnvoyExtensionPolicy(&kubernetes.EnvoyExtensionPolicyK8sConfig{
			Name: "eep", DynamicModule: &kubernetes.DynamicModulePolicyConfig{Name: "fg-1", Config: config},
		})
		assert.Equal(t, []any{map[string]any{"name": "fg-1"}}, eep.Object["spec"].(map[string]any)["dynamicModule"])
	}
}

func ptr(s string) *string { return &s }

func TestBuildEnvoyProxyObject_DynamicModules(t *testing.T) {
	sha := strings.Repeat("a", 64)
	obj := kubernetes.BuildEnvoyProxyObject(&kubernetes.EnvoyProxyConfig{
		Name: "p", ServiceType: "ClusterIP",
		DynamicModules: []models.RegisteredModule{
			{Name: "fg-2", URL: "https://example.com/2.so", SHA256: sha},
			{Name: "fg-1", URL: "https://example.com/1.so", SHA256: sha},
		},
	}).DeepCopy()
	entry := func(name, url string) any {
		return map[string]any{
			"name": name, "doNotClose": true,
			"source": map[string]any{"type": "Remote", "remote": map[string]any{"url": url, "sha256": sha}},
		}
	}
	got, _, err := unstructured.NestedSlice(obj.Object, "spec", "dynamicModules")
	require.NoError(t, err)
	assert.Equal(t, []any{entry("fg-1", "https://example.com/1.so"), entry("fg-2", "https://example.com/2.so")}, got)

	without := kubernetes.BuildEnvoyProxyObject(&kubernetes.EnvoyProxyConfig{Name: "p", ServiceType: "ClusterIP"})
	assert.NotContains(t, without.Object["spec"], "dynamicModules")
}
