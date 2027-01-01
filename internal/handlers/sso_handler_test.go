package handlers_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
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
)

func TestSSOHandler_GetPublicConfig_Success(t *testing.T) {
	mockSSO := new(mocks.MockSSOService)
	mockSettings := new(mocks.MockSystemSettingsService)
	h := handlers.NewSSOHandler(mockSSO, mockSettings, new(mocks.MockAuditService), "http://localhost:3000")

	config := &services.SSOPublicConfig{
		Enabled:      true,
		ProviderName: "Okta",
	}
	mockSSO.On("GetPublicConfig").Return(config, nil)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request, _ = http.NewRequest("GET", "/auth/sso/config", nil)

	h.GetPublicConfig(c)

	assert.Equal(t, http.StatusOK, w.Code)
	var resp map[string]interface{}
	json.Unmarshal(w.Body.Bytes(), &resp)
	assert.Equal(t, true, resp["enabled"])
	assert.Equal(t, "Okta", resp["providerName"])
	mockSSO.AssertExpectations(t)
}

func TestSSOHandler_GetPublicConfig_Error(t *testing.T) {
	mockSSO := new(mocks.MockSSOService)
	mockSettings := new(mocks.MockSystemSettingsService)
	h := handlers.NewSSOHandler(mockSSO, mockSettings, new(mocks.MockAuditService), "http://localhost:3000")

	mockSSO.On("GetPublicConfig").Return(nil, errors.New(`pq: password authentication failed for user "fastgateway"`))

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request, _ = http.NewRequest("GET", "/auth/sso/config", nil)

	h.GetPublicConfig(c)

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	// The endpoint is public, so the database's text stays in the log.
	assert.JSONEq(t, `{"error":"can't read the sign-in settings right now, try again"}`, w.Body.String())
	mockSSO.AssertExpectations(t)
}

func TestSSOHandler_Authorize_Success(t *testing.T) {
	mockSSO := new(mocks.MockSSOService)
	mockSettings := new(mocks.MockSystemSettingsService)
	h := handlers.NewSSOHandler(mockSSO, mockSettings, new(mocks.MockAuditService), "http://localhost:3000")

	mockSettings.On("GetBaseURL").Return("")
	mockSSO.On("GetAuthorizeURL", "http://localhost/api/v1/auth/sso/callback").Return("https://idp.example.com/authorize?client_id=abc", nil)

	router := gin.New()
	router.GET("/auth/sso/authorize", func(c *gin.Context) {
		h.Authorize(c)
	})

	w := httptest.NewRecorder()
	req, _ := http.NewRequest("GET", "/auth/sso/authorize", nil)
	req.Host = "localhost"
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusFound, w.Code)
	assert.Contains(t, w.Header().Get("Location"), "idp.example.com")
	mockSSO.AssertExpectations(t)
}

func TestSSOHandler_Authorize_Error(t *testing.T) {
	mockSSO := new(mocks.MockSSOService)
	mockSettings := new(mocks.MockSystemSettingsService)
	h := handlers.NewSSOHandler(mockSSO, mockSettings, new(mocks.MockAuditService), "http://localhost:3000")

	mockSettings.On("GetBaseURL").Return("")
	mockSSO.On("GetAuthorizeURL", mock.Anything).Return("", errors.New("SSO not configured"))

	router := gin.New()
	router.GET("/auth/sso/authorize", func(c *gin.Context) {
		h.Authorize(c)
	})

	w := httptest.NewRecorder()
	req, _ := http.NewRequest("GET", "/auth/sso/authorize", nil)
	req.Host = "localhost"
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	mockSSO.AssertExpectations(t)
}

func TestSSOHandler_Callback_ErrorParam(t *testing.T) {
	mockSSO := new(mocks.MockSSOService)
	mockSettings := new(mocks.MockSystemSettingsService)
	h := handlers.NewSSOHandler(mockSSO, mockSettings, new(mocks.MockAuditService), "http://localhost:3000")

	mockSettings.On("GetBaseURL").Return("")

	router := gin.New()
	router.GET("/auth/sso/callback", func(c *gin.Context) {
		h.Callback(c)
	})

	w := httptest.NewRecorder()
	req, _ := http.NewRequest("GET", "/auth/sso/callback?error=access_denied&error_description=User+denied+access", nil)
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusFound, w.Code)
	assert.Contains(t, w.Header().Get("Location"), "login?error=")
}

func TestSSOHandler_Callback_MissingCode(t *testing.T) {
	mockSSO := new(mocks.MockSSOService)
	mockSettings := new(mocks.MockSystemSettingsService)
	h := handlers.NewSSOHandler(mockSSO, mockSettings, new(mocks.MockAuditService), "http://localhost:3000")

	mockSettings.On("GetBaseURL").Return("")

	router := gin.New()
	router.GET("/auth/sso/callback", func(c *gin.Context) {
		h.Callback(c)
	})

	w := httptest.NewRecorder()
	req, _ := http.NewRequest("GET", "/auth/sso/callback", nil)
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusFound, w.Code)
	assert.Contains(t, w.Header().Get("Location"), "missing+authorization+code")
}

func TestSSOHandler_Callback_Success(t *testing.T) {
	mockSSO := new(mocks.MockSSOService)
	mockSettings := new(mocks.MockSystemSettingsService)
	h := handlers.NewSSOHandler(mockSSO, mockSettings, anyAudit(nil), "http://localhost:3000")

	mockSettings.On("GetBaseURL").Return("http://localhost:3000")
	mockSettings.On("GetRefreshTokenExpiry").Return(time.Hour)
	result := &services.SSOCallbackResult{
		AccessToken:  "access-token-123",
		RefreshToken: "refresh-token-456",
		User:         &models.User{ID: uuid.New()},
	}
	mockSSO.On("HandleCallback", mock.Anything, "auth-code", "state-value", "http://localhost:3000/api/v1/auth/sso/callback").Return(result, nil)

	router := gin.New()
	router.GET("/auth/sso/callback", func(c *gin.Context) {
		h.Callback(c)
	})

	w := httptest.NewRecorder()
	req, _ := http.NewRequest("GET", "/auth/sso/callback?code=auth-code&state=state-value", nil)
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusFound, w.Code)
	// No token in the URL: the refresh token goes in its HttpOnly cookie.
	assert.Equal(t, "http://localhost:3000/login/callback", w.Header().Get("Location"))
	var refresh *http.Cookie
	for _, ck := range w.Result().Cookies() {
		if ck.Name == "fg_refresh" {
			refresh = ck
		}
	}
	if assert.NotNil(t, refresh) {
		assert.Equal(t, "refresh-token-456", refresh.Value)
		assert.True(t, refresh.HttpOnly)
		assert.Equal(t, http.SameSiteStrictMode, refresh.SameSite)
		assert.Equal(t, "/api/v1/auth", refresh.Path)
		assert.False(t, refresh.Secure, "plain-http base URL")
	}
	mockSSO.AssertExpectations(t)
}

func TestSSOHandler_Callback_HandleCallbackError(t *testing.T) {
	mockSSO := new(mocks.MockSSOService)
	mockSettings := new(mocks.MockSystemSettingsService)
	h := handlers.NewSSOHandler(mockSSO, mockSettings, new(mocks.MockAuditService), "http://localhost:3000")

	mockSettings.On("GetBaseURL").Return("")
	mockSSO.On("HandleCallback", mock.Anything, "bad-code", "", mock.Anything).Return(nil, errors.New("invalid code"))

	router := gin.New()
	router.GET("/auth/sso/callback", func(c *gin.Context) {
		h.Callback(c)
	})

	w := httptest.NewRecorder()
	req, _ := http.NewRequest("GET", "/auth/sso/callback?code=bad-code", nil)
	req.Host = "localhost"
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusFound, w.Code)
	assert.Contains(t, w.Header().Get("Location"), "login?error=")
	mockSSO.AssertExpectations(t)
}

func TestSSOHandler_Authorize_WithBaseURL(t *testing.T) {
	mockSSO := new(mocks.MockSSOService)
	mockSettings := new(mocks.MockSystemSettingsService)
	h := handlers.NewSSOHandler(mockSSO, mockSettings, new(mocks.MockAuditService), "http://localhost:3000")

	mockSettings.On("GetBaseURL").Return("https://gateway.example.com")
	mockSSO.On("GetAuthorizeURL", "https://gateway.example.com/api/v1/auth/sso/callback").Return("https://idp.example.com/authorize", nil)

	router := gin.New()
	router.GET("/auth/sso/authorize", func(c *gin.Context) {
		h.Authorize(c)
	})

	w := httptest.NewRecorder()
	req, _ := http.NewRequest("GET", "/auth/sso/authorize", nil)
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusFound, w.Code)
	mockSSO.AssertExpectations(t)
}
