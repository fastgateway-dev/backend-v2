package handlers_test

import (
	"encoding/csv"
	"errors"
	"fmt"
	"math"
	"net/http"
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
	"github.com/stretchr/testify/require"
)

// A spreadsheet runs a cell that starts like a formula, and this text comes from
// people and from outside.
func TestAuditHandler_Export_DefusesFormulas(t *testing.T) {
	for _, tc := range []struct{ value, want string }{
		{"=1+1", "'=1+1"},
		{"+1", "'+1"},
		{"-1", "'-1"},
		{"@SUM(A1)", "'@SUM(A1)"},
		{"\t=1", "'\t=1"},
		{"\r=1", "'\r=1"},
		{"ana=1", "ana=1"},
		{"é", "é"},
		{"", ""},
	} {
		audit := mocks.NewMockAuditService(t)
		h := handlers.NewAuditHandler(audit)
		logs := []models.AuditLog{{
			Username: tc.value, Action: tc.value, ResourceType: tc.value, ResourceName: tc.value,
			IPAddress: "192.0.2.7", CreatedAt: time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC),
		}}
		projectID := uuid.New()
		audit.On("ExportSystem", "", "", (*uuid.UUID)(nil)).Return(logs, nil).Once()
		audit.On("ExportByProjectID", projectID, "", "", (*uuid.UUID)(nil)).Return(logs, nil).Once()

		for _, w := range []string{
			serveAudit(h.ExportSystem, "GET", "/export", "").Body.String(),
			serveAudit(h.Export, "GET", "/export", "", gin.Param{Key: "projectId", Value: projectID.String()}).Body.String(),
		} {
			rows, err := csv.NewReader(strings.NewReader(w)).ReadAll()
			require.NoError(t, err)
			require.Len(t, rows, 2)
			assert.Equal(t, []string{"2027-01-01T10:00:00Z", tc.want, tc.want, tc.want, tc.want, "", "192.0.2.7", ""}, rows[1])
		}
	}
}

func TestAuditHandler_List_BoundsThePage(t *testing.T) {
	for _, tc := range []struct {
		query       string
		page, limit int
	}{
		{"", 1, 20},
		{"?page=3&limit=50", 3, 50},
		{"?limit=100", 1, 100},
		{"?limit=101", 1, 100},
		{"?limit=0", 1, 20},
		{"?limit=-1", 1, 20},
		{"?limit=abc", 1, 20},
		{"?limit=", 1, 20},
		{"?page=0", 1, 20},
		{"?page=-2", 1, 20},
		{"?page=abc", 1, 20},
		{"?page=99999999999999999999", math.MaxInt32, 20},
		{"?page=-99999999999999999999", 1, 20},
		{"?page=9223372036854775807", math.MaxInt32, 20},
		{"?page=2147483647", math.MaxInt32, 20},
		{"?limit=99999999999999999999", 1, 100},
	} {
		t.Run(tc.query, func(t *testing.T) {
			audit := mocks.NewMockAuditService(t)
			h := handlers.NewAuditHandler(audit)
			projectID := uuid.New()
			audit.On("ListSystem", tc.page, tc.limit, "", "", (*uuid.UUID)(nil)).Return(nil, int64(101), nil).Once()
			audit.On("ListByProjectID", projectID, tc.page, tc.limit, "", "", (*uuid.UUID)(nil)).Return(nil, int64(101), nil).Once()

			system := serveAudit(h.ListSystem, "GET", "/audit"+tc.query, "")
			project := serveAudit(h.List, "GET", "/audit"+tc.query, "", gin.Param{Key: "projectId", Value: projectID.String()})

			assert.Equal(t, http.StatusOK, system.Code)
			assert.Equal(t, system.Body.String(), project.Body.String())
			assert.JSONEq(t, fmt.Sprintf(`{"data":null,"pagination":{"page":%d,"limit":%d,"total":101,"totalPages":%d}}`,
				tc.page, tc.limit, (101+tc.limit-1)/tc.limit), system.Body.String())
		})
	}
}

func TestAuditHandler_Cleanup_IsRecordedInTheLogItCleaned(t *testing.T) {
	projectID := uuid.New()
	user := &models.User{ID: uuid.New(), Username: "owner"}

	for _, log := range []struct {
		name      string
		projectID *uuid.UUID
		method    string
		args      []any
	}{
		{"project", &projectID, "CleanupOlderThan", []any{projectID, 30}},
		{"system", nil, "CleanupSystemOlderThan", []any{30}},
	} {
		for _, tc := range []struct {
			name                 string
			deleted              int64
			cleanupErr, auditErr error
			status               int
		}{
			{name: "deleted some", deleted: 5, status: http.StatusOK},
			{name: "deleted nothing", status: http.StatusOK},
			{name: "the audit write fails", deleted: 5, auditErr: errors.New("db error"), status: http.StatusOK},
			{name: "the clean-up fails", cleanupErr: errors.New("db error"), status: http.StatusInternalServerError},
		} {
			t.Run(log.name+" "+tc.name, func(t *testing.T) {
				audit := mocks.NewMockAuditService(t)
				h := handlers.NewAuditHandler(audit)
				cleaned := audit.On(log.method, log.args...).Return(tc.deleted, tc.cleanupErr).Once()
				if tc.cleanupErr == nil {
					// After the delete, so that the call cannot remove its own entry.
					audit.On("LogAction", log.projectID, user, "delete", "audit_log", (*uuid.UUID)(nil), "",
						models.AuditDetails{"days": 30, "deleted": tc.deleted}, "192.0.2.1", "test-agent",
					).Return(tc.auditErr).Once().NotBefore(cleaned)
				}
				handle := h.CleanupSystem
				if log.projectID != nil {
					handle = h.Cleanup
				}

				w := serveAudit(func(c *gin.Context) {
					c.Set("user", user)
					c.Request.Header.Set("User-Agent", "test-agent")
					handle(c)
				}, "DELETE", "/cleanup", `{"days":30}`, gin.Param{Key: "projectId", Value: projectID.String()})

				assert.Equal(t, tc.status, w.Code)
				if tc.status == http.StatusOK {
					assert.JSONEq(t, fmt.Sprintf(`{"deleted":%d,"message":"Deleted %d audit logs older than 30 days"}`,
						tc.deleted, tc.deleted), w.Body.String())
				}
			})
		}
	}
}

// The Z in a timestamp says UTC, and the database answers in its own zone.
func TestAuditHandler_Export_WritesUTC(t *testing.T) {
	audit := mocks.NewMockAuditService(t)
	audit.On("ExportSystem", "", "", (*uuid.UUID)(nil)).Return([]models.AuditLog{
		{CreatedAt: time.Date(2027, 1, 1, 6, 30, 0, 0, time.FixedZone("WIB", 7*60*60))},
	}, nil).Once()

	w := serveAudit(handlers.NewAuditHandler(audit).ExportSystem, "GET", "/export", "")

	assert.Contains(t, w.Body.String(), "\n2026-12-31T23:30:00Z,")
}

// Postgres cannot reach back further than a few million days.
func TestAuditHandler_Cleanup_BoundsDays(t *testing.T) {
	audit := mocks.NewMockAuditService(t)
	h := handlers.NewAuditHandler(audit)
	projectID := uuid.New()
	param := gin.Param{Key: "projectId", Value: projectID.String()}

	for _, body := range []string{`{"days":36501}`, `{"days":2147483648}`} {
		for _, handle := range []gin.HandlerFunc{h.Cleanup, h.CleanupSystem} {
			w := serveAudit(handle, "DELETE", "/cleanup", body, param)
			assert.Equal(t, http.StatusBadRequest, w.Code)
			assert.JSONEq(t, `{"error":"days must be at most 36500"}`, w.Body.String())
		}
	}

	audit.On("CleanupSystemOlderThan", 36500).Return(int64(0), nil).Once()
	audit.On("CleanupOlderThan", projectID, 36500).Return(int64(0), nil).Once()
	audit.On("LogAction", mock.Anything, mock.Anything, "delete", "audit_log", mock.Anything,
		mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(nil).Twice()
	for _, handle := range []gin.HandlerFunc{h.Cleanup, h.CleanupSystem} {
		assert.Equal(t, http.StatusOK, serveAudit(handle, "DELETE", "/cleanup", `{"days":36500}`, param).Code)
	}
}
