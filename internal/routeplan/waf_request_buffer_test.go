package routeplan

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/fastgateway-dev/backend-v2/internal/kubernetes"
	"github.com/fastgateway-dev/backend-v2/internal/models"
)

func TestBuildRouteTrafficPolicyConfig(t *testing.T) {
	on, off, retries := true, false, int32(3)
	domain := &models.Domain{ID: uuid.New(), Namespace: "edge"}
	route := &models.Route{ID: uuid.New(), K8sRouteName: "shop", Protocol: models.RouteProtocolHTTP}
	grpc := &models.Route{ID: route.ID, K8sRouteName: "shop", Protocol: models.RouteProtocolGRPC}
	inspect := &models.WafPolicyConfig{Mode: "block", InspectRequestBody: &on}

	retry := models.BackendTrafficPolicyConfig{Retry: &models.RetryConfig{NumRetries: &retries}}
	buffer := models.BackendTrafficPolicyConfig{RequestBuffer: &models.RequestBufferConfig{Limit: "64Ki"}}
	policy := func(c models.BackendTrafficPolicyConfig) *models.BackendTrafficPolicy {
		return &models.BackendTrafficPolicy{RouteID: &route.ID, Config: c}
	}
	wafBuffer := &kubernetes.RequestBufferPolicyConfig{Limit: "1Mi", Mode: "LimitOnly"}

	t.Run("route has no policy: one that keeps the domain's settings", func(t *testing.T) {
		for name, tc := range map[string]struct {
			btp       *models.BackendTrafficPolicy
			domainBTP *models.BackendTrafficPolicyConfig
		}{
			"no domain policy": {nil, nil},
			"domain policy":    {nil, &retry},
			"empty policy row": {policy(models.BackendTrafficPolicyConfig{}), nil},
		} {
			t.Run(name, func(t *testing.T) {
				got := BuildRouteTrafficPolicyConfig(route, domain, tc.btp, inspect, tc.domainBTP)
				require.NotNil(t, got)
				assert.Equal(t, wafBuffer, got.RequestBuffer)
				assert.Equal(t, "StrategicMerge", got.MergeType)
				assert.Nil(t, got.Retry)

				// The same name and labels as any other policy of this route, so that
				// updates and deletes find it.
				same := BuildBackendTrafficPolicyConfig(route, domain, policy(buffer))
				same.RequestBuffer, same.MergeType = wafBuffer, "StrategicMerge"
				assert.Equal(t, same, got)
			})
		}
	})

	t.Run("domain sets a buffer: it applies to the route too", func(t *testing.T) {
		assert.Nil(t, BuildRouteTrafficPolicyConfig(route, domain, nil, inspect, &buffer))
	})

	t.Run("route policy without a buffer: added to it", func(t *testing.T) {
		for _, domainBTP := range []*models.BackendTrafficPolicyConfig{nil, &retry, &buffer} {
			want := BuildBackendTrafficPolicyConfig(route, domain, policy(retry))
			want.RequestBuffer = wafBuffer
			assert.Equal(t, want, BuildRouteTrafficPolicyConfig(route, domain, policy(retry), inspect, domainBTP))
		}
	})

	t.Run("route policy with its own buffer: kept", func(t *testing.T) {
		assert.Equal(t, BuildBackendTrafficPolicyConfig(route, domain, policy(buffer)),
			BuildRouteTrafficPolicyConfig(route, domain, policy(buffer), inspect, nil))
	})

	t.Run("no body checks: as before", func(t *testing.T) {
		for _, waf := range []*models.WafPolicyConfig{nil, {Mode: "block"}, {Mode: "block", InspectRequestBody: &off}} {
			assert.Nil(t, BuildRouteTrafficPolicyConfig(route, domain, nil, waf, nil))
			assert.Equal(t, BuildBackendTrafficPolicyConfig(route, domain, policy(retry)),
				BuildRouteTrafficPolicyConfig(route, domain, policy(retry), waf, nil))
		}
	})

	t.Run("gRPC: never", func(t *testing.T) {
		assert.Nil(t, BuildRouteTrafficPolicyConfig(grpc, domain, nil, inspect, nil))
		assert.Equal(t, BuildBackendTrafficPolicyConfig(grpc, domain, policy(retry)),
			BuildRouteTrafficPolicyConfig(grpc, domain, policy(retry), inspect, nil))
	})
}

func TestGenerateRouteTrafficPolicyYAML(t *testing.T) {
	on := true
	domain := &models.Domain{ID: uuid.New(), Namespace: "edge"}
	route := &models.Route{ID: uuid.New(), K8sRouteName: "shop", Protocol: models.RouteProtocolHTTP}

	got := GenerateRouteTrafficPolicyYAML(route, domain, nil, &models.WafPolicyConfig{Mode: "block", InspectRequestBody: &on}, nil)
	assert.Contains(t, got, "  mergeType: StrategicMerge\n")
	assert.Contains(t, got, "  requestBuffer:\n    limit: 1Mi\n    mode: LimitOnly\n")

	assert.Empty(t, GenerateRouteTrafficPolicyYAML(route, domain, nil, nil, nil))

	// A buffer that the user set renders as before: gateways older than 1.10
	// don't know the new fields.
	own := &models.BackendTrafficPolicy{Config: models.BackendTrafficPolicyConfig{RequestBuffer: &models.RequestBufferConfig{Limit: "64Ki"}}}
	got = GenerateRouteTrafficPolicyYAML(route, domain, own, nil, nil)
	assert.Equal(t, GenerateBackendTrafficPolicyYAMLFromDB(route, domain, own), got)
	assert.NotContains(t, got, "mode:")
	assert.NotContains(t, got, "mergeType:")
}
