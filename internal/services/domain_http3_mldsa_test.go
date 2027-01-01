package services_test

import (
	"errors"
	"testing"

	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/services"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

const http3MLDSAMessage = "HTTP/3 doesn't support ML-DSA server certificates: Envoy's QUIC listener accepts only RSA and ECDSA certificates."

func serverCertWithAlgorithm(id, projectID uuid.UUID, algorithm string) *models.ManagedCertificate {
	cert := readyServerCert(id, projectID)
	cert.Config.KeyAlgorithm = algorithm
	return cert
}

func TestDomainService_AttachCertificate_HTTP3AndMLDSA(t *testing.T) {
	on := &models.DomainSettings{Config: models.DomainSettingsConfig{HTTP3: &models.HTTP3Config{Enabled: true}}}
	off := &models.DomainSettings{Config: models.DomainSettingsConfig{HTTP3: &models.HTTP3Config{}}}
	dbDown := errors.New("database down")

	tests := []struct {
		name      string
		algorithm string
		stored    *models.DomainSettings
		storedErr error
		wantErr   error
	}{
		{name: "ML-DSA with HTTP/3 on", algorithm: "MLDSA", stored: on, wantErr: services.ErrHTTP3WithMLDSA},
		{name: "ML-DSA with HTTP/3 off", algorithm: "MLDSA", stored: off},
		{name: "ML-DSA without settings", algorithm: "MLDSA", storedErr: gorm.ErrRecordNotFound},
		{name: "ML-DSA with unreadable settings", algorithm: "MLDSA", storedErr: dbDown, wantErr: dbDown},
		{name: "RSA with HTTP/3 on", algorithm: "RSA", stored: on},
		{name: "ECDSA with HTTP/3 on", algorithm: "ECDSA", stored: on},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc, domainRepo, settingsRepo, k8sMock, certRepo, namespaceRepo := newTestDomainServiceForCerts()
			domain := &models.Domain{ID: uuid.New(), ProjectID: uuid.New(), Name: "my-domain"}
			certID := uuid.New()
			domainRepo.On("GetByID", domain.ID).Return(domain, nil)
			certRepo.On("GetByID", certID).Return(serverCertWithAlgorithm(certID, domain.ProjectID, tt.algorithm), nil)
			settingsRepo.On("GetByDomainID", domain.ID).Return(tt.stored, tt.storedErr).Maybe()
			if tt.wantErr == nil {
				domainRepo.On("Update", mock.AnythingOfType("*models.Domain")).Return(nil)
				expectSuccessfulApplyGateway(domainRepo, namespaceRepo, k8sMock, domain.ProjectID)
			}

			_, err := svc.AttachCertificate(domain.ID, certID, domain.ProjectID)

			if tt.wantErr == nil {
				require.NoError(t, err)
				k8sMock.AssertNumberOfCalls(t, "UpdateGateway", 1)
				return
			}
			require.ErrorIs(t, err, tt.wantErr)
			if errors.Is(tt.wantErr, services.ErrHTTP3WithMLDSA) {
				assert.EqualError(t, err, http3MLDSAMessage)
			}
			assert.Nil(t, domain.ManagedCertificateID)
			domainRepo.AssertNotCalled(t, "Update", mock.Anything)
			k8sMock.AssertNotCalled(t, "UpdateGateway", mock.Anything, mock.Anything, mock.Anything)
		})
	}
}

// Selecting a managed certificate's secret on update attaches it, so it is
// refused like AttachCertificate.
func TestDomainService_Update_HTTP3AndMLDSA(t *testing.T) {
	svc, domainRepo, settingsRepo, k8sMock, certRepo, _ := newTestDomainServiceForCerts()
	domain := &models.Domain{ID: uuid.New(), ProjectID: uuid.New(), Name: "my-domain", TLSSecretName: "byo"}
	certID := uuid.New()
	domainRepo.On("GetByID", domain.ID).Return(domain, nil)
	certRepo.On("GetByID", certID).Return(serverCertWithAlgorithm(certID, domain.ProjectID, "MLDSA"), nil)
	settingsRepo.On("GetByDomainID", domain.ID).Return(&models.DomainSettings{
		Config: models.DomainSettingsConfig{HTTP3: &models.HTTP3Config{Enabled: true}},
	}, nil)

	_, err := svc.Update(domain.ID, &services.UpdateDomainInput{TLSSecretName: "cert-" + certID.String()})

	require.ErrorIs(t, err, services.ErrHTTP3WithMLDSA)
	domainRepo.AssertNotCalled(t, "Update", mock.Anything)
	k8sMock.AssertNotCalled(t, "UpdateGateway", mock.Anything, mock.Anything, mock.Anything)
}

func TestUpdateDomainSettings_HTTP3AndMLDSA(t *testing.T) {
	http3 := &models.HTTP3Config{Enabled: true}
	timeout := &models.HTTP3Config{}
	on := &models.DomainSettings{Config: models.DomainSettingsConfig{HTTP3: http3}}
	dbDown := errors.New("database down")

	tests := []struct {
		name      string
		algorithm string // "" means no managed certificate
		http3     *models.HTTP3Config
		stored    *models.DomainSettings
		certErr   error
		wantErr   error
	}{
		{name: "turning HTTP/3 on with ML-DSA", algorithm: "MLDSA", http3: http3, stored: &models.DomainSettings{}, wantErr: services.ErrHTTP3WithMLDSA},
		{name: "keeping HTTP/3 on with ML-DSA", algorithm: "MLDSA", http3: http3, stored: on, wantErr: services.ErrHTTP3WithMLDSA},
		{name: "HTTP/3 off with ML-DSA", algorithm: "MLDSA", http3: timeout, stored: on},
		{name: "RSA", algorithm: "RSA", http3: http3, stored: &models.DomainSettings{}},
		{name: "ECDSA", algorithm: "ECDSA", http3: http3, stored: &models.DomainSettings{}},
		{name: "BYO secret", http3: http3, stored: &models.DomainSettings{}},
		{name: "unreadable certificate", algorithm: "MLDSA", http3: http3, stored: &models.DomainSettings{}, certErr: dbDown, wantErr: dbDown},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc, domainRepo, settingsRepo, k8sMock, certRepo, _ := newTestDomainServiceForCerts()
			domain := &models.Domain{ID: uuid.New(), ProjectID: uuid.New(), K8sGatewayName: "test-gw", Namespace: "ns"}
			if tt.algorithm != "" {
				certID := uuid.New()
				domain.ManagedCertificateID = &certID
				var cert *models.ManagedCertificate
				if tt.certErr == nil {
					cert = serverCertWithAlgorithm(certID, domain.ProjectID, tt.algorithm)
				}
				certRepo.On("GetByID", certID).Return(cert, tt.certErr).Maybe()
			}
			domainRepo.On("GetByID", domain.ID).Return(domain, nil)
			settingsRepo.On("GetByDomainID", domain.ID).Return(tt.stored, nil).Maybe()
			if tt.wantErr == nil {
				settingsRepo.On("Upsert", mock.Anything).Return(nil).Maybe()
				settingsRepo.On("DeleteByDomainID", domain.ID).Return(nil).Maybe()
				k8sMock.On("CreateClientTrafficPolicy", mock.Anything, domain.ProjectID, mock.Anything).Return(nil).Maybe()
				k8sMock.On("DeleteClientTrafficPolicy", mock.Anything, domain.ProjectID, "ns", "test-gw-ctp").Return(nil).Maybe()
				k8sMock.On("DeleteBackendTrafficPolicy", mock.Anything, domain.ProjectID, "ns", "test-gw-btp").Return(nil).Maybe()
				k8sMock.On("DeleteEnvoyExtensionPolicy", mock.Anything, domain.ProjectID, "ns", "test-gw-eep").Return(nil).Maybe()
				k8sMock.On("DeleteBackend", mock.Anything, domain.ProjectID, "ns", "test-gw-eep-extproc").Return(nil).Maybe()
			}

			_, _, err := svc.UpdateDomainSettings(domain.ID, &services.UpdateDomainSettingsInput{HTTP3: tt.http3})

			if tt.wantErr == nil {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, tt.wantErr)
			if errors.Is(tt.wantErr, services.ErrHTTP3WithMLDSA) {
				assert.ErrorIs(t, err, services.ErrInvalidDomainSettings)
				assert.Contains(t, err.Error(), http3MLDSAMessage)
			} else {
				assert.NotErrorIs(t, err, services.ErrInvalidDomainSettings)
			}
			settingsRepo.AssertNotCalled(t, "Upsert", mock.Anything)
			settingsRepo.AssertNotCalled(t, "DeleteByDomainID", mock.Anything)
			k8sMock.AssertNotCalled(t, "CreateClientTrafficPolicy", mock.Anything, mock.Anything, mock.Anything)
			k8sMock.AssertNotCalled(t, "DeleteClientTrafficPolicy", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
		})
	}
}

// The Gateway falls back to TLSSecretName when no certificate is attached, so a
// managed certificate's secret named there is served without the foreign key.
func TestUpdateDomainSettings_HTTP3AndMLDSASecretName(t *testing.T) {
	otherProject := uuid.New()
	dbDown := errors.New("database down")

	tests := []struct {
		name      string
		algorithm string
		status    models.ManagedCertStatus
		project   *uuid.UUID // nil means the domain's project
		certErr   error
		wantErr   error
	}{
		{name: "ML-DSA secret after detach", algorithm: "MLDSA", status: models.ManagedCertStatusReady, wantErr: services.ErrHTTP3WithMLDSA},
		{name: "ML-DSA secret, certificate issuing", algorithm: "MLDSA", status: models.ManagedCertStatusIssuing, wantErr: services.ErrHTTP3WithMLDSA},
		{name: "ML-DSA secret, certificate failed", algorithm: "MLDSA", status: models.ManagedCertStatusError, wantErr: services.ErrHTTP3WithMLDSA},
		{name: "RSA secret", algorithm: "RSA", status: models.ManagedCertStatusReady},
		{name: "another project's certificate", algorithm: "MLDSA", status: models.ManagedCertStatusReady, project: &otherProject},
		{name: "no such certificate", certErr: gorm.ErrRecordNotFound},
		{name: "unreadable certificate", certErr: dbDown, wantErr: dbDown},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc, domainRepo, settingsRepo, k8sMock, certRepo, _ := newTestDomainServiceForCerts()
			certID := uuid.New()
			domain := &models.Domain{ID: uuid.New(), ProjectID: uuid.New(), K8sGatewayName: "test-gw", Namespace: "ns", TLSSecretName: "cert-" + certID.String()}
			var cert *models.ManagedCertificate
			if tt.certErr == nil {
				cert = serverCertWithAlgorithm(certID, domain.ProjectID, tt.algorithm)
				cert.Status = tt.status
				if tt.project != nil {
					cert.ProjectID = *tt.project
				}
			}
			certRepo.On("GetByID", certID).Return(cert, tt.certErr)
			domainRepo.On("GetByID", domain.ID).Return(domain, nil)
			settingsRepo.On("GetByDomainID", domain.ID).Return(&models.DomainSettings{}, nil).Maybe()
			if tt.wantErr == nil {
				settingsRepo.On("Upsert", mock.Anything).Return(nil)
				k8sMock.On("CreateClientTrafficPolicy", mock.Anything, domain.ProjectID, mock.Anything).Return(nil)
				k8sMock.On("DeleteBackendTrafficPolicy", mock.Anything, domain.ProjectID, "ns", "test-gw-btp").Return(nil).Maybe()
				k8sMock.On("DeleteEnvoyExtensionPolicy", mock.Anything, domain.ProjectID, "ns", "test-gw-eep").Return(nil).Maybe()
				k8sMock.On("DeleteBackend", mock.Anything, domain.ProjectID, "ns", "test-gw-eep-extproc").Return(nil).Maybe()
			}

			_, _, err := svc.UpdateDomainSettings(domain.ID, &services.UpdateDomainSettingsInput{HTTP3: &models.HTTP3Config{Enabled: true}})

			if tt.wantErr == nil {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, tt.wantErr)
			settingsRepo.AssertNotCalled(t, "Upsert", mock.Anything)
			k8sMock.AssertNotCalled(t, "CreateClientTrafficPolicy", mock.Anything, mock.Anything, mock.Anything)
		})
	}
}

func TestDomainService_Update_HTTP3AndNotReadyMLDSA(t *testing.T) {
	svc, domainRepo, settingsRepo, k8sMock, certRepo, _ := newTestDomainServiceForCerts()
	domain := &models.Domain{ID: uuid.New(), ProjectID: uuid.New(), Name: "my-domain", TLSSecretName: "byo"}
	certID := uuid.New()
	cert := serverCertWithAlgorithm(certID, domain.ProjectID, "MLDSA")
	cert.Status = models.ManagedCertStatusIssuing
	domainRepo.On("GetByID", domain.ID).Return(domain, nil)
	certRepo.On("GetByID", certID).Return(cert, nil)
	settingsRepo.On("GetByDomainID", domain.ID).Return(&models.DomainSettings{
		Config: models.DomainSettingsConfig{HTTP3: &models.HTTP3Config{Enabled: true}},
	}, nil)

	_, err := svc.Update(domain.ID, &services.UpdateDomainInput{TLSSecretName: "cert-" + certID.String()})

	require.ErrorIs(t, err, services.ErrHTTP3WithMLDSA)
	domainRepo.AssertNotCalled(t, "Update", mock.Anything)
	k8sMock.AssertNotCalled(t, "UpdateGateway", mock.Anything, mock.Anything, mock.Anything)
}

// Detaching makes the Gateway serve TLSSecretName again.
func TestDomainService_DetachCertificate_HTTP3AndMLDSAFallback(t *testing.T) {
	on := &models.DomainSettings{Config: models.DomainSettingsConfig{HTTP3: &models.HTTP3Config{Enabled: true}}}
	off := &models.DomainSettings{}

	tests := []struct {
		name     string
		fallback string // key algorithm of the certificate TLSSecretName names; "" means a BYO secret
		stored   *models.DomainSettings
		wantErr  error
	}{
		{name: "ML-DSA fallback with HTTP/3 on", fallback: "MLDSA", stored: on, wantErr: services.ErrHTTP3WithMLDSA},
		{name: "ML-DSA fallback with HTTP/3 off", fallback: "MLDSA", stored: off},
		{name: "RSA fallback with HTTP/3 on", fallback: "RSA", stored: on},
		{name: "BYO fallback with HTTP/3 on", stored: on},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc, domainRepo, settingsRepo, k8sMock, certRepo, namespaceRepo := newTestDomainServiceForCerts()
			attached, fallbackID := uuid.New(), uuid.New()
			domain := &models.Domain{ID: uuid.New(), ProjectID: uuid.New(), Name: "my-domain", TLSSecretName: "byo", ManagedCertificateID: &attached}
			if tt.fallback != "" {
				domain.TLSSecretName = "cert-" + fallbackID.String()
				certRepo.On("GetByID", fallbackID).Return(serverCertWithAlgorithm(fallbackID, domain.ProjectID, tt.fallback), nil)
			}
			domainRepo.On("GetByID", domain.ID).Return(domain, nil)
			settingsRepo.On("GetByDomainID", domain.ID).Return(tt.stored, nil).Maybe()
			if tt.wantErr == nil {
				domainRepo.On("Update", mock.AnythingOfType("*models.Domain")).Return(nil)
				expectSuccessfulApplyGateway(domainRepo, namespaceRepo, k8sMock, domain.ProjectID)
			}

			_, err := svc.DetachCertificate(domain.ID, domain.ProjectID)

			if tt.wantErr == nil {
				require.NoError(t, err)
				assert.Nil(t, domain.ManagedCertificateID)
				return
			}
			require.ErrorIs(t, err, tt.wantErr)
			assert.EqualError(t, err, http3MLDSAMessage)
			assert.Equal(t, &attached, domain.ManagedCertificateID)
			domainRepo.AssertNotCalled(t, "Update", mock.Anything)
			k8sMock.AssertNotCalled(t, "UpdateGateway", mock.Anything, mock.Anything, mock.Anything)
		})
	}
}
