package services_test

import (
	"errors"
	"testing"

	"github.com/fastgateway-dev/backend-v2/internal/kubernetes"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/services"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func allowRules() *models.L4ClientIPRules {
	return &models.L4ClientIPRules{Allow: []string{"10.0.0.0/8"}}
}

func TestDeployL4_AppliesSecurityPolicyWhenRulesSet(t *testing.T) {
	f := newL4Fixture(t)
	route := f.route("pg", models.RouteProtocolTCP, 5432, models.RouteStatusApproved)
	route.Config.ClientIPRules = allowRules()
	f.expectDeploy(route, models.ApprovalActionCreate)
	f.routeRepo.On("Update", mock.Anything).Return(nil)
	var order []string
	f.k8s.On("CreateTCPRoute", mock.Anything, mock.Anything, mock.Anything, mock.Anything).
		Run(func(mock.Arguments) { order = append(order, "route") }).Return(nil)
	var sp *kubernetes.SecurityPolicyConfig
	f.k8s.On("UpdateSecurityPolicy", mock.Anything, f.stream.ProjectID, mock.AnythingOfType("*kubernetes.SecurityPolicyConfig")).
		Run(func(args mock.Arguments) {
			order = append(order, "securitypolicy")
			sp = args.Get(2).(*kubernetes.SecurityPolicyConfig)
		}).Return(nil)

	_, err := f.svc.Deploy(route.ID, uuid.New())
	require.NoError(t, err)

	f.k8s.AssertNumberOfCalls(t, "UpdateSecurityPolicy", 1)
	require.NotNil(t, sp)
	assert.Equal(t, "TCPRoute", sp.TargetRef.Kind)
	assert.Equal(t, route.K8sRouteName, sp.TargetRef.Name)
	assert.Equal(t, f.stream.Namespace, sp.Namespace)
	assert.Equal(t, []string{"securitypolicy", "route"}, order, "the route is never live without its rules")
	f.k8s.AssertNotCalled(t, "DeleteSecurityPolicy", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
}

func TestDeployL4_DeletesSecurityPolicyWhenRulesRemoved(t *testing.T) {
	f := newL4Fixture(t)
	route := f.route("pg", models.RouteProtocolTCP, 5432, models.RouteStatusPendingDeploy)
	f.expectDeploy(route, models.ApprovalActionUpdate)
	f.routeRepo.On("Update", mock.Anything).Return(nil)
	f.k8s.On("UpdateTCPRoute", mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(nil)

	_, err := f.svc.Deploy(route.ID, uuid.New())
	require.NoError(t, err)

	f.k8s.AssertCalled(t, "DeleteSecurityPolicy", mock.Anything, f.stream.ProjectID, f.stream.Namespace, kubernetes.SecurityPolicyName(route.K8sRouteName))
	f.k8s.AssertNotCalled(t, "UpdateSecurityPolicy", mock.Anything, mock.Anything, mock.Anything)
}

// The stale policy of a route whose rules were removed still restricts
// clients, so failing to delete it fails the deploy.
func TestDeployL4_SecurityPolicyRemovalFailureOnUpdateReturnsError(t *testing.T) {
	f := newL4Fixture(t)
	route := f.route("pg", models.RouteProtocolTCP, 5432, models.RouteStatusPendingDeploy)
	f.k8s.On("DeleteSecurityPolicy", mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(errors.New("sp boom"))
	f.expectDeploy(route, models.ApprovalActionUpdate)
	f.k8s.On("UpdateTCPRoute", mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(nil)

	_, err := f.svc.Deploy(route.ID, uuid.New())

	require.ErrorContains(t, err, "sp boom")
	f.routeRepo.AssertNotCalled(t, "Update", mock.Anything)
}

func TestDeployL4_DeleteRemovesSecurityPolicy(t *testing.T) {
	setup := func(t *testing.T, spErr error) (*l4Fixture, *models.Route) {
		f := newL4Fixture(t)
		removing := f.route("pg", models.RouteProtocolTCP, 5432, models.RouteStatusPendingDeploy)
		f.k8s.On("DeleteSecurityPolicy", mock.Anything, f.stream.ProjectID, f.stream.Namespace, kubernetes.SecurityPolicyName(removing.K8sRouteName)).Return(spErr)
		f.expectDeploy(removing, models.ApprovalActionDelete)
		f.k8s.On("DeleteTCPRoute", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(nil)
		return f, removing
	}

	t.Run("failure keeps the row", func(t *testing.T) {
		f, removing := setup(t, errors.New("sp boom"))

		_, err := f.svc.Deploy(removing.ID, uuid.New())

		require.ErrorIs(t, err, services.ErrClusterCleanup)
		assert.ErrorContains(t, err, "sp boom")
		f.routeRepo.AssertNotCalled(t, "Delete", removing.ID)
		f.approvalRepo.AssertNotCalled(t, "DeleteByEntityID", models.ApprovalEntityRoute, removing.ID)
	})

	// The applier returns nil for NotFound.
	t.Run("success deletes the row", func(t *testing.T) {
		f, removing := setup(t, nil)
		f.approvalRepo.On("DeleteByEntityID", models.ApprovalEntityRoute, removing.ID).Return(nil)
		f.routeRepo.On("Delete", removing.ID).Return(nil)

		_, err := f.svc.Deploy(removing.ID, uuid.New())

		require.NoError(t, err)
		f.k8s.AssertNumberOfCalls(t, "DeleteSecurityPolicy", 1)
		f.routeRepo.AssertCalled(t, "Delete", removing.ID)
	})
}

func TestDeployL4_SecurityPolicyApplyFailureReturnsError(t *testing.T) {
	f := newL4Fixture(t)
	route := f.route("dns", models.RouteProtocolUDP, 53, models.RouteStatusApproved)
	route.Config.ClientIPRules = allowRules()
	f.expectDeploy(route, models.ApprovalActionCreate)
	f.k8s.On("UpdateSecurityPolicy", mock.Anything, mock.Anything, mock.Anything).Return(errors.New("sp boom"))

	_, err := f.svc.Deploy(route.ID, uuid.New())

	require.ErrorContains(t, err, "sp boom")
	f.routeRepo.AssertNotCalled(t, "Update", mock.Anything)
	assert.Equal(t, models.RouteStatusApproved, route.Status)
}

// The SecurityPolicy goes first: if it cannot be applied, a new route must not
// go live without its rules.
func TestDeployL4_SecurityPolicyApplyFailureOnCreateLeavesNoRoute(t *testing.T) {
	for _, tc := range []struct {
		proto  models.RouteProtocol
		port   int
		create string
	}{
		{models.RouteProtocolTCP, 5432, "CreateTCPRoute"},
		{models.RouteProtocolUDP, 53, "CreateUDPRoute"},
	} {
		t.Run(string(tc.proto), func(t *testing.T) {
			f := newL4Fixture(t)
			route := f.route("pg", tc.proto, tc.port, models.RouteStatusApproved)
			route.Config.ClientIPRules = allowRules()
			f.expectDeploy(route, models.ApprovalActionCreate)
			f.k8s.On("UpdateSecurityPolicy", mock.Anything, mock.Anything, mock.Anything).Return(errors.New("sp boom"))

			_, err := f.svc.Deploy(route.ID, uuid.New())

			require.ErrorContains(t, err, "sp boom")
			f.k8s.AssertNotCalled(t, tc.create, mock.Anything, mock.Anything, mock.Anything, mock.Anything)
			f.routeRepo.AssertNotCalled(t, "Update", mock.Anything)
		})
	}
}

// Removed rules are dropped only after the route update succeeds.
func TestDeployL4_RouteUpdateFailureKeepsOldSecurityPolicy(t *testing.T) {
	f := newL4Fixture(t)
	route := f.route("pg", models.RouteProtocolTCP, 5432, models.RouteStatusPendingDeploy)
	f.expectDeploy(route, models.ApprovalActionUpdate)
	f.k8s.On("UpdateTCPRoute", mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(errors.New("route boom"))

	_, err := f.svc.Deploy(route.ID, uuid.New())

	require.ErrorContains(t, err, "route boom")
	f.k8s.AssertNotCalled(t, "DeleteSecurityPolicy", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
}
