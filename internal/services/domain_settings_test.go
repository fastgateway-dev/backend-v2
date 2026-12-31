package services_test

import (
	"context"
	"errors"
	"testing"

	"github.com/fastgateway-dev/backend-v2/internal/capabilities"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/services"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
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

// stubRetryAfter answers only the rateLimitRetryAfterToggle capability.
type stubRetryAfter bool

func (s stubRetryAfter) Has(_ context.Context, _ uuid.UUID, name string) bool {
	return bool(s) && name == capabilities.CapRetryAfterToggle
}

func TestUpdateDomainSettings_RetryAfterGated(t *testing.T) {
	disabled, enabled := true, false
	headers := func(v *bool) *models.DomainHeadersConfig {
		return &models.DomainHeadersConfig{DisableRetryAfterHeader: v}
	}
	stored := func(v *bool) *models.DomainSettings {
		return &models.DomainSettings{Config: models.DomainSettingsConfig{Headers: headers(v)}}
	}
	dbDown := errors.New("database down")

	tests := []struct {
		name      string
		capable   bool
		input     *bool
		stored    *models.DomainSettings
		storedErr error
		wantErr   error
	}{
		{name: "no settings row", input: &disabled, storedErr: gorm.ErrRecordNotFound, wantErr: services.ErrNeedsEnvoyGateway110},
		{name: "row without headers", input: &disabled, stored: &models.DomainSettings{}, wantErr: services.ErrNeedsEnvoyGateway110},
		{name: "stored false", input: &disabled, stored: stored(&enabled), wantErr: services.ErrNeedsEnvoyGateway110},
		{name: "stored true resubmitted", input: &disabled, stored: stored(&disabled)},
		{name: "false is not gated", input: &enabled, stored: &models.DomainSettings{}},
		{name: "capability on", capable: true, input: &disabled, stored: &models.DomainSettings{}},
		{name: "unreadable settings", input: &disabled, storedErr: dbDown, wantErr: dbDown},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc, domainRepo, settingsRepo, k8sMock := newTestDomainServiceWithK8s()
			svc.SetCapabilities(stubRetryAfter(tt.capable))

			domain := &models.Domain{ID: uuid.New(), ProjectID: uuid.New(), K8sGatewayName: "test-gw", Namespace: "ns"}
			domainRepo.On("GetByID", domain.ID).Return(domain, nil)
			settingsRepo.On("GetByDomainID", domain.ID).Return(tt.stored, tt.storedErr).Maybe()
			var saved *models.DomainSettings
			settingsRepo.On("Upsert", mock.Anything).Run(func(args mock.Arguments) {
				saved = args.Get(0).(*models.DomainSettings)
			}).Return(nil).Maybe()
			settingsRepo.On("DeleteByDomainID", domain.ID).Return(nil).Maybe()
			k8sMock.On("CreateClientTrafficPolicy", mock.Anything, domain.ProjectID, mock.Anything).Return(nil).Maybe()
			k8sMock.On("DeleteClientTrafficPolicy", mock.Anything, domain.ProjectID, "ns", "test-gw-ctp").Return(nil).Maybe()
			k8sMock.On("DeleteBackendTrafficPolicy", mock.Anything, domain.ProjectID, "ns", "test-gw-btp").Return(nil).Maybe()
			k8sMock.On("DeleteEnvoyExtensionPolicy", mock.Anything, domain.ProjectID, "ns", "test-gw-eep").Return(nil).Maybe()
			k8sMock.On("DeleteBackend", mock.Anything, domain.ProjectID, "ns", "test-gw-eep-extproc").Return(nil).Maybe()

			// An HTTP/3 block keeps the CTP non-empty when headers say false.
			_, _, err := svc.UpdateDomainSettings(domain.ID, &services.UpdateDomainSettingsInput{
				HTTP3:   &models.HTTP3Config{Enabled: true},
				Headers: headers(tt.input),
			})

			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
				if errors.Is(tt.wantErr, services.ErrNeedsEnvoyGateway110) {
					assert.ErrorIs(t, err, services.ErrInvalidDomainSettings)
					assert.Contains(t, err.Error(), "headers.disableRetryAfterHeader requires Envoy Gateway 1.10 or later")
				} else {
					assert.NotErrorIs(t, err, services.ErrInvalidDomainSettings)
				}
				assert.Empty(t, k8sMock.Calls)
				assert.Nil(t, saved)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, saved)
			assert.Equal(t, headers(tt.input), saved.Config.Headers)
		})
	}
}

// Retry-After alone must count as a setting: an "empty" config deletes the row
// and the ClientTrafficPolicy.
func TestUpdateDomainSettings_RetryAfterOnlyIsSaved(t *testing.T) {
	disable := true
	cfg := &models.DomainSettingsConfig{Headers: &models.DomainHeadersConfig{DisableRetryAfterHeader: &disable}}
	assert.False(t, cfg.IsEmpty())

	disable = false
	assert.True(t, cfg.IsEmpty())
	assert.True(t, (&models.DomainSettingsConfig{Headers: &models.DomainHeadersConfig{}}).IsEmpty())
}

// The preview builds its own config, so it must carry headers too.
func TestPreviewSettingsChanges_RetryAfter(t *testing.T) {
	disable := true
	svc, domainRepo, settingsRepo, _ := newTestDomainServiceWithK8s()
	domain := &models.Domain{ID: uuid.New(), ProjectID: uuid.New(), K8sGatewayName: "test-gw", Namespace: "ns"}
	domainRepo.On("GetByID", domain.ID).Return(domain, nil)
	settingsRepo.On("GetByDomainID", domain.ID).Return(nil, gorm.ErrRecordNotFound)

	result, err := svc.PreviewSettingsChanges(domain.ID, &services.DomainSettingsPreviewInput{
		UpdateDomainSettingsInput: services.UpdateDomainSettingsInput{
			Headers: &models.DomainHeadersConfig{DisableRetryAfterHeader: &disable},
		},
	}, uuid.New())

	require.NoError(t, err)
	assert.Contains(t, result.ProposedClientTrafficPolicyYaml, "disableRetryAfterHeader: true")
}

// forbiddenStrictCaps fails the test when strict validation is looked up.
type forbiddenStrictCaps struct{ t *testing.T }

func (f forbiddenStrictCaps) Has(_ context.Context, _ uuid.UUID, name string) bool {
	if name == capabilities.CapEG110StrictValidation {
		f.t.Error("strict validation looked up with no inline Lua")
	}
	return true
}

func TestUpdateDomainSettings_NoStrictLookupWithoutInlineLua(t *testing.T) {
	svc, domainRepo, settingsRepo, k8sMock := newTestDomainServiceWithK8s()
	svc.SetCapabilities(forbiddenStrictCaps{t})

	domain := &models.Domain{ID: uuid.New(), ProjectID: uuid.New(), K8sGatewayName: "test-gw", Namespace: "ns"}
	domainRepo.On("GetByID", domain.ID).Return(domain, nil)
	settingsRepo.On("DeleteByDomainID", domain.ID).Return(nil).Maybe()
	settingsRepo.On("GetByDomainID", domain.ID).Return(&models.DomainSettings{DomainID: domain.ID}, nil).Maybe()
	k8sMock.On("DeleteClientTrafficPolicy", mock.Anything, domain.ProjectID, "ns", "test-gw-ctp").Return(nil).Maybe()
	k8sMock.On("DeleteBackendTrafficPolicy", mock.Anything, domain.ProjectID, "ns", "test-gw-btp").Return(nil).Maybe()
	k8sMock.On("DeleteBackend", mock.Anything, domain.ProjectID, "ns", "test-gw-eep-extproc").Return(nil).Maybe()
	k8sMock.On("UpdateEnvoyExtensionPolicy", mock.Anything, domain.ProjectID, mock.Anything).Return(nil).Maybe()
	k8sMock.On("DeleteEnvoyExtensionPolicy", mock.Anything, domain.ProjectID, "ns", mock.Anything).Return(nil).Maybe()

	_, _, err := svc.UpdateDomainSettings(domain.ID, &services.UpdateDomainSettingsInput{
		ExtensionPolicy: &models.EnvoyExtensionPolicyConfig{},
	})
	require.NoError(t, err)
}
