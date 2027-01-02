package cluster

import (
	"context"
	"errors"
	"testing"

	"github.com/fastgateway-dev/backend-v2/internal/kubernetes"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"
)

func modulePolicy(namespace, name, gateway, module string) *unstructured.Unstructured {
	return kubernetes.BuildEnvoyExtensionPolicy(&kubernetes.EnvoyExtensionPolicyK8sConfig{
		Name: name, Namespace: namespace, GatewayID: gateway, RouteID: name,
		TargetRef:     kubernetes.EnvoyExtensionPolicyTargetRef{Group: "gateway.networking.k8s.io", Kind: "HTTPRoute", Name: name},
		Lua:           []kubernetes.LuaExtensionPolicyConfig{{Type: "Inline", Inline: "-- live"}},
		DynamicModule: &kubernetes.DynamicModulePolicyConfig{Name: module},
	})
}

type policiesFixture struct {
	*Client
	dyn *dynamicfake.FakeDynamicClient
}

func newPoliciesFixture(policies ...runtime.Object) *policiesFixture {
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{getEnvoyExtensionPolicyGVR(): "EnvoyExtensionPolicyList"}, policies...)
	return &policiesFixture{Client: &Client{testClient: dyn}, dyn: dyn}
}

// runs reports which policies have a module in their spec.
func (f *policiesFixture) runs(t *testing.T) map[string]bool {
	t.Helper()
	list, err := f.dyn.Resource(getEnvoyExtensionPolicyGVR()).List(context.Background(), metav1.ListOptions{})
	require.NoError(t, err)
	out := map[string]bool{}
	for _, p := range list.Items {
		_, out[p.GetNamespace()+"/"+p.GetName()], _ = unstructured.NestedSlice(p.Object, "spec", "dynamicModule")
		_, lua, _ := unstructured.NestedSlice(p.Object, "spec", "lua")
		assert.True(t, lua, "%s lost its other extension", p.GetName())
	}
	return out
}

func (f *policiesFixture) writes() (n int) {
	for _, a := range f.dyn.Actions() {
		if a.GetVerb() != "list" && a.GetVerb() != "get" {
			n++
		}
	}
	return n
}

func TestSetDynamicModuleStopped_OnlyTheGatewaysPolicies(t *testing.T) {
	f := newPoliciesFixture(
		modulePolicy("apps", "one", "gw", "fg-a"), modulePolicy("apps", "two", "gw", "fg-a"),
		modulePolicy("apps", "other-file", "gw", "fg-b"),
		modulePolicy("apps", "other-gateway", "gw2", "fg-a"), modulePolicy("else", "other-namespace", "gw", "fg-a"),
	)
	set := func(stopped bool) {
		failed, err := f.SetDynamicModuleStopped(context.Background(), uuid.New(), "apps", "gw", "fg-a", stopped)
		require.NoError(t, err)
		assert.Empty(t, failed)
	}
	set(true)
	assert.Equal(t, map[string]bool{"apps/one": false, "apps/two": false, "apps/other-file": true, "apps/other-gateway": true, "else/other-namespace": true}, f.runs(t))
	set(true)
	assert.Equal(t, 2, f.writes(), "repeating it changes nothing")
	set(false)
	assert.Equal(t, map[string]bool{"apps/one": true, "apps/two": true, "apps/other-file": true, "apps/other-gateway": true, "else/other-namespace": true}, f.runs(t))
}

func TestSetDynamicModuleStopped_Failures(t *testing.T) {
	refused := errors.New("refused")
	t.Run("conflict is retried", func(t *testing.T) {
		f := newPoliciesFixture(modulePolicy("apps", "one", "gw", "fg-a"))
		n := 0
		f.dyn.PrependReactor("update", "*", func(k8stesting.Action) (bool, runtime.Object, error) {
			n++
			return n == 1, nil, k8serrors.NewConflict(schema.GroupResource{}, "one", nil)
		})
		failed, err := f.SetDynamicModuleStopped(context.Background(), uuid.New(), "apps", "gw", "fg-a", true)
		require.NoError(t, err)
		assert.Empty(t, failed)
		assert.Equal(t, map[string]bool{"apps/one": false}, f.runs(t))
	})
	t.Run("one policy fails, the others are still done", func(t *testing.T) {
		f := newPoliciesFixture(modulePolicy("apps", "one", "gw", "fg-a"), modulePolicy("apps", "two", "gw", "fg-a"))
		f.dyn.PrependReactor("update", "*", func(a k8stesting.Action) (bool, runtime.Object, error) {
			obj := a.(k8stesting.UpdateAction).GetObject().(*unstructured.Unstructured)
			return obj.GetName() == "one", nil, refused
		})
		failed, err := f.SetDynamicModuleStopped(context.Background(), uuid.New(), "apps", "gw", "fg-a", true)
		require.ErrorIs(t, err, refused)
		assert.Equal(t, []string{"apps/one"}, failed)
		assert.Equal(t, map[string]bool{"apps/one": true, "apps/two": false}, f.runs(t))
	})
	t.Run("deleted meanwhile", func(t *testing.T) {
		f := newPoliciesFixture(modulePolicy("apps", "one", "gw", "fg-a"))
		f.dyn.PrependReactor("get", "*", func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, k8serrors.NewNotFound(schema.GroupResource{}, "one")
		})
		_, err := f.SetDynamicModuleStopped(context.Background(), uuid.New(), "apps", "gw", "fg-a", true)
		require.NoError(t, err)
	})
	t.Run("can't list", func(t *testing.T) {
		f := newPoliciesFixture()
		f.dyn.PrependReactor("list", "*", func(k8stesting.Action) (bool, runtime.Object, error) { return true, nil, refused })
		_, err := f.SetDynamicModuleStopped(context.Background(), uuid.New(), "apps", "gw", "fg-a", true)
		require.ErrorIs(t, err, refused)
	})
}
