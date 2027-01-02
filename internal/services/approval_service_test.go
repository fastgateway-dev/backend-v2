package services_test

import (
	"encoding/json"
	"errors"
	"testing"

	approvalpkg "github.com/fastgateway-dev/backend-v2/internal/approval"
	"github.com/fastgateway-dev/backend-v2/internal/mocks"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/routeplan"
	"github.com/fastgateway-dev/backend-v2/internal/services"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// ---------------------------------------------------------------------------
// Engine wiring
//
// Phase 2D Task 7: ApprovalService.ApproveStage / RejectStage /
// CancelApproval are pure delegation to internal/approval. These tests
// therefore have to wire the engine the way cmd/server does. approval.New
// panics on a nil dependency by design, so every slot gets a mock even when
// the test does not exercise it.
// ---------------------------------------------------------------------------

// Phase 2E Task 6: the engine is a required ApprovalServiceDeps field, so it
// is built before the service rather than attached afterwards through
// SetApprovalEngine. newTestApprovalService calls this with its own
// (nil-substituted) repositories, which is what every call site already
// passed; a test that needs the engine itself calls newApprovalEngine
// directly and hands it to newTestApprovalServiceWithEngine.
func newApprovalEngine(
	approvalRepo *mocks.MockUnifiedApprovalRepository,
	teamRepo *mocks.MockTeamRepository,
	projectRepo *mocks.MockProjectRepository,
	routeRepo *mocks.MockRouteRepository,
) *approvalpkg.Engine {
	if approvalRepo == nil {
		approvalRepo = new(mocks.MockUnifiedApprovalRepository)
	}
	if teamRepo == nil {
		teamRepo = new(mocks.MockTeamRepository)
	}
	if projectRepo == nil {
		projectRepo = new(mocks.MockProjectRepository)
	}
	if routeRepo == nil {
		routeRepo = new(mocks.MockRouteRepository)
	}

	// The engine always records stage reviews (the pre-2D nil guard silently
	// downgraded MinApprovers>1 to 1). A single approval satisfies the
	// default MinApprovers of 1.
	stageReviewRepo := new(mocks.MockApprovalStageReviewRepository)
	stageReviewRepo.On("ListByStageID", mock.Anything).
		Return([]models.ApprovalStageReview{}, nil).Maybe()
	stageReviewRepo.On("Create", mock.AnythingOfType("*models.ApprovalStageReview")).
		Return(nil).Maybe()
	stageReviewRepo.On("CountByStageAndDecision", mock.Anything, mock.Anything).
		Return(int64(1), nil).Maybe()

	policyRepo := new(mocks.MockApprovalPolicyRepository)
	k8s := new(mocks.MockKubernetesService)
	wafRepo := new(mocks.MockWafPolicyRepository)
	wafRepo.On("DeleteByRouteID", mock.Anything).Return(nil).Maybe() // an approved update without a WAF

	engine := approvalpkg.New(approvalRepo, stageReviewRepo, policyRepo, teamRepo, projectRepo)
	// RouteService is the route completer (approval.Completer +
	// approval.CancelAuthorizer). Tests that exercise a client_attachment
	// approval register that entity type themselves, using the returned
	// engine.
	routeSvc := services.NewRouteService(services.RouteServiceDeps{
		Modules:                  services.NoModules{},
		RouteRepo:                routeRepo,
		ApprovalRepo:             approvalRepo,
		PolicyRepo:               policyRepo,
		DomainRepo:               new(mocks.MockDomainRepository),
		TeamRepo:                 teamRepo,
		ProjectNamespaceRepo:     new(mocks.MockProjectNamespaceRepository),
		SecurityPolicyRepo:       new(mocks.MockSecurityPolicyRepository),
		BackendTrafficPolicyRepo: new(mocks.MockBackendTrafficPolicyRepository),
		EnvoyExtensionPolicyRepo: new(mocks.MockEnvoyExtensionPolicyRepository),
		WafPolicyRepo:            wafRepo,
		ClientAttachmentRepo:     new(mocks.MockClientAttachmentRepository),
		ClientIPRepo:             new(mocks.MockClientIPRepository),
		ClientHeaderRepo:         new(mocks.MockClientHeaderRepository),
		ClientRepo:               new(mocks.MockClientRepository),
		ProjectRepo:              projectRepo,
		WafConfig:                routeplan.WAFConfig{},
		Domains:                  noopCTPEnsurer{},
		RouteVersions:            noopVersionRecorder{},
		Approvals:                engine,
		// Phase 2E Task 9 made the seven cluster roles required, so this
		// RouteService -- which exists only to be the engine's route
		// completer -- has to name them. No test here reaches Kubernetes;
		// an unexpected call on a bare mock fails loudly, which is the
		// point.
		K8sRoutes:        k8s,
		K8sPolicies:      k8s,
		K8sBackends:      k8s,
		K8sBackendReaper: k8s,
		K8sSecrets:       k8s,
		K8sAPIKeys:       k8s,
		K8sRefGrants:     k8s,
		Streams:          new(mocks.MockStreamReader),
		K8sL4Routes:      k8s,
		Capabilities:     stubL4Capabilities{},
	})
	engine.Register(models.ApprovalEntityRoute, routeSvc)
	// The engine is returned so a client_attachment test can register its own
	// ClientAttachmentService as that entity type's completer (Task 8).
	return engine
}

// newTestApprovalService stands in for services.NewApprovalService now that
// every dependency is required (Phase 2E Task 3). Every test below built its
// ApprovalService positionally, passing nil for whatever the test did not
// need; this helper preserves that call shape by substituting an inert mock
// for any nil argument so construction does not panic.
//
// Only approvalRepo, policyRepo, routeRepo and domainRepo are ever read by
// ApprovalService itself (see the doc comment on ApprovalServiceDeps);
// teamRepo and projectRepo reach it only through the engine. Phase 2E Task 10
// deleted the k8sService parameter: it was defaulted to a fresh mock and then
// never forwarded anywhere, so every caller was passing a mock into a void.
func newTestApprovalService(
	approvalRepo *mocks.MockUnifiedApprovalRepository,
	policyRepo *mocks.MockApprovalPolicyRepository,
	teamRepo *mocks.MockTeamRepository,
	routeRepo *mocks.MockRouteRepository,
	projectRepo *mocks.MockProjectRepository,
	domainRepo *mocks.MockDomainRepository,
	wafConfig routeplan.WAFConfig,
) *services.ApprovalService {
	return newTestApprovalServiceWithEngine(
		newApprovalEngine(approvalRepo, teamRepo, projectRepo, routeRepo),
		approvalRepo, policyRepo, teamRepo, routeRepo, projectRepo, domainRepo, wafConfig)
}

// newTestApprovalServiceWithEngine is newTestApprovalService for the tests
// that need to hold the engine themselves -- to register a second entity
// type's completer on it, for instance. Phase 2E Task 6 made the engine a
// required constructor parameter, so it can no longer be attached after the
// service is built.
func newTestApprovalServiceWithEngine(
	engine *approvalpkg.Engine,
	approvalRepo *mocks.MockUnifiedApprovalRepository,
	policyRepo *mocks.MockApprovalPolicyRepository,
	teamRepo *mocks.MockTeamRepository,
	routeRepo *mocks.MockRouteRepository,
	projectRepo *mocks.MockProjectRepository,
	domainRepo *mocks.MockDomainRepository,
	wafConfig routeplan.WAFConfig,
) *services.ApprovalService {
	if approvalRepo == nil {
		approvalRepo = new(mocks.MockUnifiedApprovalRepository)
	}
	if policyRepo == nil {
		policyRepo = new(mocks.MockApprovalPolicyRepository)
	}
	if teamRepo == nil {
		teamRepo = new(mocks.MockTeamRepository)
	}
	if routeRepo == nil {
		routeRepo = new(mocks.MockRouteRepository)
	}
	if projectRepo == nil {
		projectRepo = new(mocks.MockProjectRepository)
	}
	if domainRepo == nil {
		domainRepo = new(mocks.MockDomainRepository)
	}
	return services.NewApprovalService(services.ApprovalServiceDeps{
		ApprovalRepo:             approvalRepo,
		PolicyRepo:               policyRepo,
		RouteRepo:                routeRepo,
		DomainRepo:               domainRepo,
		BackendTrafficPolicyRepo: new(mocks.MockBackendTrafficPolicyRepository),
		WafConfig:                wafConfig,
		Approvals:                engine,
		// Bare mocks: a test that reaches an L4 lookup or render without
		// saying so fails on the unexpected call. The L4 tests build their
		// own service (newL4ApprovalFixture).
		Streams:     new(mocks.MockApprovalStreamReader),
		L4Manifests: new(mocks.MockL4ManifestRenderer),
	})
}

// ---------------------------------------------------------------------------
// GetByID
// ---------------------------------------------------------------------------

func TestApprovalService_GetByID_Success(t *testing.T) {
	approvalRepo := new(mocks.MockUnifiedApprovalRepository)
	svc := newTestApprovalService(approvalRepo, nil, nil, nil, nil, nil, routeplan.WAFConfig{})

	id := uuid.New()
	expected := &models.Approval{ID: id, Status: models.ApprovalStatusPending}
	approvalRepo.On("GetByID", id).Return(expected, nil)

	result, err := svc.GetByID(id)

	require.NoError(t, err)
	assert.Equal(t, id, result.ID)
	assert.Equal(t, models.ApprovalStatusPending, result.Status)
	approvalRepo.AssertExpectations(t)
}

func TestApprovalService_GetByID_NotFound(t *testing.T) {
	approvalRepo := new(mocks.MockUnifiedApprovalRepository)
	svc := newTestApprovalService(approvalRepo, nil, nil, nil, nil, nil, routeplan.WAFConfig{})

	id := uuid.New()
	approvalRepo.On("GetByID", id).Return(nil, errors.New("not found"))

	_, err := svc.GetByID(id)

	require.Error(t, err)
}

// ---------------------------------------------------------------------------
// ListByProjectID
// ---------------------------------------------------------------------------

func TestApprovalService_ListByProjectID_NoRoutes(t *testing.T) {
	approvalRepo := new(mocks.MockUnifiedApprovalRepository)
	routeRepo := new(mocks.MockRouteRepository)
	domainRepo := new(mocks.MockDomainRepository)
	svc := newTestApprovalService(approvalRepo, nil, nil, routeRepo, nil, domainRepo, routeplan.WAFConfig{})

	projectID := uuid.New()
	approvals := []models.Approval{
		{ID: uuid.New(), EntityType: models.ApprovalEntityClientAttachment, Status: models.ApprovalStatusPending},
	}
	approvalRepo.On("ListByProjectID", projectID, 1, 10, "pending", "").Return(approvals, int64(1), nil)

	result, total, err := svc.ListByProjectID(projectID, 1, 10, "pending", "")

	require.NoError(t, err)
	assert.Len(t, result, 1)
	assert.Equal(t, int64(1), total)
	approvalRepo.AssertExpectations(t)
}

func TestApprovalService_ListByProjectID_WithRouteEnrichment(t *testing.T) {
	approvalRepo := new(mocks.MockUnifiedApprovalRepository)
	routeRepo := new(mocks.MockRouteRepository)
	domainRepo := new(mocks.MockDomainRepository)
	svc := newTestApprovalService(approvalRepo, nil, nil, routeRepo, nil, domainRepo, routeplan.WAFConfig{})

	projectID := uuid.New()
	routeID := uuid.New()
	domainID := uuid.New()

	approvals := []models.Approval{
		{ID: uuid.New(), EntityType: models.ApprovalEntityRoute, EntityID: routeID, Status: models.ApprovalStatusPending},
	}
	approvalRepo.On("ListByProjectID", projectID, 1, 10, "", "").Return(approvals, int64(1), nil)
	routeRepo.On("GetByIDs", mock.AnythingOfType("[]uuid.UUID")).Return([]models.Route{
		{ID: routeID, Name: "my-route", DomainID: &domainID},
	}, nil)
	domainRepo.On("GetByIDs", mock.AnythingOfType("[]uuid.UUID")).Return([]models.Domain{
		{ID: domainID, Hostname: "example.com"},
	}, nil)

	result, total, err := svc.ListByProjectID(projectID, 1, 10, "", "")

	require.NoError(t, err)
	assert.Equal(t, int64(1), total)
	assert.Equal(t, "my-route", result[0].EntityName)
	assert.Equal(t, "example.com", result[0].DomainName)
}

func TestApprovalService_ListByProjectID_RepoError(t *testing.T) {
	approvalRepo := new(mocks.MockUnifiedApprovalRepository)
	svc := newTestApprovalService(approvalRepo, nil, nil, nil, nil, nil, routeplan.WAFConfig{})

	projectID := uuid.New()
	approvalRepo.On("ListByProjectID", projectID, 1, 10, "", "").Return([]models.Approval(nil), int64(0), errors.New("db error"))

	_, _, err := svc.ListByProjectID(projectID, 1, 10, "", "")

	require.Error(t, err)
}

// ---------------------------------------------------------------------------
// CountPendingByProjectID
// ---------------------------------------------------------------------------

func TestApprovalService_CountPendingByProjectID(t *testing.T) {
	approvalRepo := new(mocks.MockUnifiedApprovalRepository)
	svc := newTestApprovalService(approvalRepo, nil, nil, nil, nil, nil, routeplan.WAFConfig{})

	projectID := uuid.New()
	approvalRepo.On("CountPendingByProjectID", projectID).Return(int64(5), nil)

	count, err := svc.CountPendingByProjectID(projectID)

	require.NoError(t, err)
	assert.Equal(t, int64(5), count)
	approvalRepo.AssertExpectations(t)
}

// ---------------------------------------------------------------------------
// ListPolicies
// ---------------------------------------------------------------------------

func TestApprovalService_ListPolicies(t *testing.T) {
	policyRepo := new(mocks.MockApprovalPolicyRepository)
	svc := newTestApprovalService(nil, policyRepo, nil, nil, nil, nil, routeplan.WAFConfig{})

	projectID := uuid.New()
	policies := []models.ApprovalPolicy{
		{ID: uuid.New(), ProjectID: projectID},
	}
	policyRepo.On("ListByProjectID", projectID).Return(policies, nil)

	result, err := svc.ListPolicies(projectID)

	require.NoError(t, err)
	assert.Len(t, result, 1)
	policyRepo.AssertExpectations(t)
}

// ---------------------------------------------------------------------------
// UpsertPolicy
// ---------------------------------------------------------------------------

func TestApprovalService_UpsertPolicy(t *testing.T) {
	policyRepo := new(mocks.MockApprovalPolicyRepository)
	svc := newTestApprovalService(nil, policyRepo, nil, nil, nil, nil, routeplan.WAFConfig{})

	policy := &models.ApprovalPolicy{
		ID:        uuid.New(),
		ProjectID: uuid.New(),
	}
	policyRepo.On("Upsert", policy).Return(nil)

	err := svc.UpsertPolicy(policy)

	require.NoError(t, err)
	policyRepo.AssertExpectations(t)
}

// ---------------------------------------------------------------------------
// ApproveStage
// ---------------------------------------------------------------------------

func TestApprovalService_ApproveStage_SingleStage_Success(t *testing.T) {
	approvalRepo := new(mocks.MockUnifiedApprovalRepository)
	teamRepo := new(mocks.MockTeamRepository)
	projectRepo := new(mocks.MockProjectRepository)
	routeRepo := new(mocks.MockRouteRepository)
	svc := newTestApprovalService(approvalRepo, nil, teamRepo, routeRepo, projectRepo, nil, routeplan.WAFConfig{})

	approvalID := uuid.New()
	stageID := uuid.New()
	projectID := uuid.New()
	entityID := uuid.New()
	submitterID := uuid.New()
	reviewerID := uuid.New()

	approval := &models.Approval{
		ID:          approvalID,
		ProjectID:   projectID,
		EntityType:  models.ApprovalEntityRoute,
		EntityID:    entityID,
		Action:      models.ApprovalActionCreate,
		SubmittedBy: submitterID,
		Status:      models.ApprovalStatusPending,
		Stages: []models.ApprovalStage{
			{
				ID:                 stageID,
				ApprovalID:         approvalID,
				StageOrder:         1,
				RequiredPermission: "route.approve",
				Status:             models.ApprovalStatusPending,
			},
		},
	}

	reviewer := &models.User{ID: reviewerID, Role: models.UserRoleOwner}

	approvalRepo.On("GetByID", approvalID).Return(approval, nil).Times(2)
	approvalRepo.On("UpdateStage", mock.AnythingOfType("*models.ApprovalStage")).Return(nil)
	approvalRepo.On("Update", mock.AnythingOfType("*models.Approval")).Return(nil)
	// onApprovalComplete -> onRouteApprovalComplete
	routeRepo.On("GetByID", entityID).Return(&models.Route{
		ID:     entityID,
		Status: models.RouteStatusPendingCreate,
	}, nil)
	routeRepo.On("Update", mock.AnythingOfType("*models.Route")).Return(nil)

	result, err := svc.ApproveStage(approvalID, stageID, reviewer)

	require.NoError(t, err)
	assert.NotNil(t, result)
	approvalRepo.AssertExpectations(t)
}

func TestApprovalService_ApproveStage_MultiStage_Success(t *testing.T) {
	approvalRepo := new(mocks.MockUnifiedApprovalRepository)
	teamRepo := new(mocks.MockTeamRepository)
	projectRepo := new(mocks.MockProjectRepository)
	svc := newTestApprovalService(approvalRepo, nil, teamRepo, nil, projectRepo, nil, routeplan.WAFConfig{})

	approvalID := uuid.New()
	stage1ID := uuid.New()
	stage2ID := uuid.New()
	projectID := uuid.New()
	submitterID := uuid.New()
	reviewerID := uuid.New()

	// Approve stage 1 of 2 - should NOT trigger onApprovalComplete
	approval := &models.Approval{
		ID:          approvalID,
		ProjectID:   projectID,
		EntityType:  models.ApprovalEntityRoute,
		EntityID:    uuid.New(),
		SubmittedBy: submitterID,
		Status:      models.ApprovalStatusPending,
		Stages: []models.ApprovalStage{
			{ID: stage1ID, StageOrder: 1, RequiredPermission: "route.approve", Status: models.ApprovalStatusPending},
			{ID: stage2ID, StageOrder: 2, RequiredPermission: "route.approve", Status: models.ApprovalStatusPending},
		},
	}

	reviewer := &models.User{ID: reviewerID, Role: models.UserRoleOwner}

	approvalRepo.On("GetByID", approvalID).Return(approval, nil).Times(2)
	approvalRepo.On("UpdateStage", mock.AnythingOfType("*models.ApprovalStage")).Return(nil)
	// No Update on approval since not all stages are approved

	result, err := svc.ApproveStage(approvalID, stage1ID, reviewer)

	require.NoError(t, err)
	assert.NotNil(t, result)
}

func TestApprovalService_ApproveStage_SubmitterCannotApprove(t *testing.T) {
	approvalRepo := new(mocks.MockUnifiedApprovalRepository)
	projectRepo := new(mocks.MockProjectRepository)
	svc := newTestApprovalService(approvalRepo, nil, nil, nil, projectRepo, nil, routeplan.WAFConfig{})
	// The engine always consults the project's self-approval setting; the
	// pre-2D nil-repo guard that skipped this lookup is gone.
	projectRepo.On("GetByID", mock.Anything).Return(nil, errors.New("not found"))

	userID := uuid.New()
	approvalID := uuid.New()
	stageID := uuid.New()

	approval := &models.Approval{
		ID:          approvalID,
		EntityType:  models.ApprovalEntityRoute,
		SubmittedBy: userID,
		Status:      models.ApprovalStatusPending,
		Stages: []models.ApprovalStage{
			{ID: stageID, StageOrder: 1, Status: models.ApprovalStatusPending},
		},
	}
	reviewer := &models.User{ID: userID, Role: models.UserRoleUser}

	approvalRepo.On("GetByID", approvalID).Return(approval, nil)

	_, err := svc.ApproveStage(approvalID, stageID, reviewer)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "submitter cannot approve")
}

func TestApprovalService_ApproveStage_NotPending(t *testing.T) {
	approvalRepo := new(mocks.MockUnifiedApprovalRepository)
	svc := newTestApprovalService(approvalRepo, nil, nil, nil, nil, nil, routeplan.WAFConfig{})

	approvalID := uuid.New()
	approval := &models.Approval{
		ID:     approvalID,
		Status: models.ApprovalStatusApproved,
	}
	approvalRepo.On("GetByID", approvalID).Return(approval, nil)

	_, err := svc.ApproveStage(approvalID, uuid.New(), &models.User{ID: uuid.New()})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "not pending")
}

func TestApprovalService_ApproveStage_StageNotFound(t *testing.T) {
	approvalRepo := new(mocks.MockUnifiedApprovalRepository)
	svc := newTestApprovalService(approvalRepo, nil, nil, nil, nil, nil, routeplan.WAFConfig{})

	approvalID := uuid.New()
	submitterID := uuid.New()
	reviewerID := uuid.New()
	approval := &models.Approval{
		ID:          approvalID,
		EntityType:  models.ApprovalEntityRoute,
		SubmittedBy: submitterID,
		Status:      models.ApprovalStatusPending,
		Stages:      []models.ApprovalStage{},
	}
	approvalRepo.On("GetByID", approvalID).Return(approval, nil)

	_, err := svc.ApproveStage(approvalID, uuid.New(), &models.User{ID: reviewerID})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "stage not found")
}

func TestApprovalService_ApproveStage_WrongPermission(t *testing.T) {
	approvalRepo := new(mocks.MockUnifiedApprovalRepository)
	teamRepo := new(mocks.MockTeamRepository)
	projectRepo := new(mocks.MockProjectRepository)
	svc := newTestApprovalService(approvalRepo, nil, teamRepo, nil, projectRepo, nil, routeplan.WAFConfig{})

	approvalID := uuid.New()
	stageID := uuid.New()
	projectID := uuid.New()
	submitterID := uuid.New()
	reviewerID := uuid.New()

	approval := &models.Approval{
		ID:          approvalID,
		ProjectID:   projectID,
		EntityType:  models.ApprovalEntityRoute,
		SubmittedBy: submitterID,
		Status:      models.ApprovalStatusPending,
		Stages: []models.ApprovalStage{
			{ID: stageID, StageOrder: 1, RequiredPermission: "route.approve", Status: models.ApprovalStatusPending},
		},
	}
	reviewer := &models.User{ID: reviewerID, Role: models.UserRoleUser}

	approvalRepo.On("GetByID", approvalID).Return(approval, nil)
	projectRepo.On("IsAdmin", projectID, reviewerID).Return(false, nil)
	teamRepo.On("HasPermissionInProject", projectID, reviewerID, models.Permission("route.approve")).Return(false, nil)

	_, err := svc.ApproveStage(approvalID, stageID, reviewer)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "required permission")
}

// ---------------------------------------------------------------------------
// ApproveStage - onApprovalComplete for client_attachment entity type
// ---------------------------------------------------------------------------

func TestApprovalService_ApproveStage_ClientAttachment_Complete(t *testing.T) {
	approvalRepo := new(mocks.MockUnifiedApprovalRepository)
	teamRepo := new(mocks.MockTeamRepository)
	projectRepo := new(mocks.MockProjectRepository)
	routeRepo := new(mocks.MockRouteRepository)
	attachmentRepo := new(mocks.MockClientAttachmentRepository)
	engine := newApprovalEngine(approvalRepo, teamRepo, projectRepo, routeRepo)
	svc := newTestApprovalServiceWithEngine(engine, approvalRepo, nil, teamRepo, routeRepo, projectRepo, nil, routeplan.WAFConfig{})

	// Create a client attachment service and wire it in as the
	// client_attachment completer (Phase 2D Task 8).
	// newTestClientAttachmentServiceWithEngine registers the service as the
	// client_attachment completer on the engine, which is the only reason
	// this test needs it.
	_ = newTestClientAttachmentServiceWithEngine(engine,
		attachmentRepo, approvalRepo, nil, nil, routeRepo, nil, nil, nil)

	approvalID := uuid.New()
	stageID := uuid.New()
	projectID := uuid.New()
	submitterID := uuid.New()
	reviewerID := uuid.New()
	attachmentID := uuid.New()
	routeID := uuid.New()

	approval := &models.Approval{
		ID:          approvalID,
		ProjectID:   projectID,
		EntityType:  models.ApprovalEntityClientAttachment,
		EntityID:    attachmentID,
		Action:      models.ApprovalActionAttach,
		SubmittedBy: submitterID,
		Status:      models.ApprovalStatusPending,
		Stages: []models.ApprovalStage{
			{ID: stageID, StageOrder: 1, RequiredPermission: "client_attachment.approve", Status: models.ApprovalStatusPending},
		},
	}
	reviewer := &models.User{ID: reviewerID, Role: models.UserRoleOwner}

	approvalRepo.On("GetByID", approvalID).Return(approval, nil).Times(2)
	approvalRepo.On("UpdateStage", mock.AnythingOfType("*models.ApprovalStage")).Return(nil)
	approvalRepo.On("Update", mock.AnythingOfType("*models.Approval")).Return(nil)

	// OnApproved for client attachment
	attachment := &models.ClientRouteAttachment{ID: attachmentID, RouteID: routeID, Status: models.AttachmentStatusPendingAttach}
	attachmentRepo.On("GetByID", attachmentID).Return(attachment, nil)
	attachmentRepo.On("Update", mock.AnythingOfType("*models.ClientRouteAttachment")).Return(nil)
	route := &models.Route{ID: routeID, Status: models.RouteStatusActive}
	routeRepo.On("GetByID", routeID).Return(route, nil).Times(2)
	routeRepo.On("Update", mock.AnythingOfType("*models.Route")).Return(nil)

	result, err := svc.ApproveStage(approvalID, stageID, reviewer)

	require.NoError(t, err)
	assert.NotNil(t, result)
}

// ---------------------------------------------------------------------------
// RejectStage
// ---------------------------------------------------------------------------

func TestApprovalService_RejectStage_Success(t *testing.T) {
	approvalRepo := new(mocks.MockUnifiedApprovalRepository)
	teamRepo := new(mocks.MockTeamRepository)
	projectRepo := new(mocks.MockProjectRepository)
	routeRepo := new(mocks.MockRouteRepository)
	svc := newTestApprovalService(approvalRepo, nil, teamRepo, routeRepo, projectRepo, nil, routeplan.WAFConfig{})

	approvalID := uuid.New()
	stageID := uuid.New()
	projectID := uuid.New()
	entityID := uuid.New()
	submitterID := uuid.New()
	reviewerID := uuid.New()

	approval := &models.Approval{
		ID:          approvalID,
		ProjectID:   projectID,
		EntityType:  models.ApprovalEntityRoute,
		EntityID:    entityID,
		Action:      models.ApprovalActionCreate,
		SubmittedBy: submitterID,
		Status:      models.ApprovalStatusPending,
		Stages: []models.ApprovalStage{
			{ID: stageID, StageOrder: 1, RequiredPermission: "route.approve", Status: models.ApprovalStatusPending},
		},
	}
	reviewer := &models.User{ID: reviewerID, Role: models.UserRoleOwner}

	approvalRepo.On("GetByID", approvalID).Return(approval, nil).Times(2)
	approvalRepo.On("UpdateStage", mock.AnythingOfType("*models.ApprovalStage")).Return(nil)
	approvalRepo.On("Update", mock.AnythingOfType("*models.Approval")).Return(nil)
	// onApprovalRejected -> onRouteApprovalRejected
	routeRepo.On("GetByID", entityID).Return(&models.Route{ID: entityID, Status: models.RouteStatusPendingCreate}, nil)
	routeRepo.On("Update", mock.AnythingOfType("*models.Route")).Return(nil)

	result, err := svc.RejectStage(approvalID, stageID, reviewer, "not good")

	require.NoError(t, err)
	assert.NotNil(t, result)
}

func TestApprovalService_RejectStage_EmptyComment(t *testing.T) {
	svc := newTestApprovalService(nil, nil, nil, nil, nil, nil, routeplan.WAFConfig{})

	_, err := svc.RejectStage(uuid.New(), uuid.New(), &models.User{ID: uuid.New()}, "")

	require.Error(t, err)
	assert.Contains(t, err.Error(), "rejection comment is required")
}

func TestApprovalService_RejectStage_AlreadyRejected(t *testing.T) {
	approvalRepo := new(mocks.MockUnifiedApprovalRepository)
	svc := newTestApprovalService(approvalRepo, nil, nil, nil, nil, nil, routeplan.WAFConfig{})

	approvalID := uuid.New()
	approval := &models.Approval{
		ID:     approvalID,
		Status: models.ApprovalStatusRejected,
	}
	approvalRepo.On("GetByID", approvalID).Return(approval, nil)

	_, err := svc.RejectStage(approvalID, uuid.New(), &models.User{ID: uuid.New()}, "reason")

	require.Error(t, err)
	assert.Contains(t, err.Error(), "not pending")
}

// ---------------------------------------------------------------------------
// RejectStage - onApprovalRejected for client_attachment entity type
// ---------------------------------------------------------------------------

func TestApprovalService_RejectStage_ClientAttachment(t *testing.T) {
	approvalRepo := new(mocks.MockUnifiedApprovalRepository)
	teamRepo := new(mocks.MockTeamRepository)
	projectRepo := new(mocks.MockProjectRepository)
	attachmentRepo := new(mocks.MockClientAttachmentRepository)
	routeRepo := new(mocks.MockRouteRepository)
	engine := newApprovalEngine(approvalRepo, teamRepo, projectRepo, routeRepo)
	svc := newTestApprovalServiceWithEngine(engine, approvalRepo, nil, teamRepo, routeRepo, projectRepo, nil, routeplan.WAFConfig{})

	// newTestClientAttachmentServiceWithEngine registers the service as the
	// client_attachment completer on the engine, which is the only reason
	// this test needs it.
	_ = newTestClientAttachmentServiceWithEngine(engine,
		attachmentRepo, approvalRepo, nil, nil, nil, nil, nil, nil)

	approvalID := uuid.New()
	stageID := uuid.New()
	projectID := uuid.New()
	submitterID := uuid.New()
	reviewerID := uuid.New()
	attachmentID := uuid.New()

	approval := &models.Approval{
		ID:          approvalID,
		ProjectID:   projectID,
		EntityType:  models.ApprovalEntityClientAttachment,
		EntityID:    attachmentID,
		Action:      models.ApprovalActionAttach,
		SubmittedBy: submitterID,
		Status:      models.ApprovalStatusPending,
		Stages: []models.ApprovalStage{
			{ID: stageID, StageOrder: 1, RequiredPermission: "client_attachment.approve", Status: models.ApprovalStatusPending},
		},
	}
	reviewer := &models.User{ID: reviewerID, Role: models.UserRoleOwner}

	approvalRepo.On("GetByID", approvalID).Return(approval, nil).Times(2)
	approvalRepo.On("UpdateStage", mock.AnythingOfType("*models.ApprovalStage")).Return(nil)
	approvalRepo.On("Update", mock.AnythingOfType("*models.Approval")).Return(nil)

	// engine -> ClientAttachmentService.OnRejected
	attachment := &models.ClientRouteAttachment{ID: attachmentID, Status: models.AttachmentStatusPendingAttach}
	attachmentRepo.On("GetByID", attachmentID).Return(attachment, nil)
	attachmentRepo.On("Update", mock.AnythingOfType("*models.ClientRouteAttachment")).Return(nil)

	result, err := svc.RejectStage(approvalID, stageID, reviewer, "rejected for reason")

	require.NoError(t, err)
	assert.NotNil(t, result)
}

// ---------------------------------------------------------------------------
// onRouteApprovalRejected - update action restores active status
// ---------------------------------------------------------------------------

func TestApprovalService_RejectStage_Route_UpdateAction(t *testing.T) {
	approvalRepo := new(mocks.MockUnifiedApprovalRepository)
	teamRepo := new(mocks.MockTeamRepository)
	projectRepo := new(mocks.MockProjectRepository)
	routeRepo := new(mocks.MockRouteRepository)
	svc := newTestApprovalService(approvalRepo, nil, teamRepo, routeRepo, projectRepo, nil, routeplan.WAFConfig{})

	approvalID := uuid.New()
	stageID := uuid.New()
	projectID := uuid.New()
	entityID := uuid.New()
	submitterID := uuid.New()
	reviewerID := uuid.New()

	approval := &models.Approval{
		ID:          approvalID,
		ProjectID:   projectID,
		EntityType:  models.ApprovalEntityRoute,
		EntityID:    entityID,
		Action:      models.ApprovalActionUpdate,
		SubmittedBy: submitterID,
		Status:      models.ApprovalStatusPending,
		Stages: []models.ApprovalStage{
			{ID: stageID, StageOrder: 1, RequiredPermission: "route.approve", Status: models.ApprovalStatusPending},
		},
	}
	reviewer := &models.User{ID: reviewerID, Role: models.UserRoleOwner}

	approvalRepo.On("GetByID", approvalID).Return(approval, nil).Times(2)
	approvalRepo.On("UpdateStage", mock.AnythingOfType("*models.ApprovalStage")).Return(nil)
	approvalRepo.On("Update", mock.AnythingOfType("*models.Approval")).Return(nil)
	// PHASE 2E TASK 11. This fixture used to start the route at PENDING_DEPLOY,
	// and that is precisely the hazard the per-site key was introduced to close
	// -- see TestApprovalService_RejectStage_Route_PendingDeployRouteIsRejected
	// below. The route a rejected update approval reverts is the one Update
	// left at pending_update. Assertion unchanged.
	routeRepo.On("GetByID", entityID).Return(&models.Route{ID: entityID, Status: models.RouteStatusPendingUpdate}, nil)
	routeRepo.On("Update", mock.MatchedBy(func(r *models.Route) bool {
		return r.Status == models.RouteStatusActive
	})).Return(nil)

	result, err := svc.RejectStage(approvalID, stageID, reviewer, "reverting")

	require.NoError(t, err)
	assert.NotNil(t, result)
}

// PHASE 2E TASK 11 (ruling R12), the regression this task exists to prevent,
// driven through the real RejectStage -> engine -> RouteService.OnRejected
// path rather than against the state machine directly.
//
// A route whose update approval is in flight can be moved to pending_deploy
// underneath it -- an attach or detach on the approvals-disabled fast path
// does exactly that, and reads route.Status nowhere. Rejecting the approval
// then used to write ACTIVE over that pending_deploy, because
// pending_deploy -> active is legal at SiteDeploy and the table had no site
// dimension. The queued redeploy was silently discarded: the route read as
// live while the change it still needed had never been pushed.
//
// Per-site keying rejects it. The rejection propagates (internal/approval
// traversal.go DIVERGENCE 5), so the caller sees the error rather than a
// false success, and the route is left untouched for an operator to resolve.
func TestApprovalService_RejectStage_Route_PendingDeployRouteIsRejected(t *testing.T) {
	approvalRepo := new(mocks.MockUnifiedApprovalRepository)
	teamRepo := new(mocks.MockTeamRepository)
	projectRepo := new(mocks.MockProjectRepository)
	routeRepo := new(mocks.MockRouteRepository)
	svc := newTestApprovalService(approvalRepo, nil, teamRepo, routeRepo, projectRepo, nil, routeplan.WAFConfig{})

	approvalID := uuid.New()
	stageID := uuid.New()
	entityID := uuid.New()

	approval := &models.Approval{
		ID:          approvalID,
		ProjectID:   uuid.New(),
		EntityType:  models.ApprovalEntityRoute,
		EntityID:    entityID,
		Action:      models.ApprovalActionUpdate,
		SubmittedBy: uuid.New(),
		Status:      models.ApprovalStatusPending,
		Stages: []models.ApprovalStage{
			{ID: stageID, StageOrder: 1, RequiredPermission: "route.approve", Status: models.ApprovalStatusPending},
		},
	}
	reviewer := &models.User{ID: uuid.New(), Role: models.UserRoleOwner}

	approvalRepo.On("GetByID", approvalID).Return(approval, nil).Times(2)
	approvalRepo.On("UpdateStage", mock.AnythingOfType("*models.ApprovalStage")).Return(nil)
	approvalRepo.On("Update", mock.AnythingOfType("*models.Approval")).Return(nil)

	route := &models.Route{ID: entityID, Status: models.RouteStatusPendingDeploy}
	routeRepo.On("GetByID", entityID).Return(route, nil)

	_, err := svc.RejectStage(approvalID, stageID, reviewer, "reverting")

	require.Error(t, err)
	assert.Contains(t, err.Error(), "SiteApprovalRejected")
	assert.Equal(t, models.RouteStatusPendingDeploy, route.Status,
		"the queued redeploy must survive: the route must not be flipped to active")
	routeRepo.AssertNotCalled(t, "Update", mock.Anything)
}

// ---------------------------------------------------------------------------
// onRouteApprovalComplete - update action sets pending_deploy
// ---------------------------------------------------------------------------

func TestApprovalService_ApproveStage_Route_UpdateAction(t *testing.T) {
	approvalRepo := new(mocks.MockUnifiedApprovalRepository)
	teamRepo := new(mocks.MockTeamRepository)
	projectRepo := new(mocks.MockProjectRepository)
	routeRepo := new(mocks.MockRouteRepository)
	svc := newTestApprovalService(approvalRepo, nil, teamRepo, routeRepo, projectRepo, nil, routeplan.WAFConfig{})

	approvalID := uuid.New()
	stageID := uuid.New()
	projectID := uuid.New()
	entityID := uuid.New()
	submitterID := uuid.New()
	reviewerID := uuid.New()

	routeConfig := models.RouteConfig{
		Matches: []models.RouteMatch{{Path: &models.PathMatch{Value: "/updated"}}},
	}
	snapshot := models.RouteApprovalSnapshot{RouteConfig: &routeConfig}
	snapshotJSON, _ := json.Marshal(snapshot)

	approval := &models.Approval{
		ID:             approvalID,
		ProjectID:      projectID,
		EntityType:     models.ApprovalEntityRoute,
		EntityID:       entityID,
		Action:         models.ApprovalActionUpdate,
		ConfigSnapshot: snapshotJSON,
		SubmittedBy:    submitterID,
		Status:         models.ApprovalStatusPending,
		Stages: []models.ApprovalStage{
			{ID: stageID, StageOrder: 1, RequiredPermission: "route.approve", Status: models.ApprovalStatusPending},
		},
	}
	reviewer := &models.User{ID: reviewerID, Role: models.UserRoleOwner}

	approvalRepo.On("GetByID", approvalID).Return(approval, nil).Times(2)
	approvalRepo.On("UpdateStage", mock.AnythingOfType("*models.ApprovalStage")).Return(nil)
	approvalRepo.On("Update", mock.AnythingOfType("*models.Approval")).Return(nil)
	// PHASE 2E TASK 11. This fixture used to start the route at ACTIVE, which
	// no route carrying an in-flight UPDATE approval can be: RouteService.Update
	// persists pending_update BEFORE calling approvals.Submit, and nothing moves
	// it back while that approval is pending (Update/Delete refuse, the cascade
	// skips non-active routes, Deploy needs approved/pending_deploy). Under the
	// old global (from, to) key active -> pending_deploy was legal because the
	// attach and cascade sites produce it, so the fictional status went
	// unnoticed. Per-site keying rejects it at SiteApprovalApproved. The
	// assertion below is unchanged; only the starting status was corrected to a
	// reachable one.
	routeRepo.On("GetByID", entityID).Return(&models.Route{ID: entityID, Status: models.RouteStatusPendingUpdate}, nil)
	routeRepo.On("Update", mock.MatchedBy(func(r *models.Route) bool {
		return r.Status == models.RouteStatusPendingDeploy
	})).Return(nil)

	result, err := svc.ApproveStage(approvalID, stageID, reviewer)

	require.NoError(t, err)
	assert.NotNil(t, result)
}

// ---------------------------------------------------------------------------
// onRouteApprovalComplete - delete action sets pending_deploy
// ---------------------------------------------------------------------------

func TestApprovalService_ApproveStage_Route_DeleteAction(t *testing.T) {
	approvalRepo := new(mocks.MockUnifiedApprovalRepository)
	teamRepo := new(mocks.MockTeamRepository)
	projectRepo := new(mocks.MockProjectRepository)
	routeRepo := new(mocks.MockRouteRepository)
	svc := newTestApprovalService(approvalRepo, nil, teamRepo, routeRepo, projectRepo, nil, routeplan.WAFConfig{})

	approvalID := uuid.New()
	stageID := uuid.New()
	projectID := uuid.New()
	entityID := uuid.New()
	submitterID := uuid.New()
	reviewerID := uuid.New()

	approval := &models.Approval{
		ID:          approvalID,
		ProjectID:   projectID,
		EntityType:  models.ApprovalEntityRoute,
		EntityID:    entityID,
		Action:      models.ApprovalActionDelete,
		SubmittedBy: submitterID,
		Status:      models.ApprovalStatusPending,
		Stages: []models.ApprovalStage{
			{ID: stageID, StageOrder: 1, RequiredPermission: "route.approve", Status: models.ApprovalStatusPending},
		},
	}
	reviewer := &models.User{ID: reviewerID, Role: models.UserRoleOwner}

	approvalRepo.On("GetByID", approvalID).Return(approval, nil).Times(2)
	approvalRepo.On("UpdateStage", mock.AnythingOfType("*models.ApprovalStage")).Return(nil)
	approvalRepo.On("Update", mock.AnythingOfType("*models.Approval")).Return(nil)
	// Same correction as the update case above, one action across: Delete
	// persists pending_delete before submitting the approval this test
	// completes, so active was never a status this callback could observe.
	routeRepo.On("GetByID", entityID).Return(&models.Route{ID: entityID, Status: models.RouteStatusPendingDelete}, nil)
	routeRepo.On("Update", mock.MatchedBy(func(r *models.Route) bool {
		return r.Status == models.RouteStatusPendingDeploy
	})).Return(nil)

	result, err := svc.ApproveStage(approvalID, stageID, reviewer)

	require.NoError(t, err)
	assert.NotNil(t, result)
}

// ---------------------------------------------------------------------------
// CancelApproval
// ---------------------------------------------------------------------------

func TestApprovalService_CancelApproval_Success_BySubmitter(t *testing.T) {
	approvalRepo := new(mocks.MockUnifiedApprovalRepository)
	routeRepo := new(mocks.MockRouteRepository)
	projectRepo := new(mocks.MockProjectRepository)
	svc := newTestApprovalService(approvalRepo, nil, nil, routeRepo, projectRepo, nil, routeplan.WAFConfig{})

	approvalID := uuid.New()
	userID := uuid.New()
	entityID := uuid.New()
	projectID := uuid.New()

	approval := &models.Approval{
		ID:          approvalID,
		ProjectID:   projectID,
		EntityType:  models.ApprovalEntityRoute,
		EntityID:    entityID,
		Action:      models.ApprovalActionCreate,
		SubmittedBy: userID,
		Status:      models.ApprovalStatusPending,
	}
	user := &models.User{ID: userID, Role: models.UserRoleUser}

	approvalRepo.On("GetByID", approvalID).Return(approval, nil).Times(2)
	projectRepo.On("IsAdmin", projectID, userID).Return(false, nil)
	approvalRepo.On("Update", mock.AnythingOfType("*models.Approval")).Return(nil)
	// onApprovalCancelled -> onRouteApprovalCancelled (create -> delete route)
	routeRepo.On("Delete", entityID).Return(nil)

	result, err := svc.CancelApproval(approvalID, user)

	require.NoError(t, err)
	assert.NotNil(t, result)
}

func TestApprovalService_CancelApproval_NotPending(t *testing.T) {
	approvalRepo := new(mocks.MockUnifiedApprovalRepository)
	svc := newTestApprovalService(approvalRepo, nil, nil, nil, nil, nil, routeplan.WAFConfig{})

	approvalID := uuid.New()
	approval := &models.Approval{
		ID:     approvalID,
		Status: models.ApprovalStatusRejected,
	}
	approvalRepo.On("GetByID", approvalID).Return(approval, nil)

	_, err := svc.CancelApproval(approvalID, &models.User{ID: uuid.New()})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "cannot be cancelled")
}

func TestApprovalService_CancelApproval_NoPermission(t *testing.T) {
	approvalRepo := new(mocks.MockUnifiedApprovalRepository)
	projectRepo := new(mocks.MockProjectRepository)
	teamRepo := new(mocks.MockTeamRepository)
	routeRepo := new(mocks.MockRouteRepository)
	svc := newTestApprovalService(approvalRepo, nil, teamRepo, routeRepo, projectRepo, nil, routeplan.WAFConfig{})

	approvalID := uuid.New()
	submitterID := uuid.New()
	otherUserID := uuid.New()
	projectID := uuid.New()
	entityID := uuid.New()
	teamID := uuid.New()

	approval := &models.Approval{
		ID:          approvalID,
		ProjectID:   projectID,
		EntityType:  models.ApprovalEntityRoute,
		EntityID:    entityID,
		SubmittedBy: submitterID,
		Status:      models.ApprovalStatusPending,
	}
	user := &models.User{ID: otherUserID, Role: models.UserRoleUser}

	approvalRepo.On("GetByID", approvalID).Return(approval, nil)
	projectRepo.On("IsAdmin", projectID, otherUserID).Return(false, nil)
	routeRepo.On("GetByID", entityID).Return(&models.Route{ID: entityID, TeamID: teamID}, nil)
	teamRepo.On("IsMember", teamID, otherUserID).Return(false, nil)

	_, err := svc.CancelApproval(approvalID, user)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "do not have permission")
}

// ---------------------------------------------------------------------------
// CancelApproval - onApprovalCancelled for update action (revert to active)
// ---------------------------------------------------------------------------

func TestApprovalService_CancelApproval_UpdateAction_RevertsToActive(t *testing.T) {
	approvalRepo := new(mocks.MockUnifiedApprovalRepository)
	routeRepo := new(mocks.MockRouteRepository)
	projectRepo := new(mocks.MockProjectRepository)
	svc := newTestApprovalService(approvalRepo, nil, nil, routeRepo, projectRepo, nil, routeplan.WAFConfig{})

	approvalID := uuid.New()
	userID := uuid.New()
	entityID := uuid.New()
	projectID := uuid.New()

	approval := &models.Approval{
		ID:          approvalID,
		ProjectID:   projectID,
		EntityType:  models.ApprovalEntityRoute,
		EntityID:    entityID,
		Action:      models.ApprovalActionUpdate,
		SubmittedBy: userID,
		Status:      models.ApprovalStatusPending,
	}
	user := &models.User{ID: userID, Role: models.UserRoleUser}

	approvalRepo.On("GetByID", approvalID).Return(approval, nil).Times(2)
	projectRepo.On("IsAdmin", projectID, userID).Return(false, nil)
	approvalRepo.On("Update", mock.AnythingOfType("*models.Approval")).Return(nil)
	// PHASE 2E TASK 11: same correction as RejectStage above. A cancelled
	// update approval reverts the route Update left at pending_update; taking a
	// pending_deploy route to active here would discard a queued redeploy and
	// is now rejected.
	routeRepo.On("GetByID", entityID).Return(&models.Route{ID: entityID, Status: models.RouteStatusPendingUpdate}, nil)
	routeRepo.On("Update", mock.MatchedBy(func(r *models.Route) bool {
		return r.Status == models.RouteStatusActive
	})).Return(nil)

	result, err := svc.CancelApproval(approvalID, user)

	require.NoError(t, err)
	assert.NotNil(t, result)
}

// ---------------------------------------------------------------------------
// CancelApproval - onApprovalCancelled for client_attachment entity type
// ---------------------------------------------------------------------------

func TestApprovalService_CancelApproval_ClientAttachment(t *testing.T) {
	approvalRepo := new(mocks.MockUnifiedApprovalRepository)
	projectRepo := new(mocks.MockProjectRepository)
	attachmentRepo := new(mocks.MockClientAttachmentRepository)
	engine := newApprovalEngine(approvalRepo, nil, projectRepo, nil)
	svc := newTestApprovalServiceWithEngine(engine, approvalRepo, nil, nil, nil, projectRepo, nil, routeplan.WAFConfig{})

	// newTestClientAttachmentServiceWithEngine registers the service as the
	// client_attachment completer on the engine, which is the only reason
	// this test needs it.
	_ = newTestClientAttachmentServiceWithEngine(engine,
		attachmentRepo, approvalRepo, nil, nil, nil, nil, nil, nil)

	approvalID := uuid.New()
	userID := uuid.New()
	attachmentID := uuid.New()
	projectID := uuid.New()

	approval := &models.Approval{
		ID:          approvalID,
		ProjectID:   projectID,
		EntityType:  models.ApprovalEntityClientAttachment,
		EntityID:    attachmentID,
		Action:      models.ApprovalActionAttach,
		SubmittedBy: userID,
		Status:      models.ApprovalStatusPending,
	}
	user := &models.User{ID: userID, Role: models.UserRoleUser}

	approvalRepo.On("GetByID", approvalID).Return(approval, nil).Times(2)
	projectRepo.On("IsAdmin", projectID, userID).Return(false, nil)
	approvalRepo.On("Update", mock.AnythingOfType("*models.Approval")).Return(nil)

	// engine -> ClientAttachmentService.OnCancelled, which is OnRejected
	attachment := &models.ClientRouteAttachment{ID: attachmentID, Status: models.AttachmentStatusPendingAttach}
	attachmentRepo.On("GetByID", attachmentID).Return(attachment, nil)
	attachmentRepo.On("Update", mock.AnythingOfType("*models.ClientRouteAttachment")).Return(nil)

	result, err := svc.CancelApproval(approvalID, user)

	require.NoError(t, err)
	assert.NotNil(t, result)
}

// ---------------------------------------------------------------------------
// GetDiff
// ---------------------------------------------------------------------------

func TestApprovalService_GetDiff_CreateAction(t *testing.T) {
	approvalRepo := new(mocks.MockUnifiedApprovalRepository)
	routeRepo := new(mocks.MockRouteRepository)
	domainRepo := new(mocks.MockDomainRepository)
	svc := newTestApprovalService(approvalRepo, nil, nil, routeRepo, nil, domainRepo, routeplan.WAFConfig{})

	approvalID := uuid.New()
	entityID := uuid.New()
	domainID := uuid.New()
	projectID := uuid.New()

	routeConfig := models.RouteConfig{
		Matches: []models.RouteMatch{{Path: &models.PathMatch{Value: "/test"}}},
	}
	snapshot := models.RouteApprovalSnapshot{RouteConfig: &routeConfig}
	snapshotJSON, _ := json.Marshal(snapshot)

	approval := &models.Approval{
		ID:             approvalID,
		EntityType:     models.ApprovalEntityRoute,
		EntityID:       entityID,
		Action:         models.ApprovalActionCreate,
		ConfigSnapshot: snapshotJSON,
		Status:         models.ApprovalStatusPending,
	}

	route := &models.Route{
		ID:           entityID,
		DomainID:     &domainID,
		Name:         "test-route",
		K8sRouteName: "test-route",
	}

	domain := &models.Domain{
		ID:        domainID,
		ProjectID: projectID,
		Hostname:  "example.com",
		Namespace: "fastgateway-system",
	}

	approvalRepo.On("GetByID", approvalID).Return(approval, nil)
	routeRepo.On("GetByID", entityID).Return(route, nil)
	domainRepo.On("GetByID", domainID).Return(domain, nil)

	result, err := svc.GetDiff(approvalID)

	require.NoError(t, err)
	assert.Equal(t, "create", result.Action)
	assert.NotEmpty(t, result.ProposedYAML)
	assert.Empty(t, result.CurrentYAML)
}

func TestApprovalService_GetDiff_UpdateAction(t *testing.T) {
	approvalRepo := new(mocks.MockUnifiedApprovalRepository)
	routeRepo := new(mocks.MockRouteRepository)
	domainRepo := new(mocks.MockDomainRepository)
	svc := newTestApprovalService(approvalRepo, nil, nil, routeRepo, nil, domainRepo, routeplan.WAFConfig{})

	approvalID := uuid.New()
	entityID := uuid.New()
	domainID := uuid.New()
	projectID := uuid.New()

	currentConfig := models.RouteConfig{
		Matches: []models.RouteMatch{{Path: &models.PathMatch{Value: "/old"}}},
	}
	proposedConfig := models.RouteConfig{
		Matches: []models.RouteMatch{{Path: &models.PathMatch{Value: "/new"}}},
	}
	previousSnapshot := models.RouteApprovalSnapshot{RouteConfig: &currentConfig}
	proposedSnapshot := models.RouteApprovalSnapshot{RouteConfig: &proposedConfig}
	previousJSON, _ := json.Marshal(previousSnapshot)
	proposedJSON, _ := json.Marshal(proposedSnapshot)

	approval := &models.Approval{
		ID:             approvalID,
		EntityType:     models.ApprovalEntityRoute,
		EntityID:       entityID,
		Action:         models.ApprovalActionUpdate,
		ConfigSnapshot: proposedJSON,
		PreviousConfig: previousJSON,
		Status:         models.ApprovalStatusPending,
	}

	route := &models.Route{
		ID:           entityID,
		DomainID:     &domainID,
		Name:         "test-route",
		K8sRouteName: "test-route",
	}

	domain := &models.Domain{
		ID:        domainID,
		ProjectID: projectID,
		Hostname:  "example.com",
		Namespace: "fastgateway-system",
	}

	approvalRepo.On("GetByID", approvalID).Return(approval, nil)
	routeRepo.On("GetByID", entityID).Return(route, nil)
	domainRepo.On("GetByID", domainID).Return(domain, nil)

	result, err := svc.GetDiff(approvalID)

	require.NoError(t, err)
	assert.Equal(t, "update", result.Action)
	assert.NotEmpty(t, result.CurrentYAML)
	assert.NotEmpty(t, result.ProposedYAML)
}

func TestApprovalService_GetDiff_NonRouteEntity(t *testing.T) {
	approvalRepo := new(mocks.MockUnifiedApprovalRepository)
	svc := newTestApprovalService(approvalRepo, nil, nil, nil, nil, nil, routeplan.WAFConfig{})

	approvalID := uuid.New()
	approval := &models.Approval{
		ID:         approvalID,
		EntityType: models.ApprovalEntityClientAttachment,
		Status:     models.ApprovalStatusPending,
	}
	approvalRepo.On("GetByID", approvalID).Return(approval, nil)

	_, err := svc.GetDiff(approvalID)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "only available for route approvals")
}

func TestApprovalService_GetDiff_DeleteAction(t *testing.T) {
	approvalRepo := new(mocks.MockUnifiedApprovalRepository)
	routeRepo := new(mocks.MockRouteRepository)
	domainRepo := new(mocks.MockDomainRepository)
	svc := newTestApprovalService(approvalRepo, nil, nil, routeRepo, nil, domainRepo, routeplan.WAFConfig{})

	approvalID := uuid.New()
	entityID := uuid.New()
	domainID := uuid.New()
	projectID := uuid.New()

	approval := &models.Approval{
		ID:         approvalID,
		EntityType: models.ApprovalEntityRoute,
		EntityID:   entityID,
		Action:     models.ApprovalActionDelete,
		Status:     models.ApprovalStatusPending,
	}

	route := &models.Route{
		ID:           entityID,
		DomainID:     &domainID,
		Name:         "test-route",
		K8sRouteName: "test-route",
	}

	domain := &models.Domain{
		ID:        domainID,
		ProjectID: projectID,
		Hostname:  "example.com",
		Namespace: "fastgateway-system",
	}

	approvalRepo.On("GetByID", approvalID).Return(approval, nil)
	routeRepo.On("GetByID", entityID).Return(route, nil)
	domainRepo.On("GetByID", domainID).Return(domain, nil)

	result, err := svc.GetDiff(approvalID)

	require.NoError(t, err)
	assert.Equal(t, "delete", result.Action)
	assert.NotEmpty(t, result.CurrentYAML)
	assert.Empty(t, result.ProposedYAML)
}

// ---------------------------------------------------------------------------
// UpdateAIReview
// ---------------------------------------------------------------------------

func TestApprovalService_UpdateAIReview_Success(t *testing.T) {
	approvalRepo := new(mocks.MockUnifiedApprovalRepository)
	svc := newTestApprovalService(approvalRepo, nil, nil, nil, nil, nil, routeplan.WAFConfig{})

	approvalID := uuid.New()
	aiReview := json.RawMessage(`{"summary":"looks good"}`)
	approval := &models.Approval{
		ID:       approvalID,
		AIReview: aiReview,
	}

	approvalRepo.On("SetAIReview", approvalID, aiReview).Return(nil)

	err := svc.UpdateAIReview(approval)

	require.NoError(t, err)
	approvalRepo.AssertExpectations(t)
}

func TestApprovalService_UpdateAIReview_Error(t *testing.T) {
	approvalRepo := new(mocks.MockUnifiedApprovalRepository)
	svc := newTestApprovalService(approvalRepo, nil, nil, nil, nil, nil, routeplan.WAFConfig{})

	approvalID := uuid.New()
	approval := &models.Approval{ID: approvalID}

	approvalRepo.On("SetAIReview", approvalID, json.RawMessage(nil)).Return(errors.New("db error"))

	err := svc.UpdateAIReview(approval)

	require.Error(t, err)
}

// ---------------------------------------------------------------------------
// NewApprovalService
// ---------------------------------------------------------------------------

func fullApprovalServiceDeps() services.ApprovalServiceDeps {
	return services.ApprovalServiceDeps{
		ApprovalRepo:             new(mocks.MockUnifiedApprovalRepository),
		PolicyRepo:               new(mocks.MockApprovalPolicyRepository),
		RouteRepo:                new(mocks.MockRouteRepository),
		DomainRepo:               new(mocks.MockDomainRepository),
		BackendTrafficPolicyRepo: new(mocks.MockBackendTrafficPolicyRepository),
		Approvals:                newApprovalEngine(nil, nil, nil, nil),
		Streams:                  new(mocks.MockApprovalStreamReader),
		L4Manifests:              new(mocks.MockL4ManifestRenderer),
	}
}

func TestNewApprovalService_RequiresEveryDependency(t *testing.T) {
	require.NotPanics(t, func() { services.NewApprovalService(fullApprovalServiceDeps()) })

	cases := map[string]func(*services.ApprovalServiceDeps){
		"ApprovalRepo":             func(d *services.ApprovalServiceDeps) { d.ApprovalRepo = nil },
		"PolicyRepo":               func(d *services.ApprovalServiceDeps) { d.PolicyRepo = nil },
		"RouteRepo":                func(d *services.ApprovalServiceDeps) { d.RouteRepo = nil },
		"DomainRepo":               func(d *services.ApprovalServiceDeps) { d.DomainRepo = nil },
		"BackendTrafficPolicyRepo": func(d *services.ApprovalServiceDeps) { d.BackendTrafficPolicyRepo = nil },
		"Approvals":                func(d *services.ApprovalServiceDeps) { d.Approvals = nil },
		"Streams":                  func(d *services.ApprovalServiceDeps) { d.Streams = nil },
		"L4Manifests":              func(d *services.ApprovalServiceDeps) { d.L4Manifests = nil },
	}
	for name, breakIt := range cases {
		t.Run("nil "+name, func(t *testing.T) {
			d := fullApprovalServiceDeps()
			breakIt(&d)
			assert.PanicsWithValue(t,
				"services.NewApprovalService: missing required dependency: "+name,
				func() { services.NewApprovalService(d) })
		})
	}
}
