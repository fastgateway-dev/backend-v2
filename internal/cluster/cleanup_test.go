package cluster

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"github.com/fastgateway-dev/backend-v2/internal/kubernetes"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// A policy that outlives its client's route would name a dynamic module the
// gateway may no longer list, and break the route when the client comes back.
func TestDeleteStaleAPIKeyResources_ExtensionPolicies(t *testing.T) {
	policy := func(name string) *unstructured.Unstructured {
		return kubernetes.BuildEnvoyExtensionPolicy(&kubernetes.EnvoyExtensionPolicyK8sConfig{
			Name: name, Namespace: "ns", RouteID: "route-1",
			TargetRef:     kubernetes.EnvoyExtensionPolicyTargetRef{Group: "gateway.networking.k8s.io", Kind: "HTTPRoute", Name: name},
			DynamicModule: &kubernetes.DynamicModulePolicyConfig{Name: "fg-a"},
		})
	}
	kinds := map[schema.GroupVersionResource]string{getEnvoyExtensionPolicyGVR(): "EnvoyExtensionPolicyList", getGRPCRouteGVR(): "GRPCRouteList"}
	for r, k := range map[string]string{"securitypolicies": "SecurityPolicyList", "backendtrafficpolicies": "BackendTrafficPolicyList"} {
		kinds[schema.GroupVersionResource{Group: "gateway.envoyproxy.io", Version: "v1alpha1", Resource: r}] = k
	}
	kinds[schema.GroupVersionResource{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "httproutes"}] = "HTTPRouteList"
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), kinds,
		policy("web-eep"), policy("web-ak-11111111-eep"), policy("web-ak-22222222-eep"))

	err := (&Client{testClient: dyn}).DeleteStaleAPIKeyResources(context.Background(), uuid.New(), "ns", "route-1", "web", map[string]bool{"11111111": true})
	require.NoError(t, err)
	list, err := dyn.Resource(getEnvoyExtensionPolicyGVR()).Namespace("ns").List(context.Background(), metav1.ListOptions{})
	require.NoError(t, err)
	var left []string
	for _, p := range list.Items {
		left = append(left, p.GetName())
	}
	require.ElementsMatch(t, []string{"web-eep", "web-ak-11111111-eep"}, left)
}
