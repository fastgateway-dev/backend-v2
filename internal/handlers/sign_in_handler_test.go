package handlers_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/fastgateway-dev/backend-v2/internal/handlers"
	"github.com/fastgateway-dev/backend-v2/internal/mocks"
	"github.com/fastgateway-dev/backend-v2/internal/proxyjwt"
	"github.com/fastgateway-dev/backend-v2/internal/services"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var out bytes.Buffer
	before := log.Writer()
	log.SetOutput(&out)
	t.Cleanup(func() { log.SetOutput(before) })
	return &out
}

func doProxyJWT(audit *mocks.MockAuditService, result *services.ProxySignIn, err error, change func(*http.Request)) *httptest.ResponseRecorder {
	proxy := new(mocks.MockProxyJWTService)
	proxy.On("SignIn", mock.Anything, mock.Anything).Return(result, err)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("POST", "/api/v1/auth/proxy-jwt", nil)
	if change != nil {
		change(c.Request)
	}
	handlers.NewSignInHandler(proxy, new(mocks.MockSignInSettingsService), audit).ProxyJWT(c)
	c.Writer.WriteHeaderNow()
	return w
}

func TestNewSignInHandler_RequiresEveryDependency(t *testing.T) {
	const message = "handlers.NewSignInHandler: missing required dependency: "
	proxy, settings, audit := new(mocks.MockProxyJWTService), new(mocks.MockSignInSettingsService), new(mocks.MockAuditService)
	assert.PanicsWithValue(t, message+"ProxyJWT", func() { handlers.NewSignInHandler(nil, settings, audit) })
	assert.PanicsWithValue(t, message+"Settings", func() { handlers.NewSignInHandler(proxy, nil, audit) })
	assert.PanicsWithValue(t, message+"AuditService", func() { handlers.NewSignInHandler(proxy, settings, nil) })
}

func TestHandlersThatAuditSignIns_RequireTheAuditService(t *testing.T) {
	assert.PanicsWithValue(t, "handlers.NewAuthHandler: missing required dependency: AuditService",
		func() { handlers.NewAuthHandler(new(mocks.MockAuthService), nil) })
	assert.PanicsWithValue(t, "handlers.NewSSOHandler: missing required dependency: AuditService",
		func() {
			handlers.NewSSOHandler(new(mocks.MockSSOService), new(mocks.MockSystemSettingsService), nil, "")
		})
}

func TestProxyJWT_Success(t *testing.T) {
	login := loginResponse()

	w := doProxyJWT(anyAudit(nil), &services.ProxySignIn{Login: login, Provider: "Teleport"}, nil, func(r *http.Request) {
		r.Header.Set("X-Forwarded-Proto", "https")
	})

	require.Equal(t, http.StatusOK, w.Code)
	want, err := json.Marshal(login)
	require.NoError(t, err)
	assert.JSONEq(t, string(want), w.Body.String(), "the same body as a password login")
	assert.NotContains(t, w.Body.String(), login.RefreshToken)
	cookie := refreshCookieOf(t, w)
	assert.Equal(t, login.RefreshToken, cookie.Value)
	assert.True(t, cookie.HttpOnly)
	assert.True(t, cookie.Secure)
}

func TestProxyJWT_PassesTheRequestOn(t *testing.T) {
	type key struct{}
	ctx := context.WithValue(context.Background(), key{}, "request")
	proxy := new(mocks.MockProxyJWTService)
	proxy.On("SignIn", ctx, http.Header{"Teleport-Jwt-Assertion": {"token"}}).Return(nil, proxyjwt.ErrNoToken).Once()
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("POST", "/api/v1/auth/proxy-jwt", nil).WithContext(ctx)
	c.Request.Header.Set("Teleport-Jwt-Assertion", "token")

	handlers.NewSignInHandler(proxy, new(mocks.MockSignInSettingsService), new(mocks.MockAuditService)).ProxyJWT(c)

	proxy.AssertExpectations(t)
}

// The audit mock panics on any call, so this also proves that a refused sign-in
// writes no entry.
func TestProxyJWT_Failures(t *testing.T) {
	const unavailable = "can't check your sign-in right now, try again"
	for _, tc := range []struct {
		name   string
		err    error
		status int
		body   string
		log    string // empty: the handler logs nothing
	}{
		{"no valid token", fmt.Errorf("%w: Teleport: expired", proxyjwt.ErrNoValidToken),
			http.StatusUnauthorized, "no valid proxy token", ""},
		{"no header", fmt.Errorf("%w: Teleport: no_header", proxyjwt.ErrNoToken),
			http.StatusUnauthorized, "no valid proxy token", ""},
		{"denied", &services.SignInDeniedError{Reason: "user account is disabled"},
			http.StatusForbidden, "user account is disabled", ""},
		{"denied, wrapped", fmt.Errorf("create the account: %w", &services.SignInDeniedError{Reason: "several accounts"}),
			http.StatusForbidden, "several accounts", ""},
		{"keys unavailable", fmt.Errorf("%w: Teleport: keys_unavailable", proxyjwt.ErrKeysUnavailable),
			http.StatusServiceUnavailable, unavailable, "Teleport: keys_unavailable"},
		{"database", fmt.Errorf("find the account by email: %w", errors.New("connection refused")),
			http.StatusServiceUnavailable, unavailable, "connection refused"},
		{"unforeseen", errors.New("surprise"), http.StatusServiceUnavailable, unavailable, "surprise"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logged := captureLog(t)

			w := doProxyJWT(new(mocks.MockAuditService), nil, tc.err, func(r *http.Request) {
				r.AddCookie(&http.Cookie{Name: "fg_refresh", Value: "another-session"})
			})

			assert.Equal(t, tc.status, w.Code)
			assert.JSONEq(t, fmt.Sprintf(`{"error":%q}`, tc.body), w.Body.String())
			assert.Empty(t, w.Header().Values("Set-Cookie"), "the browser may hold another session")
			if tc.log == "" {
				assert.Empty(t, logged.String())
			} else {
				assert.Contains(t, logged.String(), "Proxy JWT sign-in check failed: ")
				assert.Contains(t, logged.String(), tc.log)
			}
		})
	}
}
