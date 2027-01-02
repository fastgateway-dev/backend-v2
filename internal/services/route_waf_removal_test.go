package services_test

import (
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/fastgateway-dev/backend-v2/internal/mocks"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/routeplan"
	"github.com/fastgateway-dev/backend-v2/internal/services"
)

// updateRoute runs an update of a route whose stored WAF is in wafRepo.
func updateRoute(t *testing.T, wafRepo *mocks.MockWafPolicyRepository, waf *routeplan.WafPolicyInput) error {
	t.Helper()
	svc, routeRepo, approvalRepo, policyRepo, domainRepo, _ := newTestRouteServiceWith(func(d *services.RouteServiceDeps) {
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
	approvalRepo.On("Create", mock.Anything).Return(nil).Maybe()
	_, err := svc.Update(routeID, &services.UpdateRouteInput{Config: makeBasicHTTPRouteConfig(), WafPolicy: waf}, uuid.New())
	return err
}

// Turning the WAF off in the form sends no wafPolicy. The stored one must go,
// or the next deploy puts the WAF back.
func TestRouteService_Update_RemovesWAF(t *testing.T) {
	wafRepo := new(mocks.MockWafPolicyRepository)
	wafRepo.On("GetByRouteID", mock.Anything).Return(&models.WafPolicy{Config: models.WafPolicyConfig{Mode: "block"}}, nil)
	wafRepo.On("DeleteByRouteID", mock.Anything).Return(nil)
	require.NoError(t, updateRoute(t, wafRepo, nil))
	wafRepo.AssertNumberOfCalls(t, "DeleteByRouteID", 1)
}

// A WAF that stays behind would surprise the user, so the update must say so.
func TestRouteService_Update_ReportsFailedWAFRemoval(t *testing.T) {
	boom := errors.New("boom")
	wafRepo := new(mocks.MockWafPolicyRepository)
	wafRepo.On("GetByRouteID", mock.Anything).Return(nil, gorm.ErrRecordNotFound)
	wafRepo.On("DeleteByRouteID", mock.Anything).Return(boom)
	require.ErrorIs(t, updateRoute(t, wafRepo, nil), boom)
}
