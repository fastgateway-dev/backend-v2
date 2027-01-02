package services_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"

	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/routeplan"
	"github.com/fastgateway-dev/backend-v2/internal/services"
)

func TestRouteService_RefusesInvalidWAFDirectives(t *testing.T) {
	svc, routeRepo, approvalRepo, _, domainRepo, teamRepo := newTestRouteServiceWith(func(*services.RouteServiceDeps) {})
	domainID, routeID, teamID := uuid.New(), uuid.New(), uuid.New()
	domain := &models.Domain{ID: domainID, ProjectID: uuid.New()}
	domainRepo.On("GetByID", domainID).Return(domain, nil)
	teamRepo.On("GetByID", teamID).Return(&models.Team{ID: teamID}, nil)
	routeRepo.On("ExistsByName", domainID, "user-api").Return(false, nil)
	routeRepo.On("GetByID", routeID).Return(&models.Route{
		ID: routeID, DomainID: &domainID, Domain: *domain, Name: "user-api",
		Status: models.RouteStatusActive, SecurityMode: models.SecurityModeGeneral,
		Config: makeBasicHTTPRouteConfig(),
	}, nil)
	routeRepo.On("ListByDomainID", domainID, 1, 10000, (*uuid.UUID)(nil), "", "", "", map[string]string(nil)).
		Return([]models.Route{}, int64(0), nil).Maybe()

	waf := func() *routeplan.WafPolicyInput {
		return &routeplan.WafPolicyInput{Mode: "block", FailStrategy: models.WafFailOpen, CustomDirectives: []string{"SecRulee"}}
	}
	create := func() *services.CreateRouteInput {
		return &services.CreateRouteInput{Name: "user-api", TeamID: teamID, Config: makeBasicHTTPRouteConfig(), WafPolicy: waf()}
	}
	update := func() *services.UpdateRouteInput {
		return &services.UpdateRouteInput{Config: makeBasicHTTPRouteConfig(), WafPolicy: waf()}
	}

	_, err := svc.Create(domainID, create(), uuid.New())
	assert.ErrorIs(t, err, services.ErrInvalidWafDirectives, "create")
	_, err = svc.Update(routeID, update(), uuid.New())
	assert.ErrorIs(t, err, services.ErrInvalidWafDirectives, "update")
	_, err = svc.PreviewCreate(domainID, create())
	assert.ErrorIs(t, err, services.ErrInvalidWafDirectives, "preview create")
	_, err = svc.PreviewUpdate(routeID, update())
	assert.ErrorIs(t, err, services.ErrInvalidWafDirectives, "preview update")

	routeRepo.AssertNotCalled(t, "Create", mock.Anything)
	routeRepo.AssertNotCalled(t, "Update", mock.Anything)
	approvalRepo.AssertNotCalled(t, "Create", mock.Anything)
}
