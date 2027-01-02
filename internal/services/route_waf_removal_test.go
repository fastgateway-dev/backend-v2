package services_test

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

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

// Turning the WAF off in the form sends no wafPolicy. Until the change is
// approved the route keeps its WAF: a reviewer may still refuse it, and then
// nothing brings the policy back.
func TestRouteService_Update_KeepsWAFUntilApproved(t *testing.T) {
	wafRepo := new(mocks.MockWafPolicyRepository)
	wafRepo.On("GetByRouteID", mock.Anything).Return(&models.WafPolicy{Config: models.WafPolicyConfig{Mode: "block"}}, nil)
	require.NoError(t, updateRoute(t, wafRepo, nil))
	wafRepo.AssertNotCalled(t, "DeleteByRouteID", mock.Anything)
}

func TestRouteService_Approval_RemovesWAF(t *testing.T) {
	config := makeBasicHTTPRouteConfig()
	snapshot := func(waf *models.WafPolicyConfig) json.RawMessage {
		raw, err := json.Marshal(models.RouteApprovalSnapshot{RouteConfig: &config, WafPolicy: waf})
		require.NoError(t, err)
		return raw
	}
	boom := errors.New("boom")
	approve := (*services.RouteService).OnApproved
	for name, tc := range map[string]struct {
		decide      func(*services.RouteService, *models.Approval) error
		action      models.ApprovalAction
		snapshot    json.RawMessage
		deleteErr   error
		wantDeletes int
	}{
		"approved without a WAF":        {approve, models.ApprovalActionUpdate, snapshot(nil), nil, 1},
		"approved with a WAF":           {approve, models.ApprovalActionUpdate, snapshot(&models.WafPolicyConfig{Mode: "block"}), nil, 0},
		"approved, no snapshot":         {approve, models.ApprovalActionUpdate, nil, nil, 0},
		"approved create without a WAF": {approve, models.ApprovalActionCreate, snapshot(nil), nil, 0},
		"rejected":                      {(*services.RouteService).OnRejected, models.ApprovalActionUpdate, snapshot(nil), nil, 0},
		"cancelled":                     {(*services.RouteService).OnCancelled, models.ApprovalActionUpdate, snapshot(nil), nil, 0},
		// A WAF that stays behind would surprise the user, so say so.
		"delete fails": {approve, models.ApprovalActionUpdate, snapshot(nil), boom, 1},
	} {
		t.Run(name, func(t *testing.T) {
			wafRepo := new(mocks.MockWafPolicyRepository)
			svc, routeRepo, _, _, _, _ := newTestRouteServiceWith(func(d *services.RouteServiceDeps) { d.WafPolicyRepo = wafRepo })
			route := makeTestRoute(uuid.New(), uuid.New())
			route.Status = models.RouteStatusPendingUpdate
			if tc.action == models.ApprovalActionCreate {
				route.Status = models.RouteStatusPendingCreate
			}
			routeRepo.On("GetByID", route.ID).Return(route, nil)
			routeRepo.On("Update", mock.Anything).Return(nil).Maybe()
			wafRepo.On("DeleteByRouteID", route.ID).Return(tc.deleteErr).Maybe()

			err := tc.decide(svc, &models.Approval{ID: uuid.New(), EntityID: route.ID, Action: tc.action, ConfigSnapshot: tc.snapshot})
			require.ErrorIs(t, err, tc.deleteErr)
			wafRepo.AssertNumberOfCalls(t, "DeleteByRouteID", tc.wantDeletes)
		})
	}
}
