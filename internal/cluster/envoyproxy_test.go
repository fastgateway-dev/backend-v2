package cluster

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/scheme"
	k8stesting "k8s.io/client-go/testing"

	"github.com/fastgateway-dev/backend-v2/internal/kubernetes"
)

var envoyProxiesGVR = schema.GroupVersionResource{
	Group:    "gateway.envoyproxy.io",
	Version:  "v1alpha1",
	Resource: "envoyproxies",
}

func envoyProxyConfig(serviceType string) *kubernetes.EnvoyProxyConfig {
	return &kubernetes.EnvoyProxyConfig{Name: "tmpl-config", Namespace: "envoy-gateway-system", ServiceType: serviceType}
}

func envoyProxyServiceType(t *testing.T, dyn *dynamicfake.FakeDynamicClient) string {
	t.Helper()
	got, err := dyn.Resource(envoyProxiesGVR).Namespace("envoy-gateway-system").Get(context.Background(), "tmpl-config", metav1.GetOptions{})
	require.NoError(t, err, "the EnvoyProxy must still be in the cluster")
	st, _, err := unstructured.NestedString(got.Object, "spec", "provider", "kubernetes", "envoyService", "type")
	require.NoError(t, err)
	return st
}

func TestUpdateEnvoyProxy_CreatesWhenMissing(t *testing.T) {
	dyn := dynamicfake.NewSimpleDynamicClient(scheme.Scheme)
	c := &Client{testClient: dyn}

	require.NoError(t, c.UpdateEnvoyProxy(context.Background(), uuid.New(), envoyProxyConfig("ClusterIP")))
	assert.Equal(t, "ClusterIP", envoyProxyServiceType(t, dyn))
}

func TestUpdateEnvoyProxy_UpdatesInPlace(t *testing.T) {
	dyn := dynamicfake.NewSimpleDynamicClient(scheme.Scheme)
	c := &Client{testClient: dyn}
	require.NoError(t, c.CreateEnvoyProxy(context.Background(), uuid.New(), envoyProxyConfig("ClusterIP")))

	require.NoError(t, c.UpdateEnvoyProxy(context.Background(), uuid.New(), envoyProxyConfig("LoadBalancer")))

	assert.Equal(t, "LoadBalancer", envoyProxyServiceType(t, dyn))
	for _, a := range dyn.Actions() {
		assert.NotEqual(t, "delete", a.GetVerb(), "an update must never delete the EnvoyProxy")
	}
}

// A config the API server rejects must leave the running one alone.
func TestUpdateEnvoyProxy_RejectedConfigKeepsTheOldOne(t *testing.T) {
	dyn := dynamicfake.NewSimpleDynamicClient(scheme.Scheme)
	c := &Client{testClient: dyn}
	require.NoError(t, c.CreateEnvoyProxy(context.Background(), uuid.New(), envoyProxyConfig("ClusterIP")))

	reject := func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, k8serrors.NewInvalid(schema.GroupKind{Group: "gateway.envoyproxy.io", Kind: "EnvoyProxy"}, "tmpl-config", nil)
	}
	dyn.PrependReactor("create", "envoyproxies", reject)
	dyn.PrependReactor("update", "envoyproxies", reject)

	err := c.UpdateEnvoyProxy(context.Background(), uuid.New(), envoyProxyConfig("LoadBalancer"))

	require.Error(t, err)
	assert.True(t, k8serrors.IsInvalid(err), "the API server's reason must stay readable: %v", err)
	assert.Equal(t, "ClusterIP", envoyProxyServiceType(t, dyn))
}

func TestUpdateEnvoyProxy_RetriesOnConflict(t *testing.T) {
	dyn := dynamicfake.NewSimpleDynamicClient(scheme.Scheme)
	c := &Client{testClient: dyn}
	require.NoError(t, c.CreateEnvoyProxy(context.Background(), uuid.New(), envoyProxyConfig("ClusterIP")))

	conflicts := 0
	dyn.PrependReactor("update", "envoyproxies", func(k8stesting.Action) (bool, runtime.Object, error) {
		if conflicts == 0 {
			conflicts++
			return true, nil, k8serrors.NewConflict(envoyProxiesGVR.GroupResource(), "tmpl-config", nil)
		}
		return false, nil, nil
	})

	require.NoError(t, c.UpdateEnvoyProxy(context.Background(), uuid.New(), envoyProxyConfig("LoadBalancer")))
	assert.Equal(t, 1, conflicts)
	assert.Equal(t, "LoadBalancer", envoyProxyServiceType(t, dyn))
}
