package handlers_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"

	"github.com/fastgateway-dev/backend-v2/internal/config"
	"github.com/fastgateway-dev/backend-v2/internal/handlers"
	"github.com/fastgateway-dev/backend-v2/internal/mocks"
	"github.com/fastgateway-dev/backend-v2/internal/services"
)

func TestCertificateIssuerHandler_Create_InvalidKeySpec_BadRequest(t *testing.T) {
	repo := new(mocks.MockCertificateIssuerRepository)
	applier := new(mocks.MockCertInfraApplier)
	applier.On("Namespace").Return("fastgateway-system")
	cfg := &config.Config{}
	dnsSvc := services.NewDNSCredentialService(services.DNSCredentialServiceDeps{Repo: new(mocks.MockDNSProviderCredentialRepository), Config: cfg, IssuerRepo: repo, ZoneRepo: new(mocks.MockDNSHostedZoneRepository)})
	h := handlers.NewCertificateIssuerHandler(services.NewCertificateIssuerService(services.CertificateIssuerServiceDeps{
		Repo: repo, DNSCreds: dnsSvc, ControlPlane: applier, Config: cfg, ManagedCertRepo: new(mocks.MockManagedCertificateRepository),
	}))

	router := gin.New()
	router.POST("/certificate-issuers", func(c *gin.Context) {
		c.Set("user", testUser())
		h.Create(c)
	})

	body, _ := json.Marshal(services.CreateIssuerInput{
		Type: "self_signed_ca", Name: "root", CommonName: "FGW Root", KeyAlgorithm: "Ed25519",
	})
	w := httptest.NewRecorder()
	req, _ := http.NewRequest("POST", "/certificate-issuers", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.JSONEq(t, `{"error":"unsupported key algorithm \"Ed25519\": use RSA, ECDSA or MLDSA"}`, w.Body.String())
	repo.AssertNotCalled(t, "Create", mock.Anything)
}
