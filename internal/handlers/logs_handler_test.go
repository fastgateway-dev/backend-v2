package handlers_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/fastgateway-dev/backend-v2/internal/accesslog"
	"github.com/fastgateway-dev/backend-v2/internal/handlers"
	"github.com/fastgateway-dev/backend-v2/internal/middleware"
	"github.com/fastgateway-dev/backend-v2/internal/mocks"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/services"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
)

type logsHandlerFixture struct {
	svc     *mocks.MockLogsService
	audit   *mocks.MockAuditService
	router  *gin.Engine
	project uuid.UUID
	route   uuid.UUID
}

func newLogsHandlerFixture(admin bool) *logsHandlerFixture {
	gin.SetMode(gin.TestMode)
	f := &logsHandlerFixture{svc: new(mocks.MockLogsService), audit: new(mocks.MockAuditService), router: gin.New(), project: uuid.New(), route: uuid.New()}
	user := &models.User{ID: uuid.New(), Role: models.UserRoleUser}
	projects := new(mocks.MockProjectRepository)
	projects.On("IsAdmin", f.project, user.ID).Return(admin, nil)
	h := handlers.NewLogsHandler(f.svc, middleware.NewPermissionChecker(projects, new(mocks.MockTeamRepository)), f.audit)
	f.router.Use(func(c *gin.Context) { c.Set("user", user) })
	f.router.GET("/projects/:projectId/routes/:routeId/logs", h.GetRouteLogs)
	return f
}

func (f *logsHandlerFixture) get(query string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/projects/"+f.project.String()+"/routes/"+f.route.String()+"/logs"+query, nil))
	return w
}

func (f *logsHandlerFixture) expectAudit(err error) *mock.Call {
	return f.audit.On("LogAction", &f.project, mock.Anything, "reveal", "access_logs", &f.route, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(err)
}

func TestLogsHandler_OnlyAdminsReveal(t *testing.T) {
	f := newLogsHandlerFixture(false)
	assert.Equal(t, http.StatusForbidden, f.get("?reveal=true").Code)
	f.svc.AssertNotCalled(t, "RouteLogs", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
}

func TestLogsHandler_RevealIsRecordedWithoutThePathFilter(t *testing.T) {
	f := newLogsHandlerFixture(true)
	f.svc.On("RouteLogs", mock.Anything, f.project, f.route, mock.MatchedBy(func(r services.LogsRequest) bool { return r.Reveal })).
		Return(&services.LogsResult{Configured: true, Start: time.Unix(0, 0), End: time.Unix(3600, 0)}, nil)
	f.expectAudit(nil)
	w := f.get("?reveal=true&range=1h&path=s3cret")
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	details := f.audit.Calls[0].Arguments.Get(6).(models.AuditDetails)
	assert.Equal(t, "1970-01-01T00:00:00Z", details["start"], "what was searched, not what was asked for")
	assert.Equal(t, "1970-01-01T01:00:00Z", details["end"])
	assert.NotContains(t, details, "range")
	assert.Equal(t, true, details["pathFilter"])
	assert.NotContains(t, details, "s3cret")
	for _, v := range details {
		assert.NotEqual(t, "s3cret", v)
	}
}

func TestLogsHandler_NothingIsRevealedWithoutARecord(t *testing.T) {
	f := newLogsHandlerFixture(true)
	f.svc.On("RouteLogs", mock.Anything, mock.Anything, mock.Anything, mock.Anything).
		Return(&services.LogsResult{Configured: true, Entries: []accesslog.Entry{{Path: "/a?t=s3cret"}}}, nil)
	f.expectAudit(errors.New("database down"))
	w := f.get("?reveal=true")
	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.NotContains(t, w.Body.String(), "s3cret")
}

func TestLogsHandler_NormalViewIsNotRecorded(t *testing.T) {
	f := newLogsHandlerFixture(true)
	f.svc.On("RouteLogs", mock.Anything, mock.Anything, mock.Anything, mock.MatchedBy(func(r services.LogsRequest) bool {
		return !r.Reveal && r.Range == "15m" && r.Filters.Status == "5xx"
	})).Return(&services.LogsResult{Configured: true}, nil)
	assert.Equal(t, http.StatusOK, f.get("?status=5xx").Code)
	f.audit.AssertNotCalled(t, "LogAction")
}

func TestLogsHandler_ErrorDetailIsForAdmins(t *testing.T) {
	for kind, want := range map[error]int{accesslog.ErrAuth: 502, accesslog.ErrTimeout: 504, services.ErrTooManyLogQueries: 429, services.ErrRouteNotFound: 404, services.ErrInvalidLogsRequest: 400, errors.New("x"): 500} {
		for _, admin := range []bool{true, false} {
			f := newLogsHandlerFixture(admin)
			f.svc.On("RouteLogs", mock.Anything, mock.Anything, mock.Anything, mock.Anything).
				Return(nil, &accesslog.Error{Kind: kind, Detail: "dial loki.internal"})
			w := f.get("")
			assert.Equal(t, want, w.Code)
			if admin {
				assert.Contains(t, w.Body.String(), "loki.internal")
			} else if want != http.StatusBadRequest {
				assert.NotContains(t, w.Body.String(), "loki.internal")
			}
		}
	}
	f := newLogsHandlerFixture(false)
	assert.Equal(t, http.StatusBadRequest, f.get("?start=yesterday").Code)
}
