package services_test

import (
	"encoding/base64"
	"errors"
	"strings"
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

// A route serves traffic as soon as it exists, so its SecurityPolicy has to
// be in place first. Envoy Gateway attaches a policy once its target route
// appears, so applying the policy before the route never leaves a window
// where the route is reachable without its IP allowlist, JWT, API key or
// OIDC protection. Removing a policy is the opposite: the delete runs after
// the route is updated, so the stricter policy stays until the end.

type spOrderEnv struct {
	svc       *services.RouteService
	routeRepo *mocks.MockRouteRepository
	k8s       *mocks.MockKubernetesService
	route     *models.Route
	projectID uuid.UUID
	ns        string
	order     []string
}

func (e *spOrderEnv) record(name string) func(mock.Arguments) {
	return func(mock.Arguments) { e.order = append(e.order, name) }
}

// newSPOrderEnv wires an approved deploy of a general-mode route. withPolicy
// stores a CORS SecurityPolicy row; without it the route has none.
func newSPOrderEnv(t *testing.T, action models.ApprovalAction, protocol models.RouteProtocol, withPolicy bool) *spOrderEnv {
	t.Helper()
	svc, routeRepo, approvalRepo, _, domainRepo, _, secRepo, btpRepo, eepRepo, wafRepo, caRepo, _, k8sMock := newTestRouteServiceWithK8s()

	routeID := uuid.New()
	domainID := uuid.New()
	projectID := uuid.New()
	route := makeTestRoute(routeID, domainID)
	route.SecurityMode = models.SecurityModeGeneral
	if action == models.ApprovalActionUpdate {
		route.Status = models.RouteStatusApproved
	}
	if protocol == models.RouteProtocolGRPC {
		route.Protocol = models.RouteProtocolGRPC
		route.Config = models.RouteConfig{
			Matches:  []models.RouteMatch{{GRPCService: &models.GRPCMethodMatch{Type: "Exact", Value: "my.Service"}}},
			Backends: []models.RouteBackend{{Type: models.BackendTypeKubernetes, Service: "grpc-svc", Namespace: "default", Port: 50051}},
		}
	}
	domain := makeTestDomain(domainID, projectID)

	routeRepo.On("GetByID", routeID).Return(route, nil)
	approvalRepo.On("GetLatestApprovedByEntityID", models.ApprovalEntityRoute, routeID).
		Return(&models.Approval{Action: action}, nil)
	domainRepo.On("GetByID", domainID).Return(domain, nil)

	if withPolicy {
		sp := &models.SecurityPolicy{
			ID:      uuid.New(),
			RouteID: routeID,
			Config: models.SecurityPolicyConfig{
				CORS: &models.CORSConfig{AllowOrigins: []string{"https://example.com"}, AllowMethods: []string{"GET"}},
			},
		}
		secRepo.On("GetByRouteID", routeID).Return(sp, nil)
	} else {
		secRepo.On("GetByRouteID", routeID).Return(nil, gorm.ErrRecordNotFound)
	}
	btpRepo.On("GetByRouteID", routeID).Return(nil, gorm.ErrRecordNotFound)
	eepRepo.On("GetByRouteID", routeID).Return(nil, gorm.ErrRecordNotFound)
	wafRepo.On("GetByRouteID", routeID).Return(nil, gorm.ErrRecordNotFound)
	caRepo.On("ListActiveByRouteID", routeID).Return([]models.ClientRouteAttachment{}, nil)
	caRepo.On("ListApprovedByRouteID", routeID).Return([]models.ClientRouteAttachment{}, nil)
	caRepo.On("UpdateStatusByRouteID", routeID, mock.Anything, mock.Anything).Return(nil).Maybe()

	ns := domain.Namespace
	k8sMock.On("DeleteEnvoyExtensionPolicy", mock.Anything, projectID, ns, route.K8sRouteName+"-eep").Return(nil).Maybe()
	k8sMock.On("DeleteBackendTrafficPolicy", mock.Anything, projectID, ns, route.K8sRouteName+"-btp").Return(nil).Maybe()
	k8sMock.On("DeleteBackend", mock.Anything, projectID, ns, mock.Anything).Return(nil).Maybe()
	k8sMock.On("DeleteStaleBackendsByRoute", mock.Anything, projectID, ns, routeID.String(), mock.Anything).Return(nil).Maybe()
	routeRepo.On("Update", mock.Anything).Return(nil).Maybe()

	return &spOrderEnv{svc: svc, routeRepo: routeRepo, k8s: k8sMock, route: route, projectID: projectID, ns: ns}
}

func (e *spOrderEnv) expectPolicyApply(err error) {
	e.k8s.On("UpdateSecurityPolicy", mock.Anything, e.projectID, mock.AnythingOfType("*kubernetes.SecurityPolicyConfig")).
		Run(e.record("securitypolicy")).Return(err)
}

func (e *spOrderEnv) expectPolicyDelete() {
	e.k8s.On("DeleteSecurityPolicy", mock.Anything, e.projectID, e.ns, kubernetes.SecurityPolicyName(e.route.K8sRouteName)).
		Run(e.record("delete-securitypolicy")).Return(nil)
}

func TestDeploy_CreateHTTPRoute_SecurityPolicyBeforeRoute(t *testing.T) {
	e := newSPOrderEnv(t, models.ApprovalActionCreate, models.RouteProtocolHTTP, true)
	e.expectPolicyApply(nil)
	e.k8s.On("CreateHTTPRoute", mock.Anything, e.projectID, mock.AnythingOfType("*kubernetes.HTTPRouteConfig")).
		Run(e.record("route")).Return(nil)

	_, err := e.svc.Deploy(e.route.ID, uuid.New())

	require.NoError(t, err)
	assert.Equal(t, []string{"securitypolicy", "route"}, e.order)
}

func TestDeploy_CreateGRPCRoute_SecurityPolicyBeforeRoute(t *testing.T) {
	e := newSPOrderEnv(t, models.ApprovalActionCreate, models.RouteProtocolGRPC, true)
	e.expectPolicyApply(nil)
	e.k8s.On("CreateGRPCRoute", mock.Anything, e.projectID, mock.AnythingOfType("*kubernetes.GRPCRouteConfig")).
		Run(e.record("route")).Return(nil)

	_, err := e.svc.Deploy(e.route.ID, uuid.New())

	require.NoError(t, err)
	assert.Equal(t, []string{"securitypolicy", "route"}, e.order)
}

func TestDeploy_UpdateHTTPRoute_SecurityPolicyBeforeRoute(t *testing.T) {
	e := newSPOrderEnv(t, models.ApprovalActionUpdate, models.RouteProtocolHTTP, true)
	e.expectPolicyApply(nil)
	e.k8s.On("UpdateHTTPRoute", mock.Anything, e.projectID, mock.AnythingOfType("*kubernetes.HTTPRouteConfig")).
		Run(e.record("route")).Return(nil)

	_, err := e.svc.Deploy(e.route.ID, uuid.New())

	require.NoError(t, err)
	assert.Equal(t, []string{"securitypolicy", "route"}, e.order)
}

func TestDeploy_UpdateGRPCRoute_SecurityPolicyBeforeRoute(t *testing.T) {
	e := newSPOrderEnv(t, models.ApprovalActionUpdate, models.RouteProtocolGRPC, true)
	e.expectPolicyApply(nil)
	e.k8s.On("UpdateGRPCRoute", mock.Anything, e.projectID, mock.AnythingOfType("*kubernetes.GRPCRouteConfig")).
		Run(e.record("route")).Return(nil)

	_, err := e.svc.Deploy(e.route.ID, uuid.New())

	require.NoError(t, err)
	assert.Equal(t, []string{"securitypolicy", "route"}, e.order)
}

// TestDeploy_CreateHTTPRoute_PolicyFailureCreatesNoRoute: a route whose
// policy could not be applied must never go live.
func TestDeploy_CreateHTTPRoute_PolicyFailureCreatesNoRoute(t *testing.T) {
	e := newSPOrderEnv(t, models.ApprovalActionCreate, models.RouteProtocolHTTP, true)
	e.expectPolicyApply(errors.New("apiserver down"))
	e.k8s.On("CreateHTTPRoute", mock.Anything, mock.Anything, mock.Anything).Return(nil).Maybe()

	_, err := e.svc.Deploy(e.route.ID, uuid.New())

	require.Error(t, err)
	assert.Contains(t, err.Error(), "apiserver down")
	e.k8s.AssertNotCalled(t, "CreateHTTPRoute", mock.Anything, mock.Anything, mock.Anything)
}

// TestDeploy_UpdateHTTPRoute_PolicyFailureLeavesRouteUntouched: the live
// route keeps its old config, and with it the old policy it was paired with.
func TestDeploy_UpdateHTTPRoute_PolicyFailureLeavesRouteUntouched(t *testing.T) {
	e := newSPOrderEnv(t, models.ApprovalActionUpdate, models.RouteProtocolHTTP, true)
	e.expectPolicyApply(errors.New("apiserver down"))
	e.k8s.On("UpdateHTTPRoute", mock.Anything, mock.Anything, mock.Anything).Return(nil).Maybe()

	_, err := e.svc.Deploy(e.route.ID, uuid.New())

	require.Error(t, err)
	e.k8s.AssertNotCalled(t, "UpdateHTTPRoute", mock.Anything, mock.Anything, mock.Anything)
}

// TestDeploy_UpdateHTTPRoute_PolicyRemovedAfterRoute: dropping a policy
// deletes it only once the route no longer expects it.
func TestDeploy_UpdateHTTPRoute_PolicyRemovedAfterRoute(t *testing.T) {
	e := newSPOrderEnv(t, models.ApprovalActionUpdate, models.RouteProtocolHTTP, false)
	e.expectPolicyDelete()
	e.k8s.On("UpdateHTTPRoute", mock.Anything, e.projectID, mock.AnythingOfType("*kubernetes.HTTPRouteConfig")).
		Run(e.record("route")).Return(nil)

	_, err := e.svc.Deploy(e.route.ID, uuid.New())

	require.NoError(t, err)
	assert.Equal(t, []string{"route", "delete-securitypolicy"}, e.order)
}

// TestDeploy_UpdateHTTPRoute_RouteFailureKeepsOldPolicy: if the route update
// fails, the policy that is being removed stays, since the live route still
// carries the config it belongs to.
func TestDeploy_UpdateHTTPRoute_RouteFailureKeepsOldPolicy(t *testing.T) {
	e := newSPOrderEnv(t, models.ApprovalActionUpdate, models.RouteProtocolHTTP, false)
	e.k8s.On("UpdateHTTPRoute", mock.Anything, e.projectID, mock.AnythingOfType("*kubernetes.HTTPRouteConfig")).
		Return(errors.New("apiserver down"))
	e.k8s.On("DeleteSecurityPolicy", mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(nil).Maybe()

	_, err := e.svc.Deploy(e.route.ID, uuid.New())

	require.Error(t, err)
	e.k8s.AssertNotCalled(t, "DeleteSecurityPolicy", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
}

// Per-client routes (client mode, API key) carry the client's credential
// check in their own SecurityPolicy, so the same rule applies to them.

func newPerClientEnv(t *testing.T) (*spOrderEnv, uuid.UUID) {
	t.Helper()
	clientRepo := new(mocks.MockClientRepository)
	k8sMock := new(mocks.MockKubernetesService)
	svc, routeRepo, approvalRepo, _, domainRepo, _, secRepo, btpRepo, eepRepo, wafRepo, caRepo, _ := newTestRouteServiceFullWith(
		func(d *services.RouteServiceDeps) {
			d.K8sRoutes = k8sMock
			d.K8sPolicies = k8sMock
			d.K8sBackends = k8sMock
			d.K8sBackendReaper = k8sMock
			d.K8sSecrets = k8sMock
			d.K8sAPIKeys = k8sMock
			d.K8sRefGrants = k8sMock
			d.ClientRepo = clientRepo
		})

	routeID := uuid.New()
	domainID := uuid.New()
	projectID := uuid.New()
	clientID := uuid.New()
	route := makeTestRoute(routeID, domainID)
	route.SecurityMode = models.SecurityModeClient
	route.Config.DefaultTrafficPolicy = models.DefaultTrafficPolicyAllowAll
	domain := makeTestDomain(domainID, projectID)

	routeRepo.On("GetByID", routeID).Return(route, nil)
	approvalRepo.On("GetLatestApprovedByEntityID", models.ApprovalEntityRoute, routeID).
		Return(&models.Approval{Action: models.ApprovalActionCreate}, nil)
	domainRepo.On("GetByID", domainID).Return(domain, nil)

	secRepo.On("GetByRouteID", routeID).Return(nil, gorm.ErrRecordNotFound)
	btpRepo.On("GetByRouteID", routeID).Return(nil, gorm.ErrRecordNotFound)
	eepRepo.On("GetByRouteID", routeID).Return(nil, gorm.ErrRecordNotFound)
	wafRepo.On("GetByRouteID", routeID).Return(nil, gorm.ErrRecordNotFound)

	caRepo.On("ListActiveByRouteID", routeID).Return([]models.ClientRouteAttachment{{
		ID: uuid.New(), ClientID: clientID, RouteID: routeID, EnableAPIKey: true, Status: models.AttachmentStatusActive,
	}}, nil)
	caRepo.On("ListApprovedByRouteID", routeID).Return([]models.ClientRouteAttachment{}, nil)
	caRepo.On("UpdateStatusByRouteID", routeID, mock.Anything, mock.Anything).Return(nil).Maybe()
	clientRepo.On("GetByID", clientID).Return(&models.Client{
		ID: clientID, Name: "acme", APIKeyEnabled: true,
		APIKeyEncrypted: base64.StdEncoding.EncodeToString([]byte("secret-key")),
	}, nil)

	ns := domain.Namespace
	k8sMock.On("CreateAPIKeySecret", mock.Anything, projectID, clientID, "secret-key").Return(nil).Maybe()
	k8sMock.On("GetAPIKeySecretName", clientID).Return("fastgateway-apikey-" + clientID.String()[:8]).Maybe()
	k8sMock.On("DeleteEnvoyExtensionPolicy", mock.Anything, projectID, ns, mock.Anything).Return(nil).Maybe()
	k8sMock.On("DeleteBackendTrafficPolicy", mock.Anything, projectID, ns, mock.Anything).Return(nil).Maybe()
	k8sMock.On("DeleteBackend", mock.Anything, projectID, ns, mock.Anything).Return(nil).Maybe()
	k8sMock.On("DeleteStaleAPIKeyResources", mock.Anything, projectID, ns, routeID.String(), route.K8sRouteName, mock.Anything).Return(nil).Maybe()
	routeRepo.On("Update", mock.Anything).Return(nil).Maybe()

	return &spOrderEnv{svc: svc, routeRepo: routeRepo, k8s: k8sMock, route: route, projectID: projectID, ns: ns}, clientID
}

// isPerClient tells the per-client objects apart from the base route's: the
// per-client ones carry the client ID prefix in their name.
func isPerClient(clientID uuid.UUID) func(name string) bool {
	prefix := clientID.String()[:8]
	return func(name string) bool { return strings.Contains(name, prefix) }
}

func TestDeploy_PerClientRoute_SecurityPolicyBeforeRoute(t *testing.T) {
	e, clientID := newPerClientEnv(t)
	perClient := isPerClient(clientID)

	e.k8s.On("UpdateSecurityPolicy", mock.Anything, e.projectID, mock.AnythingOfType("*kubernetes.SecurityPolicyConfig")).
		Run(func(args mock.Arguments) {
			if perClient(args.Get(2).(*kubernetes.SecurityPolicyConfig).Name) {
				e.order = append(e.order, "client-securitypolicy")
			}
		}).Return(nil)
	e.k8s.On("CreateHTTPRoute", mock.Anything, e.projectID, mock.AnythingOfType("*kubernetes.HTTPRouteConfig")).
		Run(func(args mock.Arguments) {
			if perClient(args.Get(2).(*kubernetes.HTTPRouteConfig).Name) {
				e.order = append(e.order, "client-route")
			}
		}).Return(nil)

	_, err := e.svc.Deploy(e.route.ID, uuid.New())

	require.NoError(t, err)
	assert.Equal(t, []string{"client-securitypolicy", "client-route"}, e.order)
}

func TestDeploy_PerClientRoute_PolicyFailureCreatesNoClientRoute(t *testing.T) {
	e, clientID := newPerClientEnv(t)
	perClient := isPerClient(clientID)

	e.k8s.On("UpdateSecurityPolicy", mock.Anything, e.projectID, mock.MatchedBy(func(c *kubernetes.SecurityPolicyConfig) bool {
		return perClient(c.Name)
	})).Return(errors.New("apiserver down"))
	e.k8s.On("UpdateSecurityPolicy", mock.Anything, e.projectID, mock.AnythingOfType("*kubernetes.SecurityPolicyConfig")).Return(nil)
	e.k8s.On("CreateHTTPRoute", mock.Anything, e.projectID, mock.AnythingOfType("*kubernetes.HTTPRouteConfig")).
		Run(func(args mock.Arguments) {
			if perClient(args.Get(2).(*kubernetes.HTTPRouteConfig).Name) {
				e.order = append(e.order, "client-route")
			}
		}).Return(nil)

	_, err := e.svc.Deploy(e.route.ID, uuid.New())

	require.Error(t, err)
	assert.Empty(t, e.order, "the per-client route must not be created when its policy failed")
}
