package handlers_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/fastgateway-dev/backend-v2/internal/handlers"
	"github.com/fastgateway-dev/backend-v2/internal/mocks"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/services"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// anyAudit accepts every entry and answers with err.
func anyAudit(err error) *mocks.MockAuditService {
	audit := new(mocks.MockAuditService)
	audit.On("LogAction", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything,
		mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(err)
	return audit
}

// signInMethods runs a successful sign-in of ana by each method.
var signInMethods = []struct {
	name     string
	provider string
	creates  bool // the method can create accounts
	signIn   func(audit *mocks.MockAuditService, ana *models.User, created bool, change func(*http.Request)) *httptest.ResponseRecorder
}{
	{"password", "", false, func(audit *mocks.MockAuditService, ana *models.User, _ bool, change func(*http.Request)) *httptest.ResponseRecorder {
		login := loginResponse()
		login.User = ana
		auth := new(mocks.MockAuthService)
		auth.On("Login", "ana", "pass123").Return(login, nil)
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("POST", "/api/v1/auth/login", strings.NewReader(`{"username":"ana","password":"pass123"}`))
		change(c.Request)
		handlers.NewAuthHandler(auth, audit).Login(c)
		c.Writer.WriteHeaderNow()
		return w
	}},
	{"oidc", "Okta", true, func(audit *mocks.MockAuditService, ana *models.User, created bool, change func(*http.Request)) *httptest.ResponseRecorder {
		settings := new(mocks.MockSystemSettingsService)
		settings.On("GetBaseURL").Return("https://fastgateway.example.com")
		settings.On("GetRefreshTokenExpiry").Return(time.Hour)
		sso := new(mocks.MockSSOService)
		sso.On("HandleCallback", mock.Anything, "code", "state", mock.Anything).
			Return(&services.SSOCallbackResult{RefreshToken: "refresh-1", IsNewUser: created, User: ana, ProviderName: "Okta"}, nil)
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("GET", "/api/v1/auth/sso/callback?code=code&state=state", nil)
		change(c.Request)
		handlers.NewSSOHandler(sso, settings, audit, "").Callback(c)
		c.Writer.WriteHeaderNow()
		return w
	}},
	{"jwt", "Teleport", true, func(audit *mocks.MockAuditService, ana *models.User, created bool, change func(*http.Request)) *httptest.ResponseRecorder {
		login := loginResponse()
		login.User = ana
		return doProxyJWT(audit, &services.ProxySignIn{Login: login, Provider: "Teleport", Created: created}, nil, change)
	}},
}

func TestSignInAudit(t *testing.T) {
	ana := &models.User{ID: uuid.New(), Username: "ana", Email: "ana@example.com", Role: models.UserRoleUser}
	request := func(r *http.Request) {
		r.RemoteAddr = "192.0.2.7:4711"
		r.Header.Set("User-Agent", "test-agent")
	}
	for _, m := range signInMethods {
		for _, created := range []bool{false, true} {
			if created && !m.creates {
				continue
			}
			name := m.name
			if created {
				name += ", new account"
			}
			t.Run(name, func(t *testing.T) {
				audit := new(mocks.MockAuditService)
				entry := func(action string, details models.AuditDetails) {
					audit.On("LogAction", (*uuid.UUID)(nil), ana, action, "user", &ana.ID, "ana", details, "192.0.2.7", "test-agent").
						Return(nil).Once()
				}
				want := 1
				if created {
					want++
					entry("create", models.AuditDetails{
						"email": "ana@example.com", "role": models.UserRoleUser, "method": m.name, "provider": m.provider})
				}
				entry("sign_in", models.AuditDetails{"method": m.name, "provider": m.provider})

				m.signIn(audit, ana, created, request)

				audit.AssertExpectations(t)
				audit.AssertNumberOfCalls(t, "LogAction", want)
			})
		}
	}
}

// withoutExpiry returns the body without the one value that depends on the time.
func withoutExpiry(w *httptest.ResponseRecorder) string {
	return regexp.MustCompile(`"expiresAt":"[^"]*"`).ReplaceAllString(w.Body.String(), "")
}

func TestSignInAudit_FailureChangesNothing(t *testing.T) {
	ana := &models.User{ID: uuid.New(), Username: "ana"}
	for _, m := range signInMethods {
		t.Run(m.name, func(t *testing.T) {
			logged := captureLog(t)
			good := m.signIn(anyAudit(nil), ana, m.creates, func(*http.Request) {})
			require.Empty(t, logged.String())

			failed := m.signIn(anyAudit(errors.New("audit table is gone")), ana, m.creates, func(*http.Request) {})

			assert.Less(t, failed.Code, 400)
			assert.Equal(t, good.Code, failed.Code)
			assert.Equal(t, good.Header().Get("Location"), failed.Header().Get("Location"))
			assert.Equal(t, withoutExpiry(good), withoutExpiry(failed))
			assert.NotEmpty(t, refreshCookieOf(t, failed).Value)
			assert.Contains(t, logged.String(), "audit table is gone")
			assert.Contains(t, logged.String(), ana.ID.String())
		})
	}
}

// Postgres refuses text that is not UTF-8. Without a repair, a person could
// keep their sign-in out of the audit log with a strange User-Agent.
func TestSignInAudit_RepairsTheUserAgent(t *testing.T) {
	audit := anyAudit(nil)

	signInMethods[0].signIn(audit, &models.User{ID: uuid.New()}, false, func(r *http.Request) {
		r.Header["User-Agent"] = []string{"bad\xff agent"}
	})

	require.Len(t, audit.Calls, 1)
	assert.Equal(t, "bad\uFFFD agent", audit.Calls[0].Arguments.Get(8))
}
