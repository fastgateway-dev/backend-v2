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

func refreshCookieOf(t *testing.T, w *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, ck := range w.Result().Cookies() {
		if ck.Name == "fg_refresh" {
			return ck
		}
	}
	t.Fatalf("no fg_refresh cookie in response; Set-Cookie=%q", w.Header().Values("Set-Cookie"))
	return nil
}

func loginResponse() *services.LoginResponse {
	return &services.LoginResponse{
		AccessToken:      "access-1",
		RefreshToken:     "refresh-1",
		RefreshExpiresAt: time.Now().Add(7 * 24 * time.Hour),
		ExpiresAt:        time.Now().Add(15 * time.Minute),
		User:             &models.User{ID: uuid.New(), Username: "admin"},
	}
}

func doLogin(t *testing.T, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	mockAuth := new(mocks.MockAuthService)
	h := handlers.NewAuthHandler(mockAuth, anyAudit(nil))
	mockAuth.On("Login", "admin", "pass123").Return(loginResponse(), nil)

	body, _ := json.Marshal(map[string]string{"username": "admin", "password": "pass123"})
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request, _ = http.NewRequest("POST", "/api/v1/auth/login", bytes.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		c.Request.Header.Set(k, v)
	}
	h.Login(c)
	require.Equal(t, http.StatusOK, w.Code)
	return w
}

func TestLogin_RefreshTokenOnlyInHttpOnlyCookie(t *testing.T) {
	w := doLogin(t, nil)

	var body map[string]interface{}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	assert.Equal(t, "access-1", body["accessToken"])
	_, hasRefresh := body["refreshToken"]
	assert.False(t, hasRefresh, "the refresh token must never be in a body page scripts can read")

	ck := refreshCookieOf(t, w)
	assert.Equal(t, "refresh-1", ck.Value)
	assert.True(t, ck.HttpOnly)
	assert.Equal(t, http.SameSiteStrictMode, ck.SameSite)
	assert.Equal(t, "/api/v1/auth", ck.Path)
	assert.InDelta(t, (7 * 24 * time.Hour).Seconds(), float64(ck.MaxAge), 5)
}

func TestLogin_CookieSecureFollowsBrowserScheme(t *testing.T) {
	cases := []struct {
		name    string
		headers map[string]string
		secure  bool
	}{
		{"plain http", nil, false},
		{"forwarded https", map[string]string{"X-Forwarded-Proto": "https"}, true},
		{"forwarded list", map[string]string{"X-Forwarded-Proto": "https, http"}, true},
		{"https origin", map[string]string{"Origin": "https://fg.example.com"}, true},
		{"http origin", map[string]string{"Origin": "http://localhost:3000"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.secure, refreshCookieOf(t, doLogin(t, tc.headers)).Secure)
		})
	}
}

func TestRefresh_RotatesCookie(t *testing.T) {
	mockAuth := new(mocks.MockAuthService)
	h := handlers.NewAuthHandler(mockAuth, new(mocks.MockAuditService))
	resp := loginResponse()
	resp.RefreshToken = "refresh-2"
	mockAuth.On("RefreshToken", mock.Anything, "refresh-1", mock.Anything).Return(resp, nil)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request, _ = http.NewRequest("POST", "/api/v1/auth/refresh", nil)
	c.Request.AddCookie(&http.Cookie{Name: "fg_refresh", Value: "refresh-1"})
	h.RefreshToken(c)

	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "refresh-2", refreshCookieOf(t, w).Value)
	assert.NotContains(t, w.Body.String(), "refresh-2")
}

func TestRefresh_FailureClearsCookie(t *testing.T) {
	mockAuth := new(mocks.MockAuthService)
	h := handlers.NewAuthHandler(mockAuth, new(mocks.MockAuditService))
	mockAuth.On("RefreshToken", mock.Anything, "revoked", mock.Anything).Return(nil, errors.New("token revoked"))

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request, _ = http.NewRequest("POST", "/api/v1/auth/refresh", nil)
	c.Request.AddCookie(&http.Cookie{Name: "fg_refresh", Value: "revoked"})
	h.RefreshToken(c)

	assert.Equal(t, http.StatusUnauthorized, w.Code)
	ck := refreshCookieOf(t, w)
	assert.Empty(t, ck.Value)
	assert.Less(t, ck.MaxAge, 0)
}

func TestLogin_UnavailableIsNotAWrongPassword(t *testing.T) {
	var logged bytes.Buffer
	before := log.Writer()
	log.SetOutput(&logged)
	defer log.SetOutput(before)
	mockAuth := new(mocks.MockAuthService)
	// Without any set-up the audit mock panics: a failed check is no sign-in.
	h := handlers.NewAuthHandler(mockAuth, new(mocks.MockAuditService))
	mockAuth.On("Login", "admin", "pass123").
		Return(nil, fmt.Errorf("%w: find the user: %w", services.ErrSessionCheckUnavailable, errors.New("connection refused")))

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request, _ = http.NewRequest("POST", "/api/v1/auth/login", strings.NewReader(`{"username":"admin","password":"pass123"}`))
	c.Request.Header.Set("Content-Type", "application/json")
	h.Login(c)

	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
	assert.JSONEq(t, `{"error":"can't check your sign-in right now, try again"}`, w.Body.String())
	assert.Empty(t, w.Header().Values("Set-Cookie"))
	assert.Contains(t, logged.String(), "Password sign-in check failed: ")
	assert.Contains(t, logged.String(), "connection refused")
	assert.NotContains(t, logged.String(), "pass123")
}

func TestRefresh_UnavailableKeepsCookie(t *testing.T) {
	var logged bytes.Buffer
	before := log.Writer()
	log.SetOutput(&logged)
	defer log.SetOutput(before)
	mockAuth := new(mocks.MockAuthService)
	h := handlers.NewAuthHandler(mockAuth, new(mocks.MockAuditService))
	mockAuth.On("RefreshToken", mock.Anything, "refresh-1", mock.Anything).
		Return(nil, fmt.Errorf("%w: %w", services.ErrSessionCheckUnavailable, errors.New("connection refused")))

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request, _ = http.NewRequest("POST", "/api/v1/auth/refresh", nil)
	c.Request.AddCookie(&http.Cookie{Name: "fg_refresh", Value: "refresh-1"})
	h.RefreshToken(c)

	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
	assert.JSONEq(t, `{"error":"can't check your sign-in right now, try again"}`, w.Body.String())
	assert.Empty(t, w.Header().Values("Set-Cookie"))
	assert.Contains(t, logged.String(), "Session check failed: ")
	assert.Contains(t, logged.String(), "connection refused")
	assert.NotContains(t, logged.String(), "refresh-1")
}

func TestRefresh_PassesTheRequestOn(t *testing.T) {
	type contextKey struct{}
	mockAuth := new(mocks.MockAuthService)
	h := handlers.NewAuthHandler(mockAuth, new(mocks.MockAuditService))
	ctx := context.WithValue(context.Background(), contextKey{}, "request")
	mockAuth.On("RefreshToken", ctx, "refresh-1", mock.MatchedBy(func(h http.Header) bool {
		return h.Get("Teleport-Jwt-Assertion") == "proxy-token"
	})).Return(loginResponse(), nil).Once()

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request, _ = http.NewRequestWithContext(ctx, "POST", "/api/v1/auth/refresh", nil)
	c.Request.AddCookie(&http.Cookie{Name: "fg_refresh", Value: "refresh-1"})
	c.Request.Header.Set("Teleport-Jwt-Assertion", "proxy-token")
	h.RefreshToken(c)

	assert.Equal(t, http.StatusOK, w.Code)
	mockAuth.AssertExpectations(t)
}

func TestLogout_RevokesSessionsAndClearsCookie(t *testing.T) {
	mockAuth := new(mocks.MockAuthService)
	h := handlers.NewAuthHandler(mockAuth, new(mocks.MockAuditService))
	user := &models.User{ID: uuid.New()}
	mockAuth.On("RevokeSessions", user.ID).Return(nil).Once()

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request, _ = http.NewRequest("POST", "/api/v1/auth/logout", nil)
	c.Set("user", user)
	h.Logout(c)

	// c.Status only records the code; gin flushes it after the handler.
	assert.Equal(t, http.StatusNoContent, c.Writer.Status())
	assert.Less(t, refreshCookieOf(t, w).MaxAge, 0)
	mockAuth.AssertExpectations(t)
}

func TestLogout_RevokeFailureIsReported(t *testing.T) {
	mockAuth := new(mocks.MockAuthService)
	h := handlers.NewAuthHandler(mockAuth, new(mocks.MockAuditService))
	user := &models.User{ID: uuid.New()}
	mockAuth.On("RevokeSessions", user.ID).Return(errors.New("db down"))

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request, _ = http.NewRequest("POST", "/api/v1/auth/logout", nil)
	c.Set("user", user)
	h.Logout(c)

	// The user must learn that other copies of their tokens still work.
	assert.Equal(t, http.StatusInternalServerError, w.Code)
}

// doChangePassword sends a password change with a proxy header and, unless
// cookie is empty, the refresh cookie. The service answers with resp and err.
func doChangePassword(t *testing.T, cookie string, resp *services.LoginResponse, err error) *httptest.ResponseRecorder {
	t.Helper()
	type contextKey struct{}
	ctx := context.WithValue(context.Background(), contextKey{}, "request")
	user := &models.User{ID: uuid.New()}
	mockAuth := mocks.NewMockAuthService(t)
	mockAuth.On("ChangePassword", ctx, user.ID, "oldpass12", "newpass12", cookie, mock.MatchedBy(func(h http.Header) bool {
		return h.Get("Teleport-Jwt-Assertion") == "proxy-token"
	})).Return(resp, err).Once()

	router := gin.New()
	router.PUT("/api/v1/auth/password", func(c *gin.Context) { c.Set("user", user) }, handlers.NewAuthHandler(mockAuth, new(mocks.MockAuditService)).ChangePassword)
	req := httptest.NewRequest(http.MethodPut, "/api/v1/auth/password",
		strings.NewReader(`{"currentPassword":"oldpass12","newPassword":"newpass12"}`)).WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Teleport-Jwt-Assertion", "proxy-token")
	if cookie != "" {
		req.AddCookie(&http.Cookie{Name: "fg_refresh", Value: cookie})
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func TestChangePassword_ReissuesTokensForThisSession(t *testing.T) {
	resp := loginResponse()
	resp.AccessToken = "access-new"
	resp.RefreshToken = "refresh-new"

	w := doChangePassword(t, "refresh-1", resp, nil)

	require.Equal(t, http.StatusOK, w.Code)
	var out map[string]interface{}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
	assert.Equal(t, "access-new", out["accessToken"])
	assert.NotContains(t, w.Body.String(), "refresh-new")
	assert.Equal(t, "refresh-new", refreshCookieOf(t, w).Value)
}

func TestChangePassword_WithoutTokens(t *testing.T) {
	for name, cookie := range map[string]string{"no cookie": "", "invalid cookie": "old"} {
		t.Run(name, func(t *testing.T) {
			w := doChangePassword(t, cookie, nil, nil)

			assert.Equal(t, http.StatusNoContent, w.Code)
			assert.Empty(t, w.Body.String())
			assert.Empty(t, w.Header().Values("Set-Cookie"))
		})
	}
}

func TestChangePassword_ProxySessionEndedClearsCookie(t *testing.T) {
	w := doChangePassword(t, "refresh-1", nil, services.ErrProxySessionEnded)

	assert.Equal(t, http.StatusUnauthorized, w.Code)
	assert.JSONEq(t, `{"error":"the proxy no longer confirms this sign-in"}`, w.Body.String())
	assert.Less(t, refreshCookieOf(t, w).MaxAge, 0)
}

func TestChangePassword_UnavailableKeepsCookie(t *testing.T) {
	var logged bytes.Buffer
	before := log.Writer()
	log.SetOutput(&logged)
	defer log.SetOutput(before)

	w := doChangePassword(t, "refresh-1", nil,
		fmt.Errorf("%w: %w", services.ErrSessionCheckUnavailable, errors.New("connection refused")))

	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
	assert.JSONEq(t, `{"error":"can't check your sign-in right now, try again"}`, w.Body.String())
	assert.Empty(t, w.Header().Values("Set-Cookie"))
	assert.Contains(t, logged.String(), "Session check failed: ")
	assert.Contains(t, logged.String(), "connection refused")
}

func TestChangePassword_AccountChangedClearsCookie(t *testing.T) {
	w := doChangePassword(t, "refresh-1", nil, services.ErrAccountChanged)

	assert.Equal(t, http.StatusUnauthorized, w.Code)
	assert.JSONEq(t, `{"error":"your account changed while the password was being changed; sign in again"}`, w.Body.String())
	assert.Less(t, refreshCookieOf(t, w).MaxAge, 0)
}

func TestChangePassword_FailureHidesTheCause(t *testing.T) {
	var logged bytes.Buffer
	before := log.Writer()
	log.SetOutput(&logged)
	defer log.SetOutput(before)

	w := doChangePassword(t, "refresh-1", nil,
		fmt.Errorf("%w: %w", services.ErrPasswordChangeFailed, errors.New("connection refused")))

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.JSONEq(t, `{"error":"can't change the password right now, try again"}`, w.Body.String())
	assert.Empty(t, w.Header().Values("Set-Cookie"))
	assert.Contains(t, logged.String(), "connection refused")
}

func TestChangePassword_RefusedInputKeepsCookie(t *testing.T) {
	for _, text := range []string{
		"current password is incorrect",
		"new password must be at least 8 characters",
		"password login not available for this account",
	} {
		w := doChangePassword(t, "refresh-1", nil, errors.New(text))

		assert.Equal(t, http.StatusBadRequest, w.Code)
		assert.JSONEq(t, `{"error":"`+text+`"}`, w.Body.String())
		assert.Empty(t, w.Header().Values("Set-Cookie"))
	}
}
