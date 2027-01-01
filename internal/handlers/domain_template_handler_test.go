package handlers_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/fastgateway-dev/backend-v2/internal/handlers"
	"github.com/fastgateway-dev/backend-v2/internal/mocks"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/services"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

func TestDomainTemplateHandler_List_Success(t *testing.T) {
	mockDT := new(mocks.MockDomainTemplateService)
	mockAudit := new(mocks.MockAuditService)
	mockDomainLister := new(mocks.MockTemplateDomainLister)
	h := handlers.NewDomainTemplateHandler(mockDT, mockAudit, mockDomainLister)

	projectID := uuid.New()
	templates := []models.DomainTemplate{
		{ID: uuid.New(), ProjectID: projectID, Name: "template1"},
		{ID: uuid.New(), ProjectID: projectID, Name: "template2"},
	}
	mockDT.On("ListByProjectID", projectID, 1, 20, "").Return(templates, int64(2), nil)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request, _ = http.NewRequest("GET", "/projects/"+projectID.String()+"/domain-templates", nil)
	c.Params = gin.Params{{Key: "projectId", Value: projectID.String()}}

	h.List(c)

	assert.Equal(t, http.StatusOK, w.Code)
	var resp map[string]interface{}
	json.Unmarshal(w.Body.Bytes(), &resp)
	data := resp["data"].([]interface{})
	assert.Len(t, data, 2)
	mockDT.AssertExpectations(t)
}

func TestDomainTemplateHandler_List_CapabilityPassedThrough(t *testing.T) {
	mockDT := new(mocks.MockDomainTemplateService)
	h := handlers.NewDomainTemplateHandler(mockDT, new(mocks.MockAuditService), new(mocks.MockTemplateDomainLister))

	projectID := uuid.New()
	mockDT.On("ListByProjectID", projectID, 1, 20, "stream").Return([]models.DomainTemplate{}, int64(0), nil)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request, _ = http.NewRequest("GET", "/projects/"+projectID.String()+"/domain-templates?capability=stream", nil)
	c.Params = gin.Params{{Key: "projectId", Value: projectID.String()}}

	h.List(c)

	assert.Equal(t, http.StatusOK, w.Code)
	mockDT.AssertExpectations(t)
}

func TestDomainTemplateHandler_List_InvalidCapability(t *testing.T) {
	mockDT := new(mocks.MockDomainTemplateService)
	h := handlers.NewDomainTemplateHandler(mockDT, new(mocks.MockAuditService), new(mocks.MockTemplateDomainLister))

	projectID := uuid.New()
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request, _ = http.NewRequest("GET", "/projects/"+projectID.String()+"/domain-templates?capability=bogus", nil)
	c.Params = gin.Params{{Key: "projectId", Value: projectID.String()}}

	h.List(c)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	mockDT.AssertNotCalled(t, "ListByProjectID", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
}

func TestDomainTemplateHandler_Get_Success(t *testing.T) {
	mockDT := new(mocks.MockDomainTemplateService)
	mockAudit := new(mocks.MockAuditService)
	mockDomainLister := new(mocks.MockTemplateDomainLister)
	h := handlers.NewDomainTemplateHandler(mockDT, mockAudit, mockDomainLister)

	dtID := uuid.New()
	dt := &models.DomainTemplate{ID: dtID, Name: "template1"}
	mockDT.On("GetByID", dtID).Return(dt, nil)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request, _ = http.NewRequest("GET", "/domain-templates/"+dtID.String(), nil)
	c.Params = gin.Params{{Key: "domainTemplateId", Value: dtID.String()}}

	h.Get(c)

	assert.Equal(t, http.StatusOK, w.Code)
	mockDT.AssertExpectations(t)
}

func TestDomainTemplateHandler_Get_InvalidID(t *testing.T) {
	mockDT := new(mocks.MockDomainTemplateService)
	mockAudit := new(mocks.MockAuditService)
	mockDomainLister := new(mocks.MockTemplateDomainLister)
	h := handlers.NewDomainTemplateHandler(mockDT, mockAudit, mockDomainLister)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request, _ = http.NewRequest("GET", "/domain-templates/invalid", nil)
	c.Params = gin.Params{{Key: "domainTemplateId", Value: "invalid"}}

	h.Get(c)

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestDomainTemplateHandler_Create_Success(t *testing.T) {
	mockDT := new(mocks.MockDomainTemplateService)
	mockAudit := new(mocks.MockAuditService)
	mockDomainLister := new(mocks.MockTemplateDomainLister)
	h := handlers.NewDomainTemplateHandler(mockDT, mockAudit, mockDomainLister)

	user := testUser()
	projectID := uuid.New()
	dt := &models.DomainTemplate{ID: uuid.New(), ProjectID: projectID, Name: "new-template"}
	mockDT.On("Create", projectID, mock.AnythingOfType("*services.CreateDomainTemplateInput"), user.ID).Return(dt, nil)
	mockAudit.On("LogAction", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(nil)

	body, _ := json.Marshal(map[string]any{
		"name":         "new-template",
		"exposureType": "public",
		"listeners": []map[string]any{
			{"name": "https", "protocol": "HTTPS", "port": 443, "tlsMode": "Terminate"},
		},
	})
	router := gin.New()
	router.POST("/projects/:projectId/domain-templates", func(c *gin.Context) {
		c.Set("user", user)
		h.Create(c)
	})

	w := httptest.NewRecorder()
	req, _ := http.NewRequest("POST", "/projects/"+projectID.String()+"/domain-templates", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusCreated, w.Code)
	mockDT.AssertExpectations(t)
}

func TestDomainTemplateHandler_Create_NoListener_BadRequest(t *testing.T) {
	mockDT := new(mocks.MockDomainTemplateService)
	mockAudit := new(mocks.MockAuditService)
	mockDomainLister := new(mocks.MockTemplateDomainLister)
	h := handlers.NewDomainTemplateHandler(mockDT, mockAudit, mockDomainLister)

	user := testUser()
	projectID := uuid.New()
	mockDT.On("Create", projectID, mock.AnythingOfType("*services.CreateDomainTemplateInput"), user.ID).Return(nil, services.ErrNoListener)

	body, _ := json.Marshal(map[string]interface{}{
		"name":         "new-template",
		"exposureType": "ClusterIP",
		"listeners":    []map[string]any{},
	})
	router := gin.New()
	router.POST("/projects/:projectId/domain-templates", func(c *gin.Context) {
		c.Set("user", user)
		h.Create(c)
	})

	w := httptest.NewRecorder()
	req, _ := http.NewRequest("POST", "/projects/"+projectID.String()+"/domain-templates", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), services.ErrNoListener.Error())
}

func TestDomainTemplateHandler_Delete_Success(t *testing.T) {
	mockDT := new(mocks.MockDomainTemplateService)
	mockAudit := new(mocks.MockAuditService)
	mockDomainLister := new(mocks.MockTemplateDomainLister)
	h := handlers.NewDomainTemplateHandler(mockDT, mockAudit, mockDomainLister)

	user := testUser()
	projectID := uuid.New()
	dtID := uuid.New()
	dt := &models.DomainTemplate{ID: dtID, Name: "to-delete"}
	mockDT.On("GetByID", dtID).Return(dt, nil)
	mockDT.On("Delete", dtID).Return(nil)
	mockAudit.On("LogAction", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(nil)

	router := gin.New()
	router.DELETE("/projects/:projectId/domain-templates/:domainTemplateId", func(c *gin.Context) {
		c.Set("user", user)
		h.Delete(c)
	})

	w := httptest.NewRecorder()
	req, _ := http.NewRequest("DELETE", "/projects/"+projectID.String()+"/domain-templates/"+dtID.String(), nil)
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusNoContent, w.Code)
	mockDT.AssertExpectations(t)
}

// TestDomainTemplateHandler_Delete_InUse_Returns409 verifies the in-use guard
// surfaces as a 409 (caller-fixable conflict) rather than a 500.
func TestDomainTemplateHandler_Delete_InUse_Returns409(t *testing.T) {
	mockDT := new(mocks.MockDomainTemplateService)
	mockAudit := new(mocks.MockAuditService)
	mockDomainLister := new(mocks.MockTemplateDomainLister)
	h := handlers.NewDomainTemplateHandler(mockDT, mockAudit, mockDomainLister)

	user := testUser()
	projectID := uuid.New()
	dtID := uuid.New()
	dt := &models.DomainTemplate{ID: dtID, Name: "in-use"}
	mockDT.On("GetByID", dtID).Return(dt, nil)
	mockDT.On("Delete", dtID).Return(fmt.Errorf("%w: 2 domain(s)", services.ErrDomainTemplateInUse))

	router := gin.New()
	router.DELETE("/projects/:projectId/domain-templates/:domainTemplateId", func(c *gin.Context) {
		c.Set("user", user)
		h.Delete(c)
	})

	w := httptest.NewRecorder()
	req, _ := http.NewRequest("DELETE", "/projects/"+projectID.String()+"/domain-templates/"+dtID.String(), nil)
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusConflict, w.Code)
	mockDT.AssertExpectations(t)
	// Audit log must NOT be written for a rejected delete.
	mockAudit.AssertNotCalled(t, "LogAction", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything)
}

func TestDomainTemplateHandler_Delete_ClusterFailureIs502(t *testing.T) {
	mockDT := new(mocks.MockDomainTemplateService)
	mockAudit := new(mocks.MockAuditService)
	mockDomainLister := new(mocks.MockTemplateDomainLister)
	h := handlers.NewDomainTemplateHandler(mockDT, mockAudit, mockDomainLister)

	user := testUser()
	projectID := uuid.New()
	dtID := uuid.New()
	dt := &models.DomainTemplate{ID: dtID, Name: "in-use"}
	mockDT.On("GetByID", dtID).Return(dt, nil)
	mockDT.On("Delete", dtID).Return(fmt.Errorf("%w: connection refused", services.ErrClusterCleanup))

	router := gin.New()
	router.DELETE("/projects/:projectId/domain-templates/:domainTemplateId", func(c *gin.Context) {
		c.Set("user", user)
		h.Delete(c)
	})

	w := httptest.NewRecorder()
	req, _ := http.NewRequest("DELETE", "/projects/"+projectID.String()+"/domain-templates/"+dtID.String(), nil)
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusBadGateway, w.Code)
	mockDT.AssertExpectations(t)
	// Audit log must NOT be written for a rejected delete.
	mockAudit.AssertNotCalled(t, "LogAction", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything)
}

func TestDomainTemplateHandler_Update_Success(t *testing.T) {
	mockDT := new(mocks.MockDomainTemplateService)
	mockAudit := new(mocks.MockAuditService)
	mockDomainLister := new(mocks.MockTemplateDomainLister)
	h := handlers.NewDomainTemplateHandler(mockDT, mockAudit, mockDomainLister)

	user := testUser()
	projectID := uuid.New()
	dtID := uuid.New()
	dt := &models.DomainTemplate{ID: dtID, Name: "updated-template"}
	mockDT.On("Update", dtID, mock.AnythingOfType("*services.UpdateDomainTemplateInput")).Return(dt, nil)
	mockAudit.On("LogAction", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(nil)

	body, _ := json.Marshal(map[string]string{"description": "updated description"})

	router := gin.New()
	router.PUT("/projects/:projectId/domain-templates/:domainTemplateId", func(c *gin.Context) {
		c.Set("user", user)
		h.Update(c)
	})

	w := httptest.NewRecorder()
	req, _ := http.NewRequest("PUT", "/projects/"+projectID.String()+"/domain-templates/"+dtID.String(), bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
	mockDT.AssertExpectations(t)
}

func TestDomainTemplateHandler_GetManifests_Success(t *testing.T) {
	mockDT := new(mocks.MockDomainTemplateService)
	mockAudit := new(mocks.MockAuditService)
	mockDomainLister := new(mocks.MockTemplateDomainLister)
	h := handlers.NewDomainTemplateHandler(mockDT, mockAudit, mockDomainLister)

	dtID := uuid.New()
	manifests := &services.DomainTemplateManifests{
		GatewayClassYaml: "apiVersion: gateway.networking.k8s.io/v1",
		EnvoyProxyYaml:   "apiVersion: gateway.envoyproxy.io/v1alpha1",
	}
	mockDT.On("GetManifests", dtID).Return(manifests, nil)

	router := gin.New()
	router.GET("/domain-templates/:domainTemplateId/manifests", func(c *gin.Context) {
		h.GetManifests(c)
	})

	w := httptest.NewRecorder()
	req, _ := http.NewRequest("GET", "/domain-templates/"+dtID.String()+"/manifests", nil)
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
	mockDT.AssertExpectations(t)
}

func TestDomainTemplateHandler_GetManifests_InvalidID(t *testing.T) {
	mockDT := new(mocks.MockDomainTemplateService)
	mockAudit := new(mocks.MockAuditService)
	mockDomainLister := new(mocks.MockTemplateDomainLister)
	h := handlers.NewDomainTemplateHandler(mockDT, mockAudit, mockDomainLister)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request, _ = http.NewRequest("GET", "/domain-templates/bad-id/manifests", nil)
	c.Params = gin.Params{{Key: "domainTemplateId", Value: "bad-id"}}

	h.GetManifests(c)

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestDomainTemplateHandler_PreviewChanges_Success(t *testing.T) {
	mockDT := new(mocks.MockDomainTemplateService)
	mockAudit := new(mocks.MockAuditService)
	mockDomainLister := new(mocks.MockTemplateDomainLister)
	h := handlers.NewDomainTemplateHandler(mockDT, mockAudit, mockDomainLister)

	user := testUser()
	dtID := uuid.New()
	result := &services.DomainTemplatePreviewResult{
		CurrentEnvoyProxyYaml:  "current-yaml",
		ProposedEnvoyProxyYaml: "proposed-yaml",
	}
	mockDT.On("PreviewChanges", dtID, mock.AnythingOfType("*services.UpdateDomainTemplateInput"), user.ID, mock.AnythingOfType("*services.PreviewChangesOptions")).Return(result, nil)

	body, _ := json.Marshal(map[string]interface{}{
		"description": "new description",
	})

	router := gin.New()
	router.POST("/domain-templates/:domainTemplateId/preview", func(c *gin.Context) {
		c.Set("user", user)
		h.PreviewChanges(c)
	})

	w := httptest.NewRecorder()
	req, _ := http.NewRequest("POST", "/domain-templates/"+dtID.String()+"/preview", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
	mockDT.AssertExpectations(t)
}

func TestDomainTemplateHandler_Update_PortCollisionIs409(t *testing.T) {
	mockDT := new(mocks.MockDomainTemplateService)
	h := handlers.NewDomainTemplateHandler(mockDT, new(mocks.MockAuditService), new(mocks.MockTemplateDomainLister))

	user := testUser()
	projectID, dtID := uuid.New(), uuid.New()
	mockDT.On("Update", dtID, mock.AnythingOfType("*services.UpdateDomainTemplateInput")).
		Return(nil, fmt.Errorf("%w: TCP/443", services.ErrPortCollision))

	body, _ := json.Marshal(map[string]any{"listeners": []map[string]any{{"name": "https", "protocol": "HTTPS", "port": 443}}})
	router := gin.New()
	router.PUT("/projects/:projectId/domain-templates/:domainTemplateId", func(c *gin.Context) { c.Set("user", user); h.Update(c) })

	w := httptest.NewRecorder()
	req, _ := http.NewRequest("PUT", "/projects/"+projectID.String()+"/domain-templates/"+dtID.String(), bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusConflict, w.Code)
}

// A config the cluster rejects is the caller's to fix (422); a cluster that
// doesn't answer is not (502). Neither may look like a successful save.
func TestDomainTemplateHandler_Update_ClusterFailureStatus(t *testing.T) {
	invalid := k8serrors.NewInvalid(schema.GroupKind{Group: "gateway.envoyproxy.io", Kind: "EnvoyProxy"}, "tmpl-config", nil)
	for name, tc := range map[string]struct {
		cause error
		want  int
	}{
		"rejected config":     {invalid, http.StatusUnprocessableEntity},
		"unreachable cluster": {errors.New("connection refused"), http.StatusBadGateway},
	} {
		t.Run(name, func(t *testing.T) {
			mockDT := new(mocks.MockDomainTemplateService)
			h := handlers.NewDomainTemplateHandler(mockDT, new(mocks.MockAuditService), new(mocks.MockTemplateDomainLister))
			dtID := uuid.New()
			mockDT.On("Update", dtID, mock.AnythingOfType("*services.UpdateDomainTemplateInput")).
				Return(nil, fmt.Errorf("%w: %w", services.ErrTemplateNotApplied, tc.cause))

			router := gin.New()
			router.PATCH("/projects/:projectId/domain-templates/:domainTemplateId", func(c *gin.Context) { c.Set("user", testUser()); h.Update(c) })
			w := httptest.NewRecorder()
			req, _ := http.NewRequest("PATCH", "/projects/"+uuid.NewString()+"/domain-templates/"+dtID.String(), bytes.NewReader([]byte(`{"description":"x"}`)))
			req.Header.Set("Content-Type", "application/json")
			router.ServeHTTP(w, req)

			assert.Equal(t, tc.want, w.Code)
			assert.Contains(t, w.Body.String(), services.ErrTemplateNotApplied.Error())
		})
	}
}
