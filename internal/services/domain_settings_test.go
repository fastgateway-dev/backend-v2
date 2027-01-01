package services_test

import (
	"context"
	"errors"
	"testing"

	"github.com/fastgateway-dev/backend-v2/internal/capabilities"
	"github.com/fastgateway-dev/backend-v2/internal/domainplan"
	"github.com/fastgateway-dev/backend-v2/internal/kubernetes"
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

// stubHTTP3WithMTLS answers only the http3WithClientValidation capability.
type stubHTTP3WithMTLS bool

func (s stubHTTP3WithMTLS) Has(_ context.Context, _ uuid.UUID, name string) bool {
	return bool(s) && name == capabilities.CapHTTP3WithClientValidation
}

func TestUpdateDomainSettings_HTTP3WithMTLS(t *testing.T) {
	http3 := &models.HTTP3Config{Enabled: true}
	mtls := &models.DomainMTLSConfig{Enabled: true}
	optionalMTLS := &models.DomainMTLSConfig{Enabled: true, Optional: true}
	stored := func(cfg models.DomainSettingsConfig) *models.DomainSettings {
		return &models.DomainSettings{Config: cfg}
	}
	loadErr := errors.New("database down")

	tests := []struct {
		name       string
		capable    bool // false means Envoy Gateway 1.7
		input      services.UpdateDomainSettingsInput
		stored     *models.DomainSettings
		loadErr    error
		wantReject bool
		wantErr    error
	}{
		{name: "required mtls, no row", input: services.UpdateDomainSettingsInput{HTTP3: http3, MTLS: mtls}, loadErr: gorm.ErrRecordNotFound, wantReject: true},
		{name: "optional mtls", input: services.UpdateDomainSettingsInput{HTTP3: http3, MTLS: optionalMTLS}, stored: stored(models.DomainSettingsConfig{}), wantReject: true},
		{name: "http3 added to stored mtls", input: services.UpdateDomainSettingsInput{HTTP3: http3, MTLS: mtls}, stored: stored(models.DomainSettingsConfig{MTLS: mtls}), wantReject: true},
		{name: "stored combination resubmitted", input: services.UpdateDomainSettingsInput{HTTP3: http3, MTLS: mtls}, stored: stored(models.DomainSettingsConfig{HTTP3: http3, MTLS: mtls})},
		{name: "only http3", input: services.UpdateDomainSettingsInput{HTTP3: http3}, stored: stored(models.DomainSettingsConfig{})},
		{name: "only mtls", input: services.UpdateDomainSettingsInput{MTLS: mtls}, stored: stored(models.DomainSettingsConfig{})},
		{name: "EG 1.8+", capable: true, input: services.UpdateDomainSettingsInput{HTTP3: http3, MTLS: mtls}, stored: stored(models.DomainSettingsConfig{})},
		{name: "unreadable settings", input: services.UpdateDomainSettingsInput{HTTP3: http3, MTLS: mtls}, loadErr: loadErr, wantErr: loadErr},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc, domainRepo, settingsRepo, k8sSvc := newTestDomainServiceWithK8s()
			svc.SetCapabilities(stubHTTP3WithMTLS(tt.capable))

			domain := &models.Domain{ID: uuid.New(), ProjectID: uuid.New(), K8sGatewayName: "test-gw", Namespace: "ns"}
			domainRepo.On("GetByID", domain.ID).Return(domain, nil)
			// Some rows return before the stored row is needed.
			settingsRepo.On("GetByDomainID", domain.ID).Return(tt.stored, tt.loadErr).Maybe()
			rejected := tt.wantReject || tt.wantErr != nil
			if !rejected {
				settingsRepo.On("Upsert", mock.Anything).Return(nil)
				k8sSvc.On("CreateClientTrafficPolicy", mock.Anything, domain.ProjectID, mock.Anything).Return(nil)
				k8sSvc.On("DeleteBackendTrafficPolicy", mock.Anything, domain.ProjectID, "ns", "test-gw-btp").Return(nil).Maybe()
				k8sSvc.On("DeleteEnvoyExtensionPolicy", mock.Anything, domain.ProjectID, "ns", "test-gw-eep").Return(nil).Maybe()
				k8sSvc.On("DeleteBackend", mock.Anything, domain.ProjectID, "ns", "test-gw-eep-extproc").Return(nil).Maybe()
			}

			input := tt.input
			_, _, err := svc.UpdateDomainSettings(domain.ID, &input)
			if !rejected {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			if tt.wantReject {
				assert.ErrorIs(t, err, services.ErrInvalidDomainSettings)
				assert.ErrorIs(t, err, services.ErrHTTP3WithMTLSOnEG17)
				assert.Contains(t, err.Error(), "HTTP/3 can't be combined with mutual TLS on Envoy Gateway 1.7: Envoy rejects the HTTP/3 listener. Turn one of them off, or upgrade to Envoy Gateway 1.8 or later.")
			} else {
				assert.ErrorIs(t, err, tt.wantErr)
				assert.NotErrorIs(t, err, services.ErrInvalidDomainSettings)
			}
			settingsRepo.AssertNotCalled(t, "Upsert", mock.Anything)
			k8sSvc.AssertNotCalled(t, "CreateClientTrafficPolicy", mock.Anything, mock.Anything, mock.Anything)
		})
	}
}

// stubMLDSA answers only the mldsaCertificates capability.
type stubMLDSA bool

func (s stubMLDSA) Has(_ context.Context, _ uuid.UUID, name string) bool {
	return bool(s) && name == capabilities.CapMLDSACertificates
}

func TestUpdateDomainSettings_MLDSAClientCertificates(t *testing.T) {
	const (
		needsMTLS  = "ML-DSA client certificates need mutual TLS to be on."
		customList = "Remove the custom signature algorithms to use ML-DSA client certificates: they would replace them."
		needsEG110 = "ML-DSA client certificates requires Envoy Gateway 1.10 or later"
	)
	on := &models.DomainMTLSConfig{Enabled: true, AcceptMLDSAClientCertificates: true}
	off := &models.DomainMTLSConfig{AcceptMLDSAClientCertificates: true}
	customTLS := &models.TLSSettingsConfig{SignatureAlgorithms: []string{"ed25519"}}
	stored := func(mtls *models.DomainMTLSConfig) *models.DomainSettings {
		return &models.DomainSettings{Config: models.DomainSettingsConfig{MTLS: mtls}}
	}
	dbDown := errors.New("database down")

	tests := []struct {
		name      string
		capable   bool
		mtls      *models.DomainMTLSConfig
		tls       *models.TLSSettingsConfig
		stored    *models.DomainSettings
		storedErr error
		wantMsg   string
		wantErr   error
	}{
		{name: "newly on with mtls off", capable: true, mtls: off, storedErr: gorm.ErrRecordNotFound, wantMsg: needsMTLS},
		{name: "stored on, mtls turned off", mtls: off, stored: stored(on)},
		{name: "custom signature algorithms", capable: true, mtls: on, tls: customTLS, stored: &models.DomainSettings{}, wantMsg: customList},
		{name: "custom signature algorithms, stored on", capable: true, mtls: on, tls: customTLS, stored: stored(on), wantMsg: customList},
		{name: "newly on before 1.10", mtls: on, storedErr: gorm.ErrRecordNotFound, wantMsg: needsEG110, wantErr: services.ErrNeedsEnvoyGateway110},
		{name: "added to stored mtls before 1.10", mtls: on, stored: stored(&models.DomainMTLSConfig{Enabled: true}), wantMsg: needsEG110, wantErr: services.ErrNeedsEnvoyGateway110},
		{name: "stored on, unchanged before 1.10", mtls: on, stored: stored(on)},
		{name: "newly on with 1.10", capable: true, mtls: on, stored: &models.DomainSettings{}},
		{name: "unreadable settings", capable: true, mtls: on, storedErr: dbDown, wantErr: dbDown},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc, domainRepo, settingsRepo, k8sMock := newTestDomainServiceWithK8s()
			svc.SetCapabilities(stubMLDSA(tt.capable))

			domain := &models.Domain{ID: uuid.New(), ProjectID: uuid.New(), K8sGatewayName: "test-gw", Namespace: "ns"}
			domainRepo.On("GetByID", domain.ID).Return(domain, nil)
			settingsRepo.On("GetByDomainID", domain.ID).Return(tt.stored, tt.storedErr).Maybe()
			var saved *models.DomainSettings
			settingsRepo.On("Upsert", mock.Anything).Run(func(args mock.Arguments) {
				saved = args.Get(0).(*models.DomainSettings)
			}).Return(nil).Maybe()
			var applied *kubernetes.ClientTrafficPolicyConfig
			k8sMock.On("CreateClientTrafficPolicy", mock.Anything, domain.ProjectID, mock.Anything).Run(func(args mock.Arguments) {
				applied = args.Get(2).(*kubernetes.ClientTrafficPolicyConfig)
			}).Return(nil).Maybe()
			settingsRepo.On("DeleteByDomainID", domain.ID).Return(nil).Maybe()
			k8sMock.On("DeleteClientTrafficPolicy", mock.Anything, domain.ProjectID, "ns", "test-gw-ctp").Return(nil).Maybe()
			k8sMock.On("DeleteBackendTrafficPolicy", mock.Anything, domain.ProjectID, "ns", "test-gw-btp").Return(nil).Maybe()
			k8sMock.On("DeleteEnvoyExtensionPolicy", mock.Anything, domain.ProjectID, "ns", "test-gw-eep").Return(nil).Maybe()
			k8sMock.On("DeleteBackend", mock.Anything, domain.ProjectID, "ns", "test-gw-eep-extproc").Return(nil).Maybe()

			// HTTP/3 keeps the CTP non-empty when mTLS is off.
			input := &services.UpdateDomainSettingsInput{MTLS: tt.mtls, TLS: tt.tls}
			if !tt.mtls.Enabled {
				input.HTTP3 = &models.HTTP3Config{Enabled: true}
			}
			_, _, err := svc.UpdateDomainSettings(domain.ID, input)

			if tt.wantMsg != "" || tt.wantErr != nil {
				require.Error(t, err)
				if tt.wantMsg != "" {
					assert.ErrorIs(t, err, services.ErrInvalidDomainSettings)
					assert.Contains(t, err.Error(), tt.wantMsg)
				} else {
					assert.NotErrorIs(t, err, services.ErrInvalidDomainSettings)
				}
				if tt.wantErr != nil {
					assert.ErrorIs(t, err, tt.wantErr)
				}
				assert.Empty(t, k8sMock.Calls)
				assert.Nil(t, saved)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, saved)
			assert.Equal(t, tt.mtls, saved.Config.MTLS)
			require.NotNil(t, applied)
			if tt.mtls.Enabled {
				require.NotNil(t, applied.TLS)
				assert.Equal(t, domainplan.MLDSAClientSignatureAlgorithms, applied.TLS.SignatureAlgorithms)
			} else {
				assert.Nil(t, applied.TLS)
			}
		})
	}
}
