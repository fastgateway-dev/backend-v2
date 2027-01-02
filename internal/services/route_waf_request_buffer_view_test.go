package services_test

import (
	"encoding/json"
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

// An approver sees the request buffer that a deploy will add or remove.
func TestApprovalService_GetDiff_WAFRequestBuffer(t *testing.T) {
	on := true
	routeConfig := models.RouteConfig{Matches: []models.RouteMatch{{Path: &models.PathMatch{Value: "/"}}}}
	with, err := json.Marshal(models.RouteApprovalSnapshot{RouteConfig: &routeConfig, WafPolicy: &models.WafPolicyConfig{Mode: "block", InspectRequestBody: &on}})
	require.NoError(t, err)
	without, err := json.Marshal(models.RouteApprovalSnapshot{RouteConfig: &routeConfig, WafPolicy: &models.WafPolicyConfig{Mode: "block"}})
	require.NoError(t, err)

	diff := func(action models.ApprovalAction, proposed, previous json.RawMessage, domainErr error) (*services.ApprovalDiffResult, error) {
		approvalRepo := new(mocks.MockUnifiedApprovalRepository)
		routeRepo := new(mocks.MockRouteRepository)
		domainRepo := new(mocks.MockDomainRepository)
		btpRepo := new(mocks.MockBackendTrafficPolicyRepository)
		deps := fullApprovalServiceDeps()
		deps.ApprovalRepo, deps.RouteRepo, deps.DomainRepo, deps.BackendTrafficPolicyRepo = approvalRepo, routeRepo, domainRepo, btpRepo
		route := makeTestRoute(uuid.New(), uuid.New())
		domain := makeTestDomain(*route.DomainID, uuid.New())
		approval := &models.Approval{ID: uuid.New(), EntityType: models.ApprovalEntityRoute, EntityID: route.ID, Action: action, ConfigSnapshot: proposed, PreviousConfig: previous}
		approvalRepo.On("GetByID", approval.ID).Return(approval, nil)
		routeRepo.On("GetByID", route.ID).Return(route, nil)
		domainRepo.On("GetByID", domain.ID).Return(domain, nil)
		btpRepo.On("GetByDomainID", domain.ID).Return(nil, domainErr)
		return services.NewApprovalService(deps).GetDiff(approval.ID)
	}

	got, err := diff(models.ApprovalActionCreate, with, nil, gorm.ErrRecordNotFound)
	require.NoError(t, err)
	assert.Contains(t, got.ProposedBackendTrafficPolicyYAML, "mode: LimitOnly")

	got, err = diff(models.ApprovalActionUpdate, with, without, gorm.ErrRecordNotFound)
	require.NoError(t, err)
	assert.Empty(t, got.CurrentBackendTrafficPolicyYAML)
	assert.Contains(t, got.ProposedBackendTrafficPolicyYAML, "mode: LimitOnly")

	got, err = diff(models.ApprovalActionUpdate, without, with, gorm.ErrRecordNotFound)
	require.NoError(t, err)
	assert.Contains(t, got.CurrentBackendTrafficPolicyYAML, "mode: LimitOnly")
	assert.Empty(t, got.ProposedBackendTrafficPolicyYAML)

	got, err = diff(models.ApprovalActionDelete, nil, with, gorm.ErrRecordNotFound)
	require.NoError(t, err)
	assert.Contains(t, got.CurrentBackendTrafficPolicyYAML, "mode: LimitOnly")

	boom := errors.New("boom")
	_, err = diff(models.ApprovalActionUpdate, with, without, boom)
	assert.ErrorIs(t, err, boom, "a diff without the buffer would be wrong")
}

// The route page, the update preview and the delete preview show it too.
func TestRouteService_Views_WAFRequestBuffer(t *testing.T) {
	on, off := true, false
	svc, routeRepo, _, _, domainRepo, _, secRepo, btpRepo, eepRepo, wafRepo, caRepo, cipRepo := newTestRouteServiceFull()
	route := makeTestRoute(uuid.New(), uuid.New())
	domain := makeTestDomain(*route.DomainID, uuid.New())
	routeRepo.On("GetByID", route.ID).Return(route, nil)
	domainRepo.On("GetByID", domain.ID).Return(domain, nil)
	routeRepo.On("ListByDomainID", domain.ID, 1, 10000, (*uuid.UUID)(nil), "", "", "", map[string]string(nil)).Return([]models.Route{}, int64(0), nil).Maybe()
	secRepo.On("GetByRouteID", route.ID).Return(nil, gorm.ErrRecordNotFound)
	eepRepo.On("GetByRouteID", route.ID).Return(nil, gorm.ErrRecordNotFound)
	btpRepo.On("GetByRouteID", route.ID).Return(nil, gorm.ErrRecordNotFound)
	btpRepo.On("GetByDomainID", domain.ID).Return(nil, gorm.ErrRecordNotFound)
	wafRepo.On("GetByRouteID", route.ID).Return(&models.WafPolicy{Config: models.WafPolicyConfig{Mode: "block", InspectRequestBody: &on}}, nil)
	caRepo.On("ListActiveByRouteID", route.ID).Return([]models.ClientRouteAttachment{}, nil).Maybe()
	caRepo.On("ListApprovedByRouteID", route.ID).Return([]models.ClientRouteAttachment{}, nil).Maybe()
	cipRepo.On("ListByClientIDs", mock.Anything).Return(nil, nil).Maybe()

	yamls, err := svc.GenerateYAMLs(route.ID)
	require.NoError(t, err)
	assert.Contains(t, yamls.BackendTrafficPolicyYAML, "mode: LimitOnly")

	update, err := svc.PreviewUpdate(route.ID, &services.UpdateRouteInput{
		Config: makeBasicHTTPRouteConfig(), WafPolicy: &routeplan.WafPolicyInput{Mode: "block", InspectRequestBody: &off},
	})
	require.NoError(t, err)
	assert.Contains(t, update.CurrentBackendTrafficPolicyYAML, "mode: LimitOnly")
	assert.Empty(t, update.ProposedBackendTrafficPolicyYAML)

	del, err := svc.PreviewDelete(route.ID)
	require.NoError(t, err)
	assert.Contains(t, del.CurrentBackendTrafficPolicyYAML, "mode: LimitOnly")
}
