package services_test

import (
	"context"
	"testing"

	"github.com/fastgateway-dev/backend-v2/internal/capabilities"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/services"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// stubStrictEG110 answers only the eg110StrictValidation capability.
type stubStrictEG110 bool

func (s stubStrictEG110) Has(_ context.Context, _ uuid.UUID, name string) bool {
	return bool(s) && name == capabilities.CapEG110StrictValidation
}

func TestUpdateDomainSettings_LuaStrictOnEG110(t *testing.T) {
	for _, on := range []bool{false, true} {
		t.Run(map[bool]string{false: "off", true: "on"}[on], func(t *testing.T) {
			svc, domainRepo, settingsRepo, k8sMock := newTestDomainServiceWithK8s()
			svc.SetCapabilities(stubStrictEG110(on))

			domain := &models.Domain{ID: uuid.New(), ProjectID: uuid.New(), K8sGatewayName: "test-gw", Namespace: "ns"}
			domainRepo.On("GetByID", domain.ID).Return(domain, nil)
			settingsRepo.On("DeleteByDomainID", domain.ID).Return(nil).Maybe()
			settingsRepo.On("GetByDomainID", domain.ID).Return(&models.DomainSettings{DomainID: domain.ID}, nil).Maybe()
			k8sMock.On("DeleteClientTrafficPolicy", mock.Anything, domain.ProjectID, "ns", "test-gw-ctp").Return(nil).Maybe()
			k8sMock.On("DeleteBackendTrafficPolicy", mock.Anything, domain.ProjectID, "ns", "test-gw-btp").Return(nil).Maybe()
			k8sMock.On("DeleteBackend", mock.Anything, domain.ProjectID, "ns", "test-gw-eep-extproc").Return(nil).Maybe()
			k8sMock.On("UpdateEnvoyExtensionPolicy", mock.Anything, domain.ProjectID, mock.Anything).Return(nil).Maybe()

			_, _, err := svc.UpdateDomainSettings(domain.ID, &services.UpdateDomainSettingsInput{
				ExtensionPolicy: &models.EnvoyExtensionPolicyConfig{
					Lua: &models.LuaExtensionConfig{Type: "Inline", Inline: `module("x")`},
				},
			})

			if !on {
				require.NoError(t, err)
				k8sMock.AssertCalled(t, "UpdateEnvoyExtensionPolicy", mock.Anything, domain.ProjectID, mock.Anything)
				return
			}
			require.ErrorIs(t, err, services.ErrInvalidDomainSettings)
			assert.Contains(t, err.Error(), "module")
			// Rejected before anything is written.
			assert.Empty(t, k8sMock.Calls)
			assert.Empty(t, settingsRepo.Calls)
		})
	}
}
