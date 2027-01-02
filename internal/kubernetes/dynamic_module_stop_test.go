package kubernetes

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func livePolicy(stopped bool) *unstructured.Unstructured {
	config := `{"limit":9007199254740993,"names":["a"]}`
	return BuildEnvoyExtensionPolicy(&EnvoyExtensionPolicyK8sConfig{
		Name: "r-ext", Namespace: "apps", RouteID: "r", GatewayID: "d",
		TargetRef:     EnvoyExtensionPolicyTargetRef{Group: "gateway.networking.k8s.io", Kind: "HTTPRoute", Name: "r"},
		Lua:           []LuaExtensionPolicyConfig{{Type: "Inline", Inline: "-- live"}},
		DynamicModule: &DynamicModulePolicyConfig{Name: "fg-a", FilterName: "f", Config: &config, Stopped: stopped},
	})
}

// Stopping a live policy gives exactly what a deploy of a stopped module
// gives, and allowing it again gives the policy as it was, so the two ways can
// never disagree.
func TestSetDynamicModuleStopped_MatchesADeploy(t *testing.T) {
	policy := livePolicy(false)
	changed, err := SetDynamicModuleStopped(policy, "fg-a", true)
	require.NoError(t, err)
	assert.True(t, changed)
	assert.Equal(t, livePolicy(true).Object, policy.Object)

	changed, err = SetDynamicModuleStopped(policy, "fg-a", true)
	require.NoError(t, err)
	assert.False(t, changed, "already stopped")

	changed, err = SetDynamicModuleStopped(policy, "fg-a", false)
	require.NoError(t, err)
	assert.True(t, changed)
	assert.Equal(t, livePolicy(false).Object, policy.Object)

	changed, err = SetDynamicModuleStopped(policy, "fg-a", false)
	require.NoError(t, err)
	assert.False(t, changed, "already running")
}

func TestSetDynamicModuleStopped_LeavesOthersAlone(t *testing.T) {
	for _, stopped := range []bool{true, false} {
		policy := livePolicy(!stopped)
		changed, err := SetDynamicModuleStopped(policy, "fg-b", stopped)
		require.NoError(t, err)
		assert.False(t, changed)
		assert.Equal(t, livePolicy(!stopped).Object, policy.Object)
	}
	// An annotation someone else set stays.
	policy := livePolicy(true)
	policy.SetAnnotations(map[string]string{"example.com/owner": "me", StoppedDynamicModuleAnnotation: policy.GetAnnotations()[StoppedDynamicModuleAnnotation]})
	_, err := SetDynamicModuleStopped(policy, "fg-a", false)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"example.com/owner": "me"}, policy.GetAnnotations())
}

func TestSetDynamicModuleStopped_BrokenAnnotation(t *testing.T) {
	policy := livePolicy(true)
	policy.SetAnnotations(map[string]string{StoppedDynamicModuleAnnotation: "{"})
	_, err := SetDynamicModuleStopped(policy, "fg-a", false)
	assert.ErrorContains(t, err, StoppedDynamicModuleAnnotation)
}
