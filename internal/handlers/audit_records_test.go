package handlers_test

import (
	"errors"
	"net/http"
	"testing"

	"github.com/fastgateway-dev/backend-v2/internal/handlers"
	"github.com/fastgateway-dev/backend-v2/internal/mocks"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
)

// The project is gone when the entry is written, so an entry with its ID breaks
// the foreign key of audit_logs. It belongs in the system log.
func TestProjectHandler_Delete_IsRecordedInTheSystemLog(t *testing.T) {
	for _, tc := range []struct{ name, query, method string }{
		{"delete", "", "Delete"},
		{"force delete", "?force=true", "ForceDelete"},
	} {
		for _, auditErr := range []error{nil, errors.New("db error")} {
			t.Run(tc.name, func(t *testing.T) {
				projects := mocks.NewMockProjectService(t)
				audit := mocks.NewMockAuditService(t)
				h := handlers.NewProjectHandler(projects, audit, nil, nil)
				user := testUser()
				id := uuid.New()
				logged := captureLog(t)
				projects.On("GetByID", id).Return(&models.Project{ID: id, Name: "gone"}, nil).Once()
				projects.On(tc.method, id).Return(nil).Once()
				audit.On("LogAction", (*uuid.UUID)(nil), user, "delete", "project", &id, "gone",
					mock.Anything, mock.Anything, mock.Anything).Return(auditErr).Once()

				w := serveAudit(func(c *gin.Context) {
					c.Set("user", user)
					h.Delete(c)
					c.Writer.WriteHeaderNow()
				}, "DELETE", "/projects/"+id.String()+tc.query, "", gin.Param{Key: "projectId", Value: id.String()})

				assert.Equal(t, http.StatusNoContent, w.Code)
				if auditErr == nil {
					assert.Empty(t, logged.String())
				} else {
					assert.Contains(t, logged.String(), id.String())
					assert.Contains(t, logged.String(), "db error")
				}
			})
		}
	}
}

// A header value can be a shared secret, and the audit log can be exported.
func TestClientHandler_AddHeader_DoesNotRecordTheValues(t *testing.T) {
	clientService := mocks.NewMockClientService(t)
	audit := mocks.NewMockAuditService(t)
	h := handlers.NewClientHandler(clientService, audit, permsFor(mocks.NewMockTeamRepository(t)))
	user := testUser()
	id := uuid.New()
	clientService.On("GetByID", id).Return(&models.Client{ID: id, Name: "partner"}, nil).Once()
	clientService.On("AddHeader", id, mock.Anything, user.ID).Return(&models.ClientHeader{}, nil).Once()
	audit.On("LogAction", (*uuid.UUID)(nil), user, "add_header", "client", &id, "partner",
		models.AuditDetails{"headerName": "X-Partner-Key", "valueCount": 2}, mock.Anything, mock.Anything).Return(nil).Once()

	w := serveAudit(func(c *gin.Context) {
		c.Set("user", user)
		h.AddHeader(c)
	}, "POST", "/clients/x/headers", `{"name":"X-Partner-Key","values":["s3cret-one","s3cret-two"]}`,
		gin.Param{Key: "clientId", Value: id.String()})

	assert.Equal(t, http.StatusCreated, w.Code)
}

func TestNewAuditHandler_PanicsWithoutItsService(t *testing.T) {
	assert.PanicsWithValue(t, "handlers.NewAuditHandler: missing required dependency: AuditService",
		func() { handlers.NewAuditHandler(nil) })
}
