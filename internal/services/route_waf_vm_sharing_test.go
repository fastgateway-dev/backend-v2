package services_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/fastgateway-dev/backend-v2/internal/capabilities"
	"github.com/fastgateway-dev/backend-v2/internal/mocks"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/routeplan"
	"github.com/fastgateway-dev/backend-v2/internal/services"
)

// stubWasmVMSharing is a cluster whose only 1.10 capability is VM sharing.
type stubWasmVMSharing struct{}

func (stubWasmVMSharing) Has(_ context.Context, _ uuid.UUID, name string) bool {
	return name == capabilities.CapWasmVMSharing
}

func wafWithSharedVM() *routeplan.WafPolicyInput {
	return &routeplan.WafPolicyInput{Mode: "block", VMSharingScope: models.WasmVMSharingNamespace}
}

// snapshotWAF returns the WAF policy the approver is shown.
func snapshotWAF(t *testing.T, approval *models.Approval) *models.WafPolicyConfig {
	t.Helper()
	require.NotNil(t, approval)
	var snapshot models.RouteApprovalSnapshot
	require.NoError(t, json.Unmarshal(approval.ConfigSnapshot, &snapshot))
	require.NotNil(t, snapshot.WafPolicy)
	return snapshot.WafPolicy
}

func TestRouteService_Create_KeepsWAFVMSharingScope(t *testing.T) {
	wafRepo := new(mocks.MockWafPolicyRepository)
	svc, routeRepo, approvalRepo, policyRepo, domainRepo, teamRepo := newTestRouteServiceWith(func(d *services.RouteServiceDeps) {
		d.Capabilities = stubWasmVMSharing{}
		d.WafPolicyRepo = wafRepo
	})
	domainID, projectID, teamID := uuid.New(), uuid.New(), uuid.New()
	routeRepo.On("ExistsByName", domainID, "user-api").Return(false, nil)
	domainRepo.On("GetByID", domainID).Return(&models.Domain{ID: domainID, ProjectID: projectID}, nil)
	teamRepo.On("GetByID", teamID).Return(&models.Team{ID: teamID}, nil)
	routeRepo.On("ListByDomainID", domainID, 1, 10000, (*uuid.UUID)(nil), "", "", "", map[string]string(nil)).
		Return([]models.Route{}, int64(0), nil)
	routeRepo.On("Create", mock.Anything).Return(nil)
	policyRepo.On("GetByProjectAndEntity", projectID, "route", mock.Anything).Return(nil, models.ErrPolicyNotFound).Maybe()
	var approval *models.Approval
	approvalRepo.On("Create", mock.Anything).Run(func(args mock.Arguments) {
		approval = args.Get(0).(*models.Approval)
	}).Return(nil)
	var saved *models.WafPolicy
	wafRepo.On("Create", mock.Anything).Run(func(args mock.Arguments) {
		saved = args.Get(0).(*models.WafPolicy)
	}).Return(nil)

	_, err := svc.Create(domainID, &services.CreateRouteInput{
		Name: "user-api", TeamID: teamID, Config: makeBasicHTTPRouteConfig(), WafPolicy: wafWithSharedVM(),
	}, uuid.New())

	require.NoError(t, err)
	assert.Equal(t, models.WasmVMSharingNamespace, snapshotWAF(t, approval).VMSharingScope)
	assert.Equal(t, models.WafFailOpen, snapshotWAF(t, approval).FailStrategy, "a new WAF fails open")
	require.NotNil(t, saved)
	assert.Equal(t, models.WasmVMSharingNamespace, saved.Config.VMSharingScope)
	assert.Equal(t, models.WafFailOpen, saved.Config.FailStrategy, "a new WAF fails open")
}

func TestRouteService_Update_KeepsWAFVMSharingScope(t *testing.T) {
	wafRepo := new(mocks.MockWafPolicyRepository)
	svc, routeRepo, approvalRepo, policyRepo, domainRepo, _ := newTestRouteServiceWith(func(d *services.RouteServiceDeps) {
		d.Capabilities = stubWasmVMSharing{}
		d.WafPolicyRepo = wafRepo
	})
	routeID, domainID, projectID := uuid.New(), uuid.New(), uuid.New()
	routeRepo.On("GetByID", routeID).Return(&models.Route{
		ID: routeID, DomainID: &domainID, Name: "user-api",
		Status: models.RouteStatusActive, SecurityMode: models.SecurityModeGeneral,
		Config: makeBasicHTTPRouteConfig(),
	}, nil)
	domainRepo.On("GetByID", domainID).Return(&models.Domain{ID: domainID, ProjectID: projectID}, nil)
	routeRepo.On("ListByDomainID", domainID, 1, 10000, (*uuid.UUID)(nil), "", "", "", map[string]string(nil)).
		Return([]models.Route{}, int64(0), nil)
	approvalRepo.On("GetPendingByEntityID", models.ApprovalEntityRoute, routeID).Return(nil, errors.New("not found"))
	routeRepo.On("Update", mock.Anything).Return(nil)
	policyRepo.On("GetByProjectAndEntity", projectID, "route", mock.Anything).Return(nil, models.ErrPolicyNotFound).Maybe()
	var approval *models.Approval
	approvalRepo.On("Create", mock.Anything).Run(func(args mock.Arguments) {
		approval = args.Get(0).(*models.Approval)
	}).Return(nil)
	wafRepo.On("GetByRouteID", routeID).Return(nil, gorm.ErrRecordNotFound)
	var saved *models.WafPolicy
	wafRepo.On("Upsert", mock.Anything).Run(func(args mock.Arguments) {
		saved = args.Get(0).(*models.WafPolicy)
	}).Return(nil)

	_, err := svc.Update(routeID, &services.UpdateRouteInput{
		Config: makeBasicHTTPRouteConfig(), WafPolicy: wafWithSharedVM(),
	}, uuid.New())

	require.NoError(t, err)
	assert.Equal(t, models.WasmVMSharingNamespace, snapshotWAF(t, approval).VMSharingScope)
	assert.Equal(t, models.WafFailOpen, snapshotWAF(t, approval).FailStrategy, "a new WAF fails open")
	require.NotNil(t, saved)
	assert.Equal(t, models.WasmVMSharingNamespace, saved.Config.VMSharingScope)
	assert.Equal(t, models.WafFailOpen, saved.Config.FailStrategy, "a new WAF fails open")
}

func TestRouteService_Create_WAFVMSharingGated(t *testing.T) {
	svc, routeRepo, _, _, domainRepo, teamRepo := newTestRouteServiceWith(func(d *services.RouteServiceDeps) {
		d.Capabilities = stubStrictEG110(false)
	})
	domainID, teamID := uuid.New(), uuid.New()
	routeRepo.On("ExistsByName", domainID, "user-api").Return(false, nil)
	domainRepo.On("GetByID", domainID).Return(&models.Domain{ID: domainID, ProjectID: uuid.New()}, nil)
	teamRepo.On("GetByID", teamID).Return(&models.Team{ID: teamID}, nil)

	_, err := svc.Create(domainID, &services.CreateRouteInput{
		Name: "user-api", TeamID: teamID, Config: makeBasicHTTPRouteConfig(), WafPolicy: wafWithSharedVM(),
	}, uuid.New())

	require.ErrorIs(t, err, services.ErrNeedsEnvoyGateway110)
	routeRepo.AssertNotCalled(t, "Create", mock.Anything)
}

func TestRouteService_Update_WAFVMSharingGated(t *testing.T) {
	svc, routeRepo, _, _, domainRepo, _ := newTestRouteServiceWith(func(d *services.RouteServiceDeps) {
		d.Capabilities = stubStrictEG110(false)
	})
	routeID, domainID := uuid.New(), uuid.New()
	routeRepo.On("GetByID", routeID).Return(&models.Route{
		ID: routeID, DomainID: &domainID, Name: "user-api",
		Status: models.RouteStatusActive, SecurityMode: models.SecurityModeGeneral,
		Config: makeBasicHTTPRouteConfig(),
	}, nil)
	domainRepo.On("GetByID", domainID).Return(&models.Domain{ID: domainID, ProjectID: uuid.New()}, nil)
	routeRepo.On("ListByDomainID", domainID, 1, 10000, (*uuid.UUID)(nil), "", "", "", map[string]string(nil)).
		Return([]models.Route{}, int64(0), nil).Maybe()

	_, err := svc.Update(routeID, &services.UpdateRouteInput{
		Config: makeBasicHTTPRouteConfig(), WafPolicy: wafWithSharedVM(),
	}, uuid.New())

	require.ErrorIs(t, err, services.ErrNeedsEnvoyGateway110)
	routeRepo.AssertNotCalled(t, "Update", mock.Anything)
}
