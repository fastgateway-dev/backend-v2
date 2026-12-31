package services_test

import (
	"testing"

	"github.com/fastgateway-dev/backend-v2/internal/mocks"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/services"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func TestL4RouteYAML_IncludesSecurityPolicy(t *testing.T) {
	setup := func(t *testing.T) (*l4YAMLFixture, *models.Route) {
		btpRepo := new(mocks.MockBackendTrafficPolicyRepository)
		f := newL4YAMLFixtureWithBTP(t, btpRepo)
		route := f.route(models.RouteProtocolTCP, 5432)
		route.Config.ClientIPRules = allowRules()
		btpRepo.On("GetByRouteID", route.ID).Return(nil, nil)
		return f, route
	}
	assertPolicy := func(t *testing.T, got string) {
		t.Helper()
		assert.Contains(t, got, "kind: SecurityPolicy")
		assert.Contains(t, got, "clientCIDRs")
		assert.Contains(t, got, "kind: TCPRoute")
		assert.Contains(t, got, "namespace: fastgateway-system")
	}

	t.Run("yamls", func(t *testing.T) {
		f, route := setup(t)
		yamls, err := f.svc.GenerateYAMLs(route.ID)
		require.NoError(t, err)
		assertPolicy(t, yamls.SecurityPolicyYAML)
	})

	t.Run("delete preview", func(t *testing.T) {
		f, route := setup(t)
		res, err := f.svc.PreviewDelete(route.ID)
		require.NoError(t, err)
		assertPolicy(t, res.CurrentSecurityPolicyYAML)
	})

	t.Run("update preview removing the rules", func(t *testing.T) {
		f, route := setup(t)
		proposed := route.Config
		proposed.ClientIPRules = nil
		res, err := f.svc.PreviewUpdate(route.ID, &services.UpdateRouteInput{Config: proposed})
		require.NoError(t, err)
		assertPolicy(t, res.CurrentSecurityPolicyYAML)
		assert.Empty(t, res.ProposedSecurityPolicyYAML)
	})

	t.Run("update preview adding the rules", func(t *testing.T) {
		f, route := setup(t)
		proposed := route.Config
		route.Config.ClientIPRules = nil
		res, err := f.svc.PreviewUpdate(route.ID, &services.UpdateRouteInput{Config: proposed})
		require.NoError(t, err)
		assert.Empty(t, res.CurrentSecurityPolicyYAML)
		assertPolicy(t, res.ProposedSecurityPolicyYAML)
	})

	t.Run("create preview", func(t *testing.T) {
		f := newL4WriteFixture(t, true)
		f.routeRepo.On("ExistsByStreamAndName", f.stream.ID, "pg").Return(false, nil)
		f.ports.On("CheckRoutePort", f.stream.ID, "TCP", 9050, (*uuid.UUID)(nil)).Return(nil)
		in := f.input("pg", models.RouteProtocolTCP, 9050)
		in.Config.ClientIPRules = allowRules()

		res, err := f.svc.PreviewCreateForStream(f.stream.ProjectID, f.stream.ID, in)
		require.NoError(t, err)
		assertPolicy(t, res.ProposedSecurityPolicyYAML)
		f.routeRepo.AssertNotCalled(t, "Create", mock.Anything)
	})
}
