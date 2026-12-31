package handlers_test

import (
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
)

// Deletes that refuse while children remain answer 409; deletes whose
// cluster cleanup failed (the entity is kept for a retry) answer 502.

func serveDomainDelete(t *testing.T, deleteErr error) int {
	t.Helper()
	mockDomain := new(mocks.MockDomainService)
	h := handlers.NewDomainHandler(mockDomain, new(mocks.MockAuditService), domainPermChecker(), nil)
	domainID := uuid.New()
	mockDomain.On("GetByID", domainID).Return(&models.Domain{ID: domainID, Hostname: "x.example.com"}, nil)
	mockDomain.On("Delete", domainID).Return(deleteErr)

	router := gin.New()
	router.DELETE("/projects/:projectId/domains/:domainId", func(c *gin.Context) {
		c.Set("user", testUser())
		h.Delete(c)
	})
	w := httptest.NewRecorder()
	req, _ := http.NewRequest("DELETE", "/projects/"+uuid.NewString()+"/domains/"+domainID.String(), nil)
	router.ServeHTTP(w, req)
	return w.Code
}

func TestDomainHandler_Delete_HasRoutes_Returns409(t *testing.T) {
	assert.Equal(t, http.StatusConflict, serveDomainDelete(t, services.ErrDomainHasRoutes))
}

func TestDomainHandler_Delete_ClusterCleanupFailure_Returns502(t *testing.T) {
	err := fmt.Errorf("%w: Gateway: boom", services.ErrClusterCleanup)
	assert.Equal(t, http.StatusBadGateway, serveDomainDelete(t, err))
}

func serveProjectDelete(t *testing.T, user *models.User, query string, setup func(*mocks.MockProjectService, uuid.UUID)) (int, *mocks.MockProjectService, *mocks.MockAuditService) {
	t.Helper()
	mockProject := new(mocks.MockProjectService)
	mockAudit := new(mocks.MockAuditService)
	h := handlers.NewProjectHandler(mockProject, mockAudit, new(mocks.MockKubernetesService), nil)
	projectID := uuid.New()
	mockProject.On("GetByID", projectID).Return(&models.Project{ID: projectID, Name: "p"}, nil)
	mockAudit.On("LogAction", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(nil).Maybe()
	setup(mockProject, projectID)

	router := gin.New()
	router.DELETE("/projects/:projectId", func(c *gin.Context) {
		c.Set("user", user)
		h.Delete(c)
	})
	w := httptest.NewRecorder()
	req, _ := http.NewRequest("DELETE", "/projects/"+projectID.String()+query, nil)
	router.ServeHTTP(w, req)
	return w.Code, mockProject, mockAudit
}

func TestProjectHandler_Delete_NotEmpty_Returns409(t *testing.T) {
	code, _, _ := serveProjectDelete(t, testUser(), "", func(m *mocks.MockProjectService, id uuid.UUID) {
		m.On("Delete", id).Return(fmt.Errorf("%w (domains: 1, streams: 0, certificates: 0)", services.ErrProjectNotEmpty))
	})
	assert.Equal(t, http.StatusConflict, code)
}

// TestProjectHandler_Delete_ForceRequiresOwner: force abandons whatever the
// project deployed, so a project admin who is not the system owner is
// refused before anything is deleted.
func TestProjectHandler_Delete_ForceRequiresOwner(t *testing.T) {
	admin := testUser()
	admin.Role = models.UserRoleUser
	code, m, _ := serveProjectDelete(t, admin, "?force=true", func(*mocks.MockProjectService, uuid.UUID) {})
	assert.Equal(t, http.StatusForbidden, code)
	m.AssertNotCalled(t, "ForceDelete", mock.Anything)
	m.AssertNotCalled(t, "Delete", mock.Anything)
}

func TestProjectHandler_Delete_ForceByOwner_SkipsGuardAndAudits(t *testing.T) {
	code, m, audit := serveProjectDelete(t, testUser(), "?force=true", func(m *mocks.MockProjectService, id uuid.UUID) {
		m.On("ForceDelete", id).Return(nil)
	})
	assert.Equal(t, http.StatusNoContent, code)
	m.AssertNotCalled(t, "Delete", mock.Anything)
	audit.AssertCalled(t, "LogAction", mock.Anything, mock.Anything, "delete", "project", mock.Anything, mock.Anything,
		mock.MatchedBy(func(d models.AuditDetails) bool { return d["force"] == true }), mock.Anything, mock.Anything)
}
