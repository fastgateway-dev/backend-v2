package handlers_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/fastgateway-dev/backend-v2/internal/handlers"
	"github.com/fastgateway-dev/backend-v2/internal/mocks"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
)

// serveAudit calls one audit handler method.
func serveAudit(handle gin.HandlerFunc, method, target, body string, params ...gin.Param) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(method, target, strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Params = params
	handle(c)
	return w
}

func TestAuditHandler_ListSystem(t *testing.T) {
	audit := mocks.NewMockAuditService(t)
	h := handlers.NewAuditHandler(audit)
	userID := uuid.New()
	logs := []models.AuditLog{{ID: uuid.MustParse("00000000-0000-0000-0000-000000000001"), Username: "ana"}}

	audit.On("ListSystem", 1, 20, "", "", (*uuid.UUID)(nil)).Return(logs, int64(41), nil).Once()
	w := serveAudit(h.ListSystem, "GET", "/settings/audit?userId=not-a-uuid", "")
	assert.Equal(t, http.StatusOK, w.Code)
	assert.JSONEq(t, `{
		"data": [{"id":"00000000-0000-0000-0000-000000000001","username":"ana","action":"","resourceType":"","createdAt":"0001-01-01T00:00:00Z"}],
		"pagination": {"page":1,"limit":20,"total":41,"totalPages":3}
	}`, w.Body.String())

	audit.On("ListSystem", 2, 10, "user", "sign_in", &userID).Return(logs, int64(1), nil).Once()
	w = serveAudit(h.ListSystem, "GET", "/settings/audit?page=2&limit=10&resourceType=user&action=sign_in&userId="+userID.String(), "")
	assert.Equal(t, http.StatusOK, w.Code)

	audit.On("ListSystem", 1, 20, "", "", (*uuid.UUID)(nil)).Return(nil, int64(0), errors.New("db error")).Once()
	w = serveAudit(h.ListSystem, "GET", "/settings/audit", "")
	assert.Equal(t, http.StatusInternalServerError, w.Code)
}

// The frontend reads both exports with the same code.
func TestAuditHandler_ExportSystem_MatchesTheProjectExport(t *testing.T) {
	audit := mocks.NewMockAuditService(t)
	h := handlers.NewAuditHandler(audit)
	projectID, userID, resourceID := uuid.New(), uuid.New(), uuid.MustParse("00000000-0000-0000-0000-000000000002")
	logs := []models.AuditLog{{
		Username: "ana", Action: "sign_in", ResourceType: "user", ResourceName: "ana, b",
		ResourceID: &resourceID, IPAddress: "192.0.2.7", Details: models.AuditDetails{"method": "oidc"},
		CreatedAt: time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC),
	}}
	audit.On("ExportSystem", "user", "sign_in", &userID).Return(logs, nil).Once()
	audit.On("ExportByProjectID", projectID, "user", "sign_in", &userID).Return(logs, nil).Once()
	query := "?resourceType=user&action=sign_in&userId=" + userID.String()

	system := serveAudit(h.ExportSystem, "GET", "/settings/audit/export"+query, "")
	project := serveAudit(h.Export, "GET", "/export"+query, "", gin.Param{Key: "projectId", Value: projectID.String()})

	assert.Equal(t, http.StatusOK, system.Code)
	assert.Equal(t, "Timestamp,Username,Action,Resource Type,Resource Name,Resource ID,IP Address,Details\n"+
		`2027-01-01T10:00:00Z,ana,sign_in,user,"ana, b",00000000-0000-0000-0000-000000000002,192.0.2.7,"{""method"":""oidc""}"`+"\n",
		system.Body.String())
	assert.Equal(t, project.Body.String(), system.Body.String())
	assert.Equal(t, project.Header(), system.Header())
}

func TestAuditHandler_ExportSystem_ServiceError(t *testing.T) {
	audit := mocks.NewMockAuditService(t)
	audit.On("ExportSystem", "", "", (*uuid.UUID)(nil)).Return(nil, errors.New("db error")).Once()

	w := serveAudit(handlers.NewAuditHandler(audit).ExportSystem, "GET", "/settings/audit/export", "")

	assert.Equal(t, http.StatusInternalServerError, w.Code)
}

func TestAuditHandler_CleanupSystem(t *testing.T) {
	audit := mocks.NewMockAuditService(t)
	h := handlers.NewAuditHandler(audit)

	audit.On("CleanupSystemOlderThan", 1).Return(int64(15), nil).Once()
	audit.On("LogAction", mock.Anything, mock.Anything, "delete", "audit_log", mock.Anything,
		mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(nil).Once()
	w := serveAudit(h.CleanupSystem, "DELETE", "/settings/audit/cleanup", `{"days":1}`)
	assert.Equal(t, http.StatusOK, w.Code)
	assert.JSONEq(t, `{"deleted":15,"message":"Deleted 15 audit logs older than 1 days"}`, w.Body.String())

	audit.On("CleanupSystemOlderThan", 30).Return(int64(0), errors.New("db error")).Once()
	w = serveAudit(h.CleanupSystem, "DELETE", "/settings/audit/cleanup", `{"days":30}`)
	assert.Equal(t, http.StatusInternalServerError, w.Code)
}

// The mock has no expectations, so reaching the service fails the test.
func TestAuditHandler_CleanupSystem_RefusesWhatTheProjectRouteRefuses(t *testing.T) {
	h := handlers.NewAuditHandler(mocks.NewMockAuditService(t))
	projectID := gin.Param{Key: "projectId", Value: uuid.NewString()}

	for _, body := range []string{"", "{}", `{"days":0}`, `{"days":-1}`, `{"days":"30"}`, `{"days":1.5}`, `{"days":null}`, "not json"} {
		t.Run(body, func(t *testing.T) {
			system := serveAudit(h.CleanupSystem, "DELETE", "/settings/audit/cleanup", body)
			project := serveAudit(h.Cleanup, "DELETE", "/cleanup", body, projectID)

			assert.Equal(t, http.StatusBadRequest, system.Code)
			assert.Equal(t, project.Code, system.Code)
			assert.Equal(t, project.Body.String(), system.Body.String())
		})
	}
}
