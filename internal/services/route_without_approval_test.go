package services_test

import (
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/fastgateway-dev/backend-v2/internal/mocks"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/routeplan"
	"github.com/fastgateway-dev/backend-v2/internal/services"
)

// In a project without approvals a write must store exactly what an approved
// one stores. Deploy reads the action from the approval record, so there must
// be one.

type withoutApprovalEnv struct {
	svc       *services.RouteService
	route     *models.Route // as stored
	domainID  uuid.UUID
	projectID uuid.UUID
	k8s       *mocks.MockKubernetesService
	routeRepo *mocks.MockRouteRepository
	calls     []string // writes, in order
	failOn    string   // the write in calls that fails
}

var errWithoutApproval = errors.New("boom")

func newWithoutApprovalEnv(t *testing.T) *withoutApprovalEnv {
	t.Helper()
	e := &withoutApprovalEnv{domainID: uuid.New(), projectID: uuid.New(), k8s: new(mocks.MockKubernetesService)}
	svc, routeRepo, approvalRepo, _, domainRepo, teamRepo, secRepo, btpRepo, eepRepo, wafRepo, caRepo, _ := newTestRouteServiceFullWith(func(d *services.RouteServiceDeps) {
		d.ProjectRepo = newApprovalsDisabledProjectRepo()
		d.K8sRoutes, d.K8sPolicies, d.K8sBackends, d.K8sBackendReaper = e.k8s, e.k8s, e.k8s, e.k8s
		d.K8sSecrets, d.K8sAPIKeys, d.K8sRefGrants = e.k8s, e.k8s, e.k8s
	})
	e.svc, e.routeRepo = svc, routeRepo
	e.route = makeTestRoute(uuid.New(), e.domainID)
	e.route.Status = models.RouteStatusActive

	write := func(name string) error {
		e.calls = append(e.calls, name)
		if name == e.failOn {
			return errWithoutApproval
		}
		return nil
	}
	any1 := mock.Anything

	// Like the real repository, every read is a copy of what is stored.
	routeRepo.On("GetByID", any1).Return(func(uuid.UUID) *models.Route { r := *e.route; return &r }, nil)
	save := func(r *models.Route) error {
		stored := *r
		e.route = &stored
		return write("route " + string(r.Status))
	}
	routeRepo.On("Create", any1).Return(save)
	routeRepo.On("Update", any1).Return(save)
	routeRepo.On("ExistsByName", any1, any1).Return(false, nil)
	routeRepo.On("ListByDomainID", any1, any1, any1, any1, any1, any1, any1, any1).Return([]models.Route{}, int64(0), nil)
	domainRepo.On("GetByID", e.domainID).Return(makeTestDomain(e.domainID, e.projectID), nil)
	teamRepo.On("GetByID", any1).Return(&models.Team{}, nil)

	var approved *models.Approval
	approvalRepo.On("GetPendingByEntityID", any1, any1).Return(nil, gorm.ErrRecordNotFound)
	approvalRepo.On("Create", any1).Return(func(a *models.Approval) error {
		approved = a
		return write("approval " + string(a.Status) + " " + string(a.Action))
	})
	approvalRepo.On("GetLatestApprovedByEntityID", any1, any1).Return(
		func(models.ApprovalEntityType, uuid.UUID) *models.Approval { return approved },
		func(models.ApprovalEntityType, uuid.UUID) error {
			if approved == nil {
				return gorm.ErrRecordNotFound
			}
			return nil
		})
	approvalRepo.On("DeleteByEntityID", any1, any1).Return(nil)

	secRepo.On("GetByRouteID", any1).Return(nil, gorm.ErrRecordNotFound)
	secRepo.On("Create", any1).Return(func(*models.SecurityPolicy) error { return write("security") })
	secRepo.On("Upsert", any1).Return(func(*models.SecurityPolicy) error { return write("security") })
	secRepo.On("DeleteByRouteID", any1).Return(func(uuid.UUID) error { return write("remove security") })
	btpRepo.On("GetByRouteID", any1).Return(nil, gorm.ErrRecordNotFound)
	btpRepo.On("Create", any1).Return(func(*models.BackendTrafficPolicy) error { return write("traffic") })
	btpRepo.On("Upsert", any1).Return(func(*models.BackendTrafficPolicy) error { return write("traffic") })
	btpRepo.On("DeleteByRouteID", any1).Return(func(uuid.UUID) error { return write("remove traffic") })
	eepRepo.On("GetByRouteID", any1).Return(nil, gorm.ErrRecordNotFound)
	eepRepo.On("Create", any1).Return(func(*models.EnvoyExtensionPolicy) error { return write("extension") })
	eepRepo.On("Upsert", any1).Return(func(*models.EnvoyExtensionPolicy) error { return write("extension") })
	eepRepo.On("DeleteByRouteID", any1).Return(func(uuid.UUID) error { return write("remove extension") })
	wafRepo.On("GetByRouteID", any1).Return(nil, gorm.ErrRecordNotFound)
	wafRepo.On("Create", any1).Return(func(*models.WafPolicy) error { return write("waf") })
	wafRepo.On("Upsert", any1).Return(func(*models.WafPolicy) error { return write("waf") })
	wafRepo.On("DeleteByRouteID", any1).Return(func(uuid.UUID) error { return write("remove waf") })
	caRepo.On("ListActiveByRouteID", any1).Return([]models.ClientRouteAttachment{}, nil)
	caRepo.On("ListApprovedByRouteID", any1).Return([]models.ClientRouteAttachment{}, nil)
	caRepo.On("ListByRouteID", any1).Return([]models.ClientRouteAttachment{}, nil)
	return e
}

func allPolicies() (*routeplan.SecurityPolicyInput, *routeplan.BackendTrafficPolicyInput, *routeplan.EnvoyExtensionPolicyInput, *routeplan.WafPolicyInput) {
	retries := int32(2)
	return &routeplan.SecurityPolicyInput{CORS: &models.CORSConfig{AllowOrigins: []string{"https://example.com"}}},
		&routeplan.BackendTrafficPolicyInput{Retry: &models.RetryConfig{NumRetries: &retries}},
		&routeplan.EnvoyExtensionPolicyInput{Lua: &models.LuaExtensionConfig{Type: "Inline", Inline: "function envoy_on_response(h) end"}},
		&routeplan.WafPolicyInput{Mode: "block", Rulesets: []string{"owasp-crs"}}
}

func (e *withoutApprovalEnv) create() (*models.Route, error) {
	sec, btp, eep, waf := allPolicies()
	return e.svc.Create(e.domainID, &services.CreateRouteInput{
		Name: "user-api", TeamID: uuid.New(), Config: makeBasicHTTPRouteConfig(),
		SecurityPolicy: sec, BackendTrafficPolicy: btp, ExtensionPolicy: eep, WafPolicy: waf,
	}, uuid.New())
}

func TestRouteWithoutApproval_CreateStoresPolicies(t *testing.T) {
	e := newWithoutApprovalEnv(t)
	route, err := e.create()
	require.NoError(t, err)
	assert.Equal(t, models.RouteStatusApproved, route.Status)
	// The route becomes deployable last, when its authentication is stored.
	assert.Equal(t, []string{
		"route pending_create", "security", "traffic", "extension", "waf", "approval approved create", "route approved",
	}, e.calls)
}

func TestRouteWithoutApproval_UpdateStoresConfigAndPolicies(t *testing.T) {
	config := makeBasicHTTPRouteConfig()
	config.Matches[0].Path.Value = "/v2"
	sec, btp, eep, waf := allPolicies()
	for name, tc := range map[string]struct {
		input services.UpdateRouteInput
		want  []string
	}{
		"all policies": {
			services.UpdateRouteInput{Config: config, SecurityPolicy: sec, BackendTrafficPolicy: btp, ExtensionPolicy: eep, WafPolicy: waf},
			[]string{"route pending_update", "security", "traffic", "extension", "waf", "approval approved update", "route pending_deploy"},
		},
		"no policies": {
			services.UpdateRouteInput{Config: config},
			[]string{"route pending_update", "remove security", "remove traffic", "remove extension", "approval approved update", "remove waf", "route pending_deploy"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newWithoutApprovalEnv(t)
			route, err := e.svc.Update(e.route.ID, &tc.input, uuid.New())
			require.NoError(t, err)
			assert.Equal(t, models.RouteStatusPendingDeploy, route.Status)
			assert.Equal(t, "/v2", route.Config.Matches[0].Path.Value, "returned config")
			assert.Equal(t, "/v2", e.route.Config.Matches[0].Path.Value, "stored config")
			assert.Equal(t, tc.want, e.calls)
		})
	}
}

// A write that fails halfway must not leave a route that deploys without its
// policies, or an edit that deploys the old ones.
func TestRouteWithoutApproval_FailedSaveIsNotDeployable(t *testing.T) {
	for _, failOn := range []string{"security", "traffic", "extension", "waf", "approval approved create"} {
		t.Run("create "+failOn, func(t *testing.T) {
			e := newWithoutApprovalEnv(t)
			e.failOn = failOn
			_, err := e.create()
			require.ErrorIs(t, err, errWithoutApproval)
			assert.Equal(t, models.RouteStatusPendingCreate, e.route.Status)
		})
	}
	for _, failOn := range []string{"security", "traffic", "extension", "waf", "approval approved update"} {
		t.Run("update "+failOn, func(t *testing.T) {
			e := newWithoutApprovalEnv(t)
			e.failOn = failOn
			sec, btp, eep, waf := allPolicies()
			_, err := e.svc.Update(e.route.ID, &services.UpdateRouteInput{
				Config: makeBasicHTTPRouteConfig(), SecurityPolicy: sec, BackendTrafficPolicy: btp, ExtensionPolicy: eep, WafPolicy: waf,
			}, uuid.New())
			require.ErrorIs(t, err, errWithoutApproval)
			assert.Equal(t, models.RouteStatusPendingUpdate, e.route.Status)
		})
	}
}

// Deploy used to find no approval, take the route for an edited one, and put
// it back into the cluster.
func TestRouteWithoutApproval_DeleteThenDeployDeletes(t *testing.T) {
	e := newWithoutApprovalEnv(t)
	_, err := e.svc.Delete(e.route.ID, uuid.New())
	require.NoError(t, err)
	require.Equal(t, models.RouteStatusPendingDeploy, e.route.Status)

	for _, m := range []string{"DeleteHTTPRoute", "DeleteSecurityPolicy", "DeleteBackendTrafficPolicy", "DeleteEnvoyExtensionPolicy", "DeleteBackend", "DeleteBackendsByRoute"} {
		e.k8s.On(m, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(nil)
	}
	e.k8s.On("DeleteStaleAPIKeyResources", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(nil)
	e.routeRepo.On("Delete", e.route.ID).Return(nil)
	_, err = e.svc.Deploy(e.route.ID, uuid.New())
	require.NoError(t, err)
	e.k8s.AssertCalled(t, "DeleteHTTPRoute", mock.Anything, e.projectID, mock.Anything, e.route.K8sRouteName)
	e.routeRepo.AssertCalled(t, "Delete", e.route.ID)
}
