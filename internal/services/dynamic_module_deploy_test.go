package services_test

import (
	"context"
	"encoding/base64"
	"errors"
	"testing"

	"github.com/fastgateway-dev/backend-v2/internal/kubernetes"
	"github.com/fastgateway-dev/backend-v2/internal/mocks"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/routeplan"
	"github.com/fastgateway-dev/backend-v2/internal/services"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// moduleDeployEnv is a route with two API key clients on a gateway template
// that can load dynamic modules. Writes to extension policies land in the
// modules log, next to the EnvoyProxy writes.
type moduleDeployEnv struct {
	*modulesFixture
	svc      *services.RouteService
	k8s      *mocks.MockKubernetesService
	route    *models.Route
	domain   *models.Domain
	approval *models.Approval
	policy   *models.EnvoyExtensionPolicy
	lookup   error
	clients  []uuid.UUID

	deleteErr, staleErr error
	live                map[string]*unstructured.Unstructured
}

func newModuleDeployEnv(t *testing.T, clientCount int) *moduleDeployEnv {
	t.Helper()
	e := &moduleDeployEnv{
		modulesFixture: newModulesFixture(t),
		k8s:            new(mocks.MockKubernetesService),
		approval:       &models.Approval{Action: models.ApprovalActionUpdate},
		live:           map[string]*unstructured.Unstructured{},
	}
	eepRepo := new(mocks.MockEnvoyExtensionPolicyRepository)
	clientRepo := new(mocks.MockClientRepository)
	attachments := new(mocks.MockClientAttachmentRepository)
	securityRepo := new(mocks.MockSecurityPolicyRepository)
	securityRepo.On("GetByRouteID", mock.Anything).Return(nil, gorm.ErrRecordNotFound)
	svc, routeRepo, approvalRepo, _, domainRepo, _ := newTestRouteServiceWith(func(d *services.RouteServiceDeps) {
		d.Modules = e.DynamicModules
		d.EnvoyExtensionPolicyRepo, d.SecurityPolicyRepo = eepRepo, securityRepo
		d.ClientRepo, d.ClientAttachmentRepo = clientRepo, attachments
		d.K8sRoutes, d.K8sPolicies, d.K8sBackends, d.K8sBackendReaper = e.k8s, e.k8s, e.k8s, e.k8s
		d.K8sSecrets, d.K8sAPIKeys, d.K8sRefGrants = e.k8s, e.k8s, e.k8s
	})
	e.svc = svc

	domainID := uuid.New()
	e.route = makeTestRoute(uuid.New(), domainID)
	e.route.Status = models.RouteStatusApproved
	e.route.SecurityMode = models.SecurityModeClient
	e.route.Config.DefaultTrafficPolicy = models.DefaultTrafficPolicyAllowAll
	e.domain = makeTestDomain(domainID, e.template.ProjectID)
	e.domain.DomainTemplateID = &e.template.ID

	routeRepo.On("GetByID", e.route.ID).Return(e.route, nil)
	routeRepo.On("Update", mock.Anything).Return(nil).Maybe()
	routeRepo.On("Delete", e.route.ID).Return(nil).Maybe()
	domainRepo.On("GetByID", domainID).Return(e.domain, nil)
	approvalRepo.On("GetLatestApprovedByEntityID", models.ApprovalEntityRoute, e.route.ID).Return(e.approval, nil)
	approvalRepo.On("DeleteByEntityID", mock.Anything, mock.Anything).Return(nil).Maybe()
	eepRepo.On("GetByRouteID", e.route.ID).Return(
		func(uuid.UUID) *models.EnvoyExtensionPolicy { return e.policy },
		func(uuid.UUID) error {
			if e.lookup == nil && e.policy == nil {
				return gorm.ErrRecordNotFound
			}
			return e.lookup
		})
	eepRepo.On("DeleteByRouteID", mock.Anything).Return(nil).Maybe()
	eepRepo.On("Delete", mock.Anything).Return(nil).Maybe()

	var active []models.ClientRouteAttachment
	for i := range clientCount {
		id := uuid.New()
		e.clients = append(e.clients, id)
		active = append(active, models.ClientRouteAttachment{ID: uuid.New(), ClientID: id, RouteID: e.route.ID, EnableAPIKey: true, Status: models.AttachmentStatusActive})
		clientRepo.On("GetByID", id).Return(&models.Client{ID: id, Name: string(rune('a' + i)), APIKeyEnabled: true,
			APIKeyEncrypted: base64.StdEncoding.EncodeToString([]byte("test"))}, nil)
	}
	attachments.On("ListActiveByRouteID", e.route.ID).Return(active, nil)
	attachments.On("ListApprovedByRouteID", e.route.ID).Return([]models.ClientRouteAttachment{}, nil)
	attachments.On("ListByRouteID", e.route.ID).Return(active, nil).Maybe()
	attachments.On("UpdateStatusByRouteID", e.route.ID, mock.Anything, mock.Anything).Return(nil).Maybe()

	e.k8s.On("UpdateEnvoyExtensionPolicy", mock.Anything, mock.Anything, mock.Anything).Return(nil).Run(func(a mock.Arguments) {
		p := a.Get(2).(*unstructured.Unstructured)
		e.live[p.GetName()] = p
		e.log = append(e.log, "policy")
	}).Maybe()
	e.k8s.On("DeleteEnvoyExtensionPolicy", mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(
		func(_ context.Context, _ uuid.UUID, _, name string) error { return e.deletePolicy(name) }).Maybe()
	e.k8s.On("DeleteStaleAPIKeyResources", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).
		Return(func(context.Context, uuid.UUID, string, string, string, map[string]bool) error { return e.staleErr }).Maybe()
	e.k8s.On("GetAPIKeySecretName", mock.Anything).Return("apikey").Maybe()
	for name, args := range map[string]int{
		"CreateAPIKeySecret": 4, "UpdateHTTPRoute": 3, "CreateHTTPRoute": 3, "DeleteHTTPRoute": 4, "UpdateSecurityPolicy": 3, "DeleteSecurityPolicy": 4,
		"DeleteBackendTrafficPolicy": 4, "DeleteBackend": 4, "DeleteBackendsByRoute": 4, "DeleteStaleBackendsByRoute": 5,
	} {
		any := make([]any, args)
		for i := range any {
			any[i] = mock.Anything
		}
		e.k8s.On(name, any...).Return(nil).Maybe()
	}
	return e
}

func (e *moduleDeployEnv) deletePolicy(name string) error {
	if e.deleteErr != nil {
		return e.deleteErr
	}
	if _, ok := e.live[name]; ok {
		e.log = append(e.log, "delete policy")
		delete(e.live, name)
	}
	return nil
}

func (e *moduleDeployEnv) deployWith(cfg models.EnvoyExtensionPolicyConfig) error {
	e.policy = &models.EnvoyExtensionPolicy{ID: uuid.New(), RouteID: &e.route.ID, Config: cfg}
	return e.redeploy()
}

// redeploy deploys the route as a newly approved change.
func (e *moduleDeployEnv) redeploy() error {
	e.route.Status = models.RouteStatusApproved
	_, err := e.svc.Deploy(e.route.ID, uuid.New())
	return err
}

func withModuleFile(c string) models.EnvoyExtensionPolicyConfig {
	return models.EnvoyExtensionPolicyConfig{DynamicModule: file(c)}
}

// liveModules returns the module name each live policy uses, "" for none.
func (e *moduleDeployEnv) liveModules() []string {
	var out []string
	for _, p := range e.live {
		name := ""
		if list, _, _ := unstructured.NestedSlice(p.Object, "spec", "dynamicModule"); len(list) > 0 {
			name = list[0].(map[string]any)["name"].(string)
		}
		out = append(out, name)
	}
	return out
}

func TestRouteDeploy_DynamicModuleOrder(t *testing.T) {
	e := newModuleDeployEnv(t, 2)
	a, b := file("a").RegisteredName(), file("b").RegisteredName()

	require.NoError(t, e.deployWith(withModuleFile("a")))
	assert.Equal(t, []string{"lock", "envoyproxy [a]", "add a", "policy", "policy", "policy", "unlock"}, e.take(), "the file is listed before any of the three policies names it")
	assert.Equal(t, []string{a, a, a}, e.liveModules())

	require.NoError(t, e.deployWith(withModuleFile("b")))
	assert.Equal(t, []string{"lock", "envoyproxy [a b]", "add b", "policy", "policy", "policy", "release", "envoyproxy [b]", "unlock"}, e.take())
	assert.Equal(t, []string{b, b, b}, e.liveModules())

	// Removing it: every policy goes first, the clients' too.
	e.policy = nil
	err := e.redeploy()
	require.NoError(t, err)
	assert.Equal(t, []string{"lock", "delete policy", "delete policy", "delete policy", "release", "envoyproxy []", "unlock"}, e.take())
	assert.Empty(t, e.live)
}

func TestRouteDeploy_StoppedModuleIsLeftOut(t *testing.T) {
	e := newModuleDeployEnv(t, 1)
	e.repo.stopped = []models.StoppedDynamicModule{{SHA256: file("a").SHA256}}
	cfg := withModuleFile("a")
	cfg.Lua = &models.LuaExtensionConfig{Type: "Inline", Inline: "function envoy_on_request(h) end"}
	require.NoError(t, e.deployWith(cfg))
	assert.Equal(t, []string{"", ""}, e.liveModules())
	for _, p := range e.live {
		assert.Contains(t, p.GetAnnotations(), kubernetes.StoppedDynamicModuleAnnotation)
		lua, _, _ := unstructured.NestedSlice(p.Object, "spec", "lua")
		assert.Len(t, lua, 1, "the route's other extensions keep running")
	}
}

func TestRouteDeploy_KeepsModuleWhileAPolicyMayUseIt(t *testing.T) {
	t.Run("a policy can't be deleted", func(t *testing.T) {
		e := newModuleDeployEnv(t, 1)
		require.NoError(t, e.deployWith(withModuleFile("a")))
		e.policy, e.deleteErr = nil, errors.New("apiserver down")
		err := e.redeploy()
		require.ErrorContains(t, err, "apiserver down")
		assert.Len(t, e.repo.uses, 1)
	})
	t.Run("old client routes can't be cleaned up", func(t *testing.T) {
		e := newModuleDeployEnv(t, 1)
		require.NoError(t, e.deployWith(withModuleFile("a")))
		e.staleErr = errors.New("apiserver down")
		require.NoError(t, e.deployWith(withModuleFile("b")), "that never failed a deploy")
		assert.Len(t, e.repo.uses, 2)
		e.staleErr = nil
		require.NoError(t, e.deployWith(withModuleFile("b")))
		assert.Len(t, e.repo.uses, 1, "the next deploy releases it")
	})
	t.Run("the stored policy can't be read", func(t *testing.T) {
		e := newModuleDeployEnv(t, 1)
		require.NoError(t, e.deployWith(withModuleFile("a")))
		e.take()
		e.lookup = errors.New("connection refused")
		err := e.redeploy()
		require.ErrorIs(t, err, e.lookup)
		assert.Empty(t, e.take())
	})
}

func TestRouteDelete_ReleasesDynamicModule(t *testing.T) {
	e := newModuleDeployEnv(t, 1)
	require.NoError(t, e.deployWith(withModuleFile("a")))
	e.take()
	e.approval.Action = models.ApprovalActionDelete

	e.deleteErr = errors.New("apiserver down")
	err := e.redeploy()
	require.ErrorIs(t, err, services.ErrClusterCleanup)
	assert.Len(t, e.repo.uses, 1)

	e.deleteErr = nil
	e.take()
	err = e.redeploy()
	require.NoError(t, err)
	assert.Equal(t, []string{"lock", "delete policy", "delete policy", "release", "envoyproxy []", "unlock"}, e.take())
}

// moduleWriteEnv can save and preview a route of a domain on f's template.
func moduleWriteEnv(t *testing.T, f *modulesFixture, stored *models.EnvoyExtensionPolicy) (svc *services.RouteService, route *models.Route, create *services.CreateRouteInput) {
	t.Helper()
	eepRepo := new(mocks.MockEnvoyExtensionPolicyRepository)
	svc, routeRepo, approvalRepo, policyRepo, domainRepo, teamRepo := newTestRouteServiceWith(func(d *services.RouteServiceDeps) {
		d.Modules, d.EnvoyExtensionPolicyRepo = f.DynamicModules, eepRepo
	})
	domain := makeTestDomain(uuid.New(), f.template.ProjectID)
	domain.DomainTemplateID = &f.template.ID
	route = makeTestRoute(uuid.New(), domain.ID)
	route.Status, route.SecurityMode = models.RouteStatusActive, models.SecurityModeGeneral
	create = &services.CreateRouteInput{Name: "new-route", TeamID: uuid.New(), Config: makeBasicHTTPRouteConfig()}

	var storedErr error
	if stored == nil {
		storedErr = gorm.ErrRecordNotFound
	}
	eepRepo.On("GetByRouteID", route.ID).Return(stored, storedErr).Maybe()
	eepRepo.On("Create", mock.Anything).Return(nil).Maybe()
	eepRepo.On("Upsert", mock.Anything).Return(nil).Maybe()
	routeRepo.On("GetByID", route.ID).Return(route, nil).Maybe()
	routeRepo.On("ExistsByName", domain.ID, mock.Anything).Return(false, nil).Maybe()
	routeRepo.On("ListByDomainID", domain.ID, 1, 10000, (*uuid.UUID)(nil), "", "", "", map[string]string(nil)).Return([]models.Route{}, int64(0), nil).Maybe()
	routeRepo.On("Create", mock.Anything).Return(nil).Maybe()
	routeRepo.On("Update", mock.Anything).Return(nil).Maybe()
	domainRepo.On("GetByID", domain.ID).Return(domain, nil)
	teamRepo.On("GetByID", create.TeamID).Return(&models.Team{ID: create.TeamID}, nil).Maybe()
	policyRepo.On("GetByProjectAndEntity", domain.ProjectID, "route", mock.Anything).Return(nil, models.ErrPolicyNotFound).Maybe()
	approvalRepo.On("GetPendingByEntityID", models.ApprovalEntityRoute, route.ID).Return(nil, errors.New("not found")).Maybe()
	approvalRepo.On("Create", mock.Anything).Return(nil).Maybe()
	create.Config.Matches[0].Path.Value = "/new"
	return svc, route, create
}

func TestRouteSave_ChecksDynamicModule(t *testing.T) {
	f := newModulesFixture(t)
	svc, route, create := moduleWriteEnv(t, f, nil)
	domainID := *route.DomainID
	bad := &routeplan.EnvoyExtensionPolicyInput{DynamicModule: &models.DynamicModuleExtensionConfig{URL: "https://example.com/a.so", SHA256: "short"}}
	create.ExtensionPolicy = bad
	update := &services.UpdateRouteInput{Config: makeBasicHTTPRouteConfig(), ExtensionPolicy: bad}

	for name, call := range map[string]func() error{
		"create":         func() error { _, err := svc.Create(domainID, create, uuid.New()); return err },
		"update":         func() error { _, err := svc.Update(route.ID, update, uuid.New()); return err },
		"preview create": func() error { _, err := svc.PreviewCreate(domainID, create); return err },
		"preview update": func() error { _, err := svc.PreviewUpdate(route.ID, update); return err },
	} {
		assert.ErrorIs(t, call(), services.ErrInvalidDynamicModule, name)
	}
	assert.Zero(t, f.checker.calls)

	good := &routeplan.EnvoyExtensionPolicyInput{DynamicModule: file("a")}
	create.ExtensionPolicy, update.ExtensionPolicy = good, good
	f.checker.result.Warning = "couldn't reach it"
	created, err := svc.PreviewCreate(domainID, create)
	require.NoError(t, err)
	require.NotNil(t, created.DynamicModuleCheck)
	assert.Equal(t, "couldn't reach it", created.DynamicModuleCheck.Warning)
	assert.Contains(t, created.ProposedEnvoyExtensionPolicyYAML, file("a").RegisteredName())
	updated, err := svc.PreviewUpdate(route.ID, update)
	require.NoError(t, err)
	assert.NotNil(t, updated.DynamicModuleCheck)

	// The preview is on another tab, so the save says it too.
	saved, err := svc.Update(route.ID, update, uuid.New())
	require.NoError(t, err)
	assert.Equal(t, []string{"Dynamic module: couldn't reach it"}, saved.SaveWarnings)
	saved, err = svc.Create(domainID, create, uuid.New())
	require.NoError(t, err)
	assert.Equal(t, []string{"Dynamic module: couldn't reach it"}, saved.SaveWarnings)
}

// An update is stored before it is approved. Until then nothing about the
// gateway may change.
func TestUpdateAwaitingApproval_LeavesModulesAlone(t *testing.T) {
	f := newModulesFixture(t)
	svc, route, _ := moduleWriteEnv(t, f, nil)
	got, err := svc.Update(route.ID, &services.UpdateRouteInput{Config: makeBasicHTTPRouteConfig(),
		ExtensionPolicy: &routeplan.EnvoyExtensionPolicyInput{DynamicModule: file("a")}}, uuid.New())
	require.NoError(t, err)
	assert.Equal(t, models.RouteStatusPendingUpdate, got.Status)
	assert.Equal(t, 1, f.checker.calls)
	assert.Empty(t, f.log)
	assert.Empty(t, f.repo.uses)
}

func TestRouteRead_ShowsStoppedModule(t *testing.T) {
	f := newModulesFixture(t)
	svc, route, _ := moduleWriteEnv(t, f, &models.EnvoyExtensionPolicy{Config: withModuleFile("a")})
	got, err := svc.GetEnvoyExtensionPolicy(route.ID)
	require.NoError(t, err)
	assert.False(t, got.DynamicModuleStopped)
	f.repo.stopped = []models.StoppedDynamicModule{{SHA256: file("a").SHA256}}
	got, err = svc.GetEnvoyExtensionPolicy(route.ID)
	require.NoError(t, err)
	assert.True(t, got.DynamicModuleStopped)
	yamls, err := svc.GenerateYAMLs(route.ID)
	require.NoError(t, err)
	assert.Contains(t, yamls.EnvoyExtensionPolicyYAML, kubernetes.StoppedDynamicModuleAnnotation)
}

// domainModuleEnv is a domain on f's template, with a cluster that can fail.
type domainModuleEnv struct {
	*modulesFixture
	svc    *services.DomainService
	domain *models.Domain
	stored *models.EnvoyExtensionPolicy
	live   *unstructured.Unstructured
	fail   error
}

func newDomainModuleEnv(t *testing.T) *domainModuleEnv {
	t.Helper()
	e := &domainModuleEnv{modulesFixture: newModulesFixture(t)}
	e.domain = makeTestDomain(uuid.New(), e.template.ProjectID)
	e.domain.DomainTemplateID = &e.template.ID
	deps := fullDomainServiceDeps()
	k8s, rows := new(mocks.MockKubernetesService), new(mocks.MockEnvoyExtensionPolicyRepository)
	deps.Modules, deps.ExtPolicyRepo = e.DynamicModules, rows
	deps.K8sGateways, deps.K8sPolicies, deps.K8sBackends = k8s, k8s, k8s
	domainRepo := deps.DomainRepo.(*mocks.MockDomainRepository)
	domainRepo.On("GetByID", e.domain.ID).Return(e.domain, nil)
	domainRepo.On("CountRoutes", e.domain.ID).Return(int64(0), nil).Maybe()
	domainRepo.On("Delete", e.domain.ID).Return(nil).Maybe()
	settings := deps.SettingsRepo.(*mocks.MockDomainSettingsRepository)
	settings.On("GetByDomainID", e.domain.ID).Return(nil, gorm.ErrRecordNotFound).Maybe()
	settings.On("DeleteByDomainID", e.domain.ID).Return(nil).Maybe()
	rows.On("GetByDomainID", e.domain.ID).Return(
		func(uuid.UUID) *models.EnvoyExtensionPolicy { return e.stored },
		func(uuid.UUID) error {
			if e.stored == nil {
				return gorm.ErrRecordNotFound
			}
			return nil
		}).Maybe()
	rows.On("Upsert", mock.Anything).Return(nil).Run(func(a mock.Arguments) { e.stored = a.Get(0).(*models.EnvoyExtensionPolicy) }).Maybe()
	rows.On("DeleteByDomainID", e.domain.ID).Return(nil).Run(func(mock.Arguments) { e.stored = nil }).Maybe()
	k8s.On("UpdateEnvoyExtensionPolicy", mock.Anything, mock.Anything, mock.Anything).Return(nil).Run(func(a mock.Arguments) {
		e.live = a.Get(2).(*unstructured.Unstructured)
		e.log = append(e.log, "policy")
	}).Maybe()
	k8s.On("DeleteEnvoyExtensionPolicy", mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(func(context.Context, uuid.UUID, string, string) error {
		if e.fail == nil {
			e.live = nil
			e.log = append(e.log, "delete policy")
		}
		return e.fail
	}).Maybe()
	for _, name := range []string{"DeleteBackend", "DeleteBackendTrafficPolicy", "DeleteClientTrafficPolicy", "DeleteGateway"} {
		k8s.On(name, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(nil).Maybe()
	}
	e.svc = services.NewDomainService(deps)
	return e
}

func (e *domainModuleEnv) save(ext *models.EnvoyExtensionPolicyConfig) error {
	_, _, err := e.svc.UpdateDomainSettings(e.domain.ID, &services.UpdateDomainSettingsInput{ExtensionPolicy: ext})
	return err
}

func TestDomainSettings_DynamicModule(t *testing.T) {
	e := newDomainModuleEnv(t)
	a := withModuleFile("a")
	require.NoError(t, e.save(&a))
	assert.Equal(t, []string{"lock", "envoyproxy [a]", "add a", "policy", "unlock"}, e.take())

	got, err := e.svc.GetDomainEnvoyExtensionPolicy(e.domain.ID)
	require.NoError(t, err)
	assert.False(t, got.DynamicModuleStopped)
	e.repo.stopped = []models.StoppedDynamicModule{{SHA256: file("a").SHA256}}
	got, err = e.svc.GetDomainEnvoyExtensionPolicy(e.domain.ID)
	require.NoError(t, err)
	assert.True(t, got.DynamicModuleStopped)
	err = e.save(&a)
	require.ErrorIs(t, err, services.ErrInvalidDomainSettings)
	require.ErrorIs(t, err, services.ErrModuleStopped)
	assert.Empty(t, e.take())
	e.repo.stopped = nil

	preview, err := e.svc.PreviewSettingsChanges(e.domain.ID, &services.DomainSettingsPreviewInput{
		UpdateDomainSettingsInput: services.UpdateDomainSettingsInput{ExtensionPolicy: ptr(withModuleFile("b"))}}, uuid.New())
	require.NoError(t, err)
	assert.NotNil(t, preview.DynamicModuleCheck)
	assert.Contains(t, preview.CurrentEnvoyExtensionPolicyYaml, file("a").RegisteredName())
	assert.Contains(t, preview.ProposedEnvoyExtensionPolicyYaml, file("b").RegisteredName())
	e.checker.err = errors.New("not a module")
	_, err = e.svc.PreviewSettingsChanges(e.domain.ID, &services.DomainSettingsPreviewInput{
		UpdateDomainSettingsInput: services.UpdateDomainSettingsInput{ExtensionPolicy: ptr(withModuleFile("b"))}}, uuid.New())
	require.ErrorIs(t, err, services.ErrInvalidDomainSettings)

	e.repo.ownExtensions = []models.RouteRef{{Name: "lua"}}
	routes, err := e.svc.RoutesWithOwnExtensions(e.domain.ID)
	require.NoError(t, err)
	assert.Equal(t, e.repo.ownExtensions, routes)
}

// A domain's module is live as soon as it is saved, so the save itself has to
// say that the file couldn't be checked.
func TestDomainSettings_WarnsOnSave(t *testing.T) {
	e := newDomainModuleEnv(t)
	e.checker.result.Warning = "couldn't reach it"
	_, warnings, err := e.svc.UpdateDomainSettings(e.domain.ID, &services.UpdateDomainSettingsInput{ExtensionPolicy: ptr(withModuleFile("a"))})
	require.NoError(t, err)
	assert.Equal(t, []string{"Dynamic module: couldn't reach it"}, warnings)
}

func ptr[T any](v T) *T { return &v }

func TestDomainExtensions_FailedDeleteKeepsRegistration(t *testing.T) {
	e := newDomainModuleEnv(t)
	a := withModuleFile("a")
	require.NoError(t, e.save(&a))
	e.take()

	e.fail = errors.New("apiserver down")
	require.ErrorIs(t, e.save(nil), services.ErrClusterCleanup)
	assert.NotNil(t, e.stored, "the settings keep showing what is live")
	assert.Len(t, e.repo.uses, 1)

	e.fail = nil
	e.take()
	require.NoError(t, e.save(nil))
	assert.Equal(t, []string{"lock", "delete policy", "release", "envoyproxy []", "unlock"}, e.take())
	assert.Nil(t, e.stored)
}

func TestDomainDelete_ReleasesDynamicModule(t *testing.T) {
	e := newDomainModuleEnv(t)
	a := withModuleFile("a")
	require.NoError(t, e.save(&a))
	e.take()
	require.NoError(t, e.svc.Delete(e.domain.ID))
	assert.Equal(t, []string{"lock", "delete policy", "release", "envoyproxy []", "unlock"}, e.take())
}
