package services_test

import (
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/fastgateway-dev/backend-v2/internal/kubernetes"
	"github.com/fastgateway-dev/backend-v2/internal/models"
)

// wafBufferDeploy deploys an HTTP route and records what happens to its traffic
// and extension policies, in order.
type wafBufferDeploy struct {
	action               models.ApprovalAction
	waf                  *models.WafPolicyConfig
	btp, domainBTP       *models.BackendTrafficPolicyConfig
	btpErr, domainBTPErr error
	wafErr               error
}

func (w wafBufferDeploy) run(t *testing.T) (calls []string, applied *kubernetes.BackendTrafficPolicyConfig, err error) {
	t.Helper()
	svc, routeRepo, approvalRepo, _, domainRepo, _, secRepo, btpRepo, eepRepo, wafRepo, caRepo, _, k8s := newTestRouteServiceWithK8s()
	route := makeTestRoute(uuid.New(), uuid.New())
	domain := makeTestDomain(*route.DomainID, uuid.New())
	record := func(name string) func(mock.Arguments) {
		return func(mock.Arguments) { calls = append(calls, name) }
	}

	routeRepo.On("GetByID", route.ID).Return(route, nil)
	routeRepo.On("Update", mock.Anything).Return(nil).Maybe()
	routeRepo.On("Delete", route.ID).Return(nil).Maybe()
	approvalRepo.On("GetLatestApprovedByEntityID", models.ApprovalEntityRoute, route.ID).Return(&models.Approval{Action: w.action}, nil)
	approvalRepo.On("DeleteByEntityID", mock.Anything, mock.Anything).Return(nil).Maybe()
	domainRepo.On("GetByID", domain.ID).Return(domain, nil)
	secRepo.On("GetByRouteID", route.ID).Return(nil, gorm.ErrRecordNotFound)
	eepRepo.On("GetByRouteID", route.ID).Return(nil, gorm.ErrRecordNotFound)
	caRepo.On("ListActiveByRouteID", route.ID).Return([]models.ClientRouteAttachment{}, nil).Maybe()
	caRepo.On("ListApprovedByRouteID", route.ID).Return([]models.ClientRouteAttachment{}, nil).Maybe()
	caRepo.On("ListByRouteID", route.ID).Return([]models.ClientRouteAttachment{}, nil).Maybe()
	caRepo.On("UpdateStatusByRouteID", route.ID, mock.Anything, mock.Anything).Return(nil).Maybe()

	switch {
	case w.wafErr != nil:
		wafRepo.On("GetByRouteID", route.ID).Return(nil, w.wafErr)
	case w.waf != nil:
		wafRepo.On("GetByRouteID", route.ID).Return(&models.WafPolicy{ID: uuid.New(), Config: *w.waf}, nil)
		wafRepo.On("Delete", mock.Anything).Return(nil).Maybe()
	default:
		wafRepo.On("GetByRouteID", route.ID).Return(nil, gorm.ErrRecordNotFound)
	}
	switch {
	case w.btpErr != nil:
		btpRepo.On("GetByRouteID", route.ID).Return(nil, w.btpErr)
	case w.btp != nil:
		btpRepo.On("GetByRouteID", route.ID).Return(&models.BackendTrafficPolicy{ID: uuid.New(), Config: *w.btp}, nil)
		btpRepo.On("Delete", mock.Anything).Return(nil).Maybe()
	default:
		btpRepo.On("GetByRouteID", route.ID).Return(nil, gorm.ErrRecordNotFound)
	}
	switch {
	case w.domainBTPErr != nil:
		btpRepo.On("GetByDomainID", domain.ID).Return(nil, w.domainBTPErr).Maybe()
	case w.domainBTP != nil:
		btpRepo.On("GetByDomainID", domain.ID).Return(&models.BackendTrafficPolicy{Config: *w.domainBTP}, nil).Maybe()
	default:
		btpRepo.On("GetByDomainID", domain.ID).Return(nil, gorm.ErrRecordNotFound).Maybe()
	}

	for _, m := range []string{"CreateHTTPRoute", "UpdateHTTPRoute"} {
		k8s.On(m, mock.Anything, domain.ProjectID, mock.Anything).Return(nil).Maybe()
	}
	for _, m := range []string{"DeleteHTTPRoute", "DeleteSecurityPolicy", "DeleteBackend", "DeleteHTTPRouteFilter", "DeleteConfigMap"} {
		k8s.On(m, mock.Anything, domain.ProjectID, domain.Namespace, mock.Anything).Return(nil).Maybe()
	}
	k8s.On("DeleteBackendsByRoute", mock.Anything, domain.ProjectID, domain.Namespace, mock.Anything).Return(nil).Maybe()
	k8s.On("DeleteStaleBackendsByRoute", mock.Anything, domain.ProjectID, domain.Namespace, mock.Anything, mock.Anything).Return(nil).Maybe()
	k8s.On("DeleteStaleAPIKeyResources", mock.Anything, domain.ProjectID, domain.Namespace, mock.Anything, mock.Anything, mock.Anything).Return(nil).Maybe()
	btpName := kubernetes.BackendTrafficPolicyName(route.K8sRouteName)
	k8s.On("UpdateBackendTrafficPolicy", mock.Anything, domain.ProjectID, mock.Anything).Run(func(args mock.Arguments) {
		applied = args.Get(2).(*kubernetes.BackendTrafficPolicyConfig)
		record("apply traffic")(args)
	}).Return(nil).Maybe()
	k8s.On("DeleteBackendTrafficPolicy", mock.Anything, domain.ProjectID, domain.Namespace, btpName).Run(record("delete traffic")).Return(nil).Maybe()
	k8s.On("UpdateEnvoyExtensionPolicy", mock.Anything, domain.ProjectID, mock.Anything).Run(record("apply extension")).Return(nil).Maybe()
	k8s.On("DeleteEnvoyExtensionPolicy", mock.Anything, domain.ProjectID, domain.Namespace, mock.Anything).Run(record("delete extension")).Return(nil).Maybe()

	_, err = svc.Deploy(route.ID, uuid.New())
	return calls, applied, err
}

func TestRouteService_Deploy_WAFRequestBuffer(t *testing.T) {
	on, retries := true, int32(3)
	inspect := &models.WafPolicyConfig{Mode: "block", InspectRequestBody: &on}
	noInspect := &models.WafPolicyConfig{Mode: "block"}
	retry := &models.BackendTrafficPolicyConfig{Retry: &models.RetryConfig{NumRetries: &retries}}
	buffer := &models.BackendTrafficPolicyConfig{RequestBuffer: &models.RequestBufferConfig{Limit: "64Ki"}}

	for _, action := range []models.ApprovalAction{models.ApprovalActionCreate, models.ApprovalActionUpdate} {
		for name, tc := range map[string]struct {
			deploy     wafBufferDeploy
			wantCalls  []string
			wantBuffer string
		}{
			// The WAF must never hold bodies while the buffer is still small,
			// or uploads fail with a 413 in between.
			"body checks on":                   {wafBufferDeploy{waf: inspect}, []string{"apply traffic", "apply extension"}, "1Mi"},
			"body checks on, route policy":     {wafBufferDeploy{waf: inspect, btp: retry}, []string{"apply traffic", "apply extension"}, "1Mi"},
			"body checks on, domain buffer":    {wafBufferDeploy{waf: inspect, domainBTP: buffer}, []string{"delete traffic", "apply extension"}, ""},
			"body checks off":                  {wafBufferDeploy{waf: noInspect}, []string{"apply extension", "delete traffic"}, ""},
			"body checks off, route policy":    {wafBufferDeploy{waf: noInspect, btp: retry}, []string{"apply extension", "apply traffic"}, ""},
			"WAF removed":                      {wafBufferDeploy{}, []string{"delete extension", "delete traffic"}, ""},
			"WAF removed, route policy stays":  {wafBufferDeploy{btp: retry}, []string{"delete extension", "apply traffic"}, ""},
			"domain lookup not needed, broken": {wafBufferDeploy{waf: noInspect, domainBTPErr: errors.New("boom")}, []string{"apply extension", "delete traffic"}, ""},
		} {
			t.Run(string(action)+" "+name, func(t *testing.T) {
				tc.deploy.action = action
				calls, applied, err := tc.deploy.run(t)
				require.NoError(t, err)
				assert.Equal(t, tc.wantCalls, calls)
				got := ""
				if applied != nil && applied.RequestBuffer != nil {
					got = applied.RequestBuffer.Limit
				}
				assert.Equal(t, tc.wantBuffer, got)
			})
		}
	}
}

// A failed lookup is not "there is no policy": acting on it would delete a live
// policy and report success.
func TestRouteService_Deploy_TrafficPolicyLookupFailure(t *testing.T) {
	on := true
	inspect := &models.WafPolicyConfig{Mode: "block", InspectRequestBody: &on}
	boom := errors.New("connection reset")
	for name, deploy := range map[string]wafBufferDeploy{
		"route policy":  {waf: inspect, btpErr: boom},
		"domain policy": {waf: inspect, domainBTPErr: boom},
		"WAF":           {wafErr: boom},
	} {
		t.Run(name, func(t *testing.T) {
			deploy.action = models.ApprovalActionUpdate
			calls, _, err := deploy.run(t)
			require.ErrorIs(t, err, boom)
			assert.Empty(t, calls)
		})
	}
}

// The policy that the WAF adds has no database row, so the delete must not
// depend on one.
func TestRouteService_Deploy_DeleteRemovesWAFRequestBuffer(t *testing.T) {
	on := true
	calls, _, err := wafBufferDeploy{action: models.ApprovalActionDelete, waf: &models.WafPolicyConfig{Mode: "block", InspectRequestBody: &on}}.run(t)
	require.NoError(t, err)
	assert.Contains(t, calls, "delete traffic")
}

// The WAF row goes when its removal is approved. If the route is then deleted
// before that is deployed, the extension policy is still live without a row.
func TestRouteService_Deploy_DeleteRemovesExtensionPolicyWithoutRow(t *testing.T) {
	calls, _, err := wafBufferDeploy{action: models.ApprovalActionDelete}.run(t)
	require.NoError(t, err)
	assert.Contains(t, calls, "delete extension")
}
