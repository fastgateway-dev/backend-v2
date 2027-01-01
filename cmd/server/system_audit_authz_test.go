package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/fastgateway-dev/backend-v2/internal/handlers"
	"github.com/fastgateway-dev/backend-v2/internal/mocks"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
)

// The system audit log shows who signed in and what deleted projects held, so
// only owners may read or clean it up. The handler in the fixture has no
// service: reaching it would panic and answer 500.
func TestSystemAuditRoutes_OwnerOnly(t *testing.T) {
	f := newProjectRouteFixture(t)
	for _, route := range []struct{ method, path string }{
		{"GET", "/settings/audit"},
		{"GET", "/settings/audit/export"},
		{"DELETE", "/settings/audit/cleanup"},
	} {
		t.Run(route.method+" "+route.path, func(t *testing.T) {
			for token, want := range map[string]int{f.token: http.StatusForbidden, "": http.StatusUnauthorized} {
				r := httptest.NewRequest(route.method, "/api/v1"+route.path, strings.NewReader(`{"days":30}`))
				if token != "" {
					r.Header.Set("Authorization", "Bearer "+token)
				}
				w := httptest.NewRecorder()
				f.router.ServeHTTP(w, r)
				assert.Equal(t, want, w.Code)
			}
		})
	}
}

func TestSystemAuditRoutes_OwnerReachesTheMatchingHandler(t *testing.T) {
	f := newProjectRouteFixture(t)
	f.user.Role = models.UserRoleOwner
	audit := mocks.NewMockAuditService(t)
	// The router holds the fixture's handler, so give that one the service.
	*f.auditHandler = *handlers.NewAuditHandler(audit)
	audit.On("ListSystem", 1, 20, "", "", (*uuid.UUID)(nil)).Return(nil, int64(0), nil).Once()
	audit.On("ExportSystem", "", "", (*uuid.UUID)(nil)).Return(nil, nil).Once()
	audit.On("CleanupSystemOlderThan", 30).Return(int64(0), nil).Once()
	audit.On("LogAction", (*uuid.UUID)(nil), f.user, "delete", "audit_log", (*uuid.UUID)(nil), "",
		mock.Anything, mock.Anything, mock.Anything).Return(nil).Once()

	for _, route := range []struct{ method, path, body string }{
		{"GET", "/settings/audit", ""},
		{"GET", "/settings/audit/export", ""},
		{"DELETE", "/settings/audit/cleanup", `{"days":30}`},
	} {
		r := httptest.NewRequest(route.method, "/api/v1"+route.path, strings.NewReader(route.body))
		r.Header.Set("Authorization", "Bearer "+f.token)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		f.router.ServeHTTP(w, r)
		assert.Equal(t, http.StatusOK, w.Code, "%s %s: %s", route.method, route.path, w.Body.String())
	}
}
