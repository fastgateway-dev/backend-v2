package services_test

import (
	"context"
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

// stubWafRequestBody is a cluster whose only 1.10 capability is body checks.
type stubWafRequestBody struct{}

func (stubWafRequestBody) Has(_ context.Context, _ uuid.UUID, name string) bool {
	return name == capabilities.CapWAFRequestBody
}

// A new WAF checks bodies, and both fields reach the approver, the database and
// the preview.
func TestRouteService_Create_KeepsWAFProtections(t *testing.T) {
	wafRepo := new(mocks.MockWafPolicyRepository)
	btpRepo := new(mocks.MockBackendTrafficPolicyRepository)
	btpRepo.On("GetByDomainID", mock.Anything).Return(nil, gorm.ErrRecordNotFound)
	svc, routeRepo, approvalRepo, policyRepo, domainRepo, teamRepo := newTestRouteServiceWith(func(d *services.RouteServiceDeps) {
		d.Capabilities = stubWafRequestBody{}
		d.WafPolicyRepo = wafRepo
		d.BackendTrafficPolicyRepo = btpRepo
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
	input := func() *services.CreateRouteInput {
		return &services.CreateRouteInput{
			Name: "user-api", TeamID: teamID, Config: makeBasicHTTPRouteConfig(),
			WafPolicy: &routeplan.WafPolicyInput{Mode: "block", Rulesets: []string{"owasp-crs"}, DisabledProtections: []string{"php"}},
		}
	}

	_, err := svc.Create(domainID, input(), uuid.New())
	require.NoError(t, err)
	require.NotNil(t, saved)
	for where, config := range map[string]*models.WafPolicyConfig{"snapshot": snapshotWAF(t, approval), "database": &saved.Config} {
		assert.True(t, config.InspectsRequestBody(), where)
		assert.Equal(t, []string{"php"}, config.DisabledProtections, where)
	}

	preview, err := svc.PreviewCreate(domainID, input())
	require.NoError(t, err)
	assert.Contains(t, preview.ProposedEnvoyExtensionPolicyYAML, "SecRequestBodyAccess On")
	assert.Contains(t, preview.ProposedEnvoyExtensionPolicyYAML, "SecRuleRemoveById 933000-933999")
	assert.Contains(t, preview.ProposedBackendTrafficPolicyYAML, "mode: LimitOnly")
}

func TestRouteService_Update_KeepsRequestBodyChecksOfOldClients(t *testing.T) {
	on := true
	wafRepo := new(mocks.MockWafPolicyRepository)
	wafRepo.On("GetByRouteID", mock.Anything).Return(&models.WafPolicy{Config: models.WafPolicyConfig{Mode: "block", InspectRequestBody: &on}}, nil)
	var saved *models.WafPolicy
	wafRepo.On("Upsert", mock.Anything).Run(func(args mock.Arguments) { saved = args.Get(0).(*models.WafPolicy) }).Return(nil)
	require.NoError(t, updateRoute(t, wafRepo, &routeplan.WafPolicyInput{Mode: "detect"}))
	require.NotNil(t, saved)
	assert.True(t, saved.Config.InspectsRequestBody())
	wafRepo.AssertNotCalled(t, "DeleteByRouteID", mock.Anything)
}
