package services_test

import (
	"errors"
	"testing"

	"github.com/fastgateway-dev/backend-v2/internal/kubernetes"
	"github.com/fastgateway-dev/backend-v2/internal/mocks"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/services"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// The approved-delete path of Deploy. Deleting the route row is what forgets
// the route's cluster objects, so it may only happen once they are all gone;
// until then the route stays approved and Deploy retries the delete.

type routeDeleteEnv struct {
	svc          *services.RouteService
	routeRepo    *mocks.MockRouteRepository
	approvalRepo *mocks.MockUnifiedApprovalRepository
	secRepo      *mocks.MockSecurityPolicyRepository
	caRepo       *mocks.MockClientAttachmentRepository
	k8s          *mocks.MockKubernetesService
	route        *models.Route
	projectID    uuid.UUID
	ns           string
}

// newRouteDeleteEnv wires an approved delete of an HTTP route with a
// SecurityPolicy row and no attachments, BTP, EEP or WAF. Other cluster calls
// are left to each test.
func newRouteDeleteEnv(t *testing.T) *routeDeleteEnv {
	t.Helper()
	svc, routeRepo, approvalRepo, _, domainRepo, _, secRepo, btpRepo, eepRepo, wafRepo, caRepo, _, k8sMock := newTestRouteServiceWithK8s()

	routeID := uuid.New()
	domainID := uuid.New()
	projectID := uuid.New()
	route := makeTestRoute(routeID, domainID)
	route.Status = models.RouteStatusApproved
	domain := makeTestDomain(domainID, projectID)

	routeRepo.On("GetByID", routeID).Return(route, nil)
	approvalRepo.On("GetLatestApprovedByEntityID", models.ApprovalEntityRoute, routeID).
		Return(&models.Approval{Action: models.ApprovalActionDelete}, nil)
	domainRepo.On("GetByID", domainID).Return(domain, nil)

	sp := &models.SecurityPolicy{ID: uuid.New(), RouteID: routeID}
	secRepo.On("GetByRouteID", routeID).Return(sp, nil).Maybe()
	secRepo.On("Delete", sp.ID).Return(nil).Maybe()
	btpRepo.On("GetByRouteID", routeID).Return(nil, gorm.ErrRecordNotFound).Maybe()
	eepRepo.On("GetByRouteID", routeID).Return(nil, gorm.ErrRecordNotFound).Maybe()
	wafRepo.On("GetByRouteID", routeID).Return(nil, gorm.ErrRecordNotFound).Maybe()
	caRepo.On("ListByRouteID", routeID).Return([]models.ClientRouteAttachment{}, nil).Maybe()

	// Always deleted: a policy that only holds the WAF's request buffer has no row.
	k8sMock.On("DeleteBackendTrafficPolicy", mock.Anything, projectID, domain.Namespace, kubernetes.BackendTrafficPolicyName(route.K8sRouteName)).Return(nil).Maybe()
	// Always deleted too: a WAF whose removal was not deployed has no row.
	k8sMock.On("DeleteBackend", mock.Anything, projectID, domain.Namespace, kubernetes.GenerateExtProcBackendName(routeID.String())).Return(nil).Maybe()
	k8sMock.On("DeleteEnvoyExtensionPolicy", mock.Anything, projectID, domain.Namespace, kubernetes.EnvoyExtensionPolicyName(route.K8sRouteName)).Return(nil).Maybe()

	return &routeDeleteEnv{
		svc: svc, routeRepo: routeRepo, approvalRepo: approvalRepo, secRepo: secRepo,
		caRepo: caRepo, k8s: k8sMock, route: route, projectID: projectID, ns: domain.Namespace,
	}
}

func (e *routeDeleteEnv) noAttachments() {
	e.caRepo.On("ListActiveByRouteID", e.route.ID).Return([]models.ClientRouteAttachment{}, nil)
	e.caRepo.On("ListApprovedByRouteID", e.route.ID).Return([]models.ClientRouteAttachment{}, nil)
}

func (e *routeDeleteEnv) expectRowDeleted() {
	e.approvalRepo.On("DeleteByEntityID", models.ApprovalEntityRoute, e.route.ID).Return(nil)
	e.routeRepo.On("Delete", e.route.ID).Return(nil)
}

func (e *routeDeleteEnv) assertRowKept(t *testing.T) {
	t.Helper()
	e.routeRepo.AssertNotCalled(t, "Delete", e.route.ID)
	e.approvalRepo.AssertNotCalled(t, "DeleteByEntityID", models.ApprovalEntityRoute, e.route.ID)
	assert.Equal(t, models.RouteStatusApproved, e.route.Status, "route must stay approved so Deploy can retry")
}

// TestRouteDelete_RouteGoesBeforeItsPolicies: while the HTTPRoute exists it
// serves traffic, so its SecurityPolicy must outlive it.
func TestRouteDelete_RouteGoesBeforeItsPolicies(t *testing.T) {
	e := newRouteDeleteEnv(t)
	e.noAttachments()
	e.expectRowDeleted()
	var order []string
	e.k8s.On("DeleteHTTPRoute", mock.Anything, e.projectID, e.ns, e.route.K8sRouteName).
		Run(func(mock.Arguments) { order = append(order, "httproute") }).Return(nil)
	e.k8s.On("DeleteStaleAPIKeyResources", mock.Anything, e.projectID, e.ns, e.route.ID.String(), e.route.K8sRouteName, mock.Anything).Return(nil)
	e.k8s.On("DeleteSecurityPolicy", mock.Anything, e.projectID, e.ns, kubernetes.SecurityPolicyName(e.route.K8sRouteName)).
		Run(func(mock.Arguments) { order = append(order, "securitypolicy") }).Return(nil)
	e.k8s.On("DeleteBackendsByRoute", mock.Anything, e.projectID, e.ns, e.route.ID.String()).Return(nil)

	_, err := e.svc.Deploy(e.route.ID, uuid.New())

	require.NoError(t, err)
	assert.Equal(t, []string{"httproute", "securitypolicy"}, order)
	e.routeRepo.AssertCalled(t, "Delete", e.route.ID)
}

// TestRouteDelete_RouteFailureTouchesNothingElse: a failed HTTPRoute delete
// stops before any policy, so the still-live route keeps its protection.
func TestRouteDelete_RouteFailureTouchesNothingElse(t *testing.T) {
	e := newRouteDeleteEnv(t)
	e.k8s.On("DeleteHTTPRoute", mock.Anything, e.projectID, e.ns, e.route.K8sRouteName).Return(errors.New("apiserver down"))

	_, err := e.svc.Deploy(e.route.ID, uuid.New())

	require.ErrorIs(t, err, services.ErrClusterCleanup)
	e.k8s.AssertNotCalled(t, "DeleteSecurityPolicy", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
	e.k8s.AssertNotCalled(t, "DeleteStaleAPIKeyResources", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything)
	e.k8s.AssertNotCalled(t, "DeleteBackendsByRoute", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
	e.assertRowKept(t)
}

// TestRouteDelete_PolicyFailureKeepsRow: this used to be logged while the row
// was deleted, leaving the SecurityPolicy in the cluster with nothing that
// knew about it. Now every other step still runs and the row is kept.
func TestRouteDelete_PolicyFailureKeepsRow(t *testing.T) {
	e := newRouteDeleteEnv(t)
	e.noAttachments()
	e.k8s.On("DeleteHTTPRoute", mock.Anything, e.projectID, e.ns, e.route.K8sRouteName).Return(nil)
	e.k8s.On("DeleteStaleAPIKeyResources", mock.Anything, e.projectID, e.ns, e.route.ID.String(), e.route.K8sRouteName, mock.Anything).Return(nil)
	e.k8s.On("DeleteSecurityPolicy", mock.Anything, e.projectID, e.ns, kubernetes.SecurityPolicyName(e.route.K8sRouteName)).Return(errors.New("sp boom"))
	e.k8s.On("DeleteBackendsByRoute", mock.Anything, e.projectID, e.ns, e.route.ID.String()).Return(nil)

	_, err := e.svc.Deploy(e.route.ID, uuid.New())

	require.ErrorIs(t, err, services.ErrClusterCleanup)
	assert.Contains(t, err.Error(), "sp boom")
	e.k8s.AssertCalled(t, "DeleteBackendsByRoute", mock.Anything, e.projectID, e.ns, e.route.ID.String())
	// The SecurityPolicy row stays too: its K8s object is still there.
	e.secRepo.AssertNotCalled(t, "Delete", mock.Anything)
	e.assertRowKept(t)
}

// TestRouteDelete_BackendFailureKeepsRow covers a step that used to be
// swallowed at the very end of the delete.
func TestRouteDelete_BackendFailureKeepsRow(t *testing.T) {
	e := newRouteDeleteEnv(t)
	e.noAttachments()
	e.k8s.On("DeleteHTTPRoute", mock.Anything, e.projectID, e.ns, e.route.K8sRouteName).Return(nil)
	e.k8s.On("DeleteStaleAPIKeyResources", mock.Anything, e.projectID, e.ns, e.route.ID.String(), e.route.K8sRouteName, mock.Anything).Return(nil)
	e.k8s.On("DeleteSecurityPolicy", mock.Anything, e.projectID, e.ns, mock.Anything).Return(nil)
	e.k8s.On("DeleteBackendsByRoute", mock.Anything, e.projectID, e.ns, e.route.ID.String()).Return(errors.New("backend boom"))

	_, err := e.svc.Deploy(e.route.ID, uuid.New())

	require.ErrorIs(t, err, services.ErrClusterCleanup)
	e.assertRowKept(t)
}

// TestRouteDelete_RetryAfterFailureCompletes: every step treats NotFound as
// done, so the retry of a half-finished delete runs the same calls and,
// with the cluster answering, finishes.
func TestRouteDelete_RetryAfterFailureCompletes(t *testing.T) {
	e := newRouteDeleteEnv(t)
	e.noAttachments()
	e.k8s.On("DeleteHTTPRoute", mock.Anything, e.projectID, e.ns, e.route.K8sRouteName).Return(nil)
	e.k8s.On("DeleteStaleAPIKeyResources", mock.Anything, e.projectID, e.ns, e.route.ID.String(), e.route.K8sRouteName, mock.Anything).Return(nil)
	e.k8s.On("DeleteSecurityPolicy", mock.Anything, e.projectID, e.ns, mock.Anything).Return(errors.New("timeout")).Once()
	e.k8s.On("DeleteSecurityPolicy", mock.Anything, e.projectID, e.ns, mock.Anything).Return(nil)
	e.k8s.On("DeleteBackendsByRoute", mock.Anything, e.projectID, e.ns, e.route.ID.String()).Return(nil)

	_, err := e.svc.Deploy(e.route.ID, uuid.New())
	require.ErrorIs(t, err, services.ErrClusterCleanup)
	e.assertRowKept(t)

	e.expectRowDeleted()
	_, err = e.svc.Deploy(e.route.ID, uuid.New())
	require.NoError(t, err)
	e.routeRepo.AssertCalled(t, "Delete", e.route.ID)
}

// TestRouteDelete_PerClientRouteFailureKeepsItsPolicy: a per-client route
// that could not be deleted keeps its SecurityPolicy (it is still live), the
// other client's resources still go, and the row is kept.
func TestRouteDelete_PerClientRouteFailureKeepsItsPolicy(t *testing.T) {
	e := newRouteDeleteEnv(t)
	failing := uuid.New()
	ok := uuid.New()
	e.caRepo.On("ListActiveByRouteID", e.route.ID).Return([]models.ClientRouteAttachment{
		{ID: uuid.New(), RouteID: e.route.ID, ClientID: failing, EnableAPIKey: true},
		{ID: uuid.New(), RouteID: e.route.ID, ClientID: ok, EnableAPIKey: true},
	}, nil)
	e.caRepo.On("ListApprovedByRouteID", e.route.ID).Return([]models.ClientRouteAttachment{}, nil)

	failingRoute := e.route.K8sRouteName + "-ak-" + failing.String()[:8]
	okRoute := e.route.K8sRouteName + "-ak-" + ok.String()[:8]

	e.k8s.On("DeleteHTTPRoute", mock.Anything, e.projectID, e.ns, e.route.K8sRouteName).Return(nil)
	e.k8s.On("DeleteHTTPRoute", mock.Anything, e.projectID, e.ns, failingRoute).Return(errors.New("client route boom"))
	e.k8s.On("DeleteHTTPRoute", mock.Anything, e.projectID, e.ns, okRoute).Return(nil)
	e.k8s.On("DeleteBackendTrafficPolicy", mock.Anything, e.projectID, e.ns, kubernetes.BackendTrafficPolicyName(okRoute)).Return(nil)
	e.k8s.On("DeleteEnvoyExtensionPolicy", mock.Anything, e.projectID, e.ns, kubernetes.EnvoyExtensionPolicyName(okRoute)).Return(nil)
	e.k8s.On("DeleteSecurityPolicy", mock.Anything, e.projectID, e.ns, kubernetes.SecurityPolicyName(okRoute)).Return(nil)
	e.k8s.On("DeleteSecurityPolicy", mock.Anything, e.projectID, e.ns, kubernetes.SecurityPolicyName(e.route.K8sRouteName)).Return(nil)
	e.k8s.On("DeleteBackendsByRoute", mock.Anything, e.projectID, e.ns, e.route.ID.String()).Return(nil)

	_, err := e.svc.Deploy(e.route.ID, uuid.New())

	require.ErrorIs(t, err, services.ErrClusterCleanup)
	assert.Contains(t, err.Error(), "client route boom")
	e.k8s.AssertNotCalled(t, "DeleteSecurityPolicy", mock.Anything, e.projectID, e.ns, kubernetes.SecurityPolicyName(failingRoute))
	e.k8s.AssertCalled(t, "DeleteSecurityPolicy", mock.Anything, e.projectID, e.ns, kubernetes.SecurityPolicyName(okRoute))
	e.assertRowKept(t)
}

// TestRouteDelete_AttachmentListErrorKeepsRow: an attachment list that could
// not be read is not "no attachments"; guessing would skip per-client routes.
func TestRouteDelete_AttachmentListErrorKeepsRow(t *testing.T) {
	e := newRouteDeleteEnv(t)
	e.caRepo.On("ListActiveByRouteID", e.route.ID).Return(nil, errors.New("db down"))
	e.k8s.On("DeleteHTTPRoute", mock.Anything, e.projectID, e.ns, e.route.K8sRouteName).Return(nil)
	e.k8s.On("DeleteSecurityPolicy", mock.Anything, e.projectID, e.ns, mock.Anything).Return(nil)
	e.k8s.On("DeleteBackendsByRoute", mock.Anything, e.projectID, e.ns, e.route.ID.String()).Return(nil)

	_, err := e.svc.Deploy(e.route.ID, uuid.New())

	require.ErrorIs(t, err, services.ErrClusterCleanup)
	e.k8s.AssertNotCalled(t, "DeleteStaleAPIKeyResources", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything)
	e.assertRowKept(t)
}
