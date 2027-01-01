package handlers_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/fastgateway-dev/backend-v2/internal/config"
	"github.com/fastgateway-dev/backend-v2/internal/handlers"
	"github.com/fastgateway-dev/backend-v2/internal/middleware"
	"github.com/fastgateway-dev/backend-v2/internal/mocks"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/proxyjwt"
	"github.com/fastgateway-dev/backend-v2/internal/services"
	"github.com/gin-gonic/gin"
	"github.com/go-jose/go-jose/v4"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

const flowHeader = "Teleport-Jwt-Assertion"

// testAccessProxy signs JWTs as an access proxy does, and serves its key.
type testAccessProxy struct {
	*httptest.Server
	key *ecdsa.PrivateKey
}

func newTestAccessProxy(t *testing.T) *testAccessProxy {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	keys := jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: key.Public(), KeyID: "key-1", Algorithm: "ES256", Use: "sig"}}}
	p := &testAccessProxy{key: key}
	p.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		assert.NoError(t, json.NewEncoder(w).Encode(keys))
	}))
	t.Cleanup(p.Close)
	return p
}

func (p *testAccessProxy) tokenFor(t *testing.T, email string) string {
	t.Helper()
	token := jwt.NewWithClaims(jwt.SigningMethodES256, jwt.MapClaims{
		"iss": "proxy.example.com", "aud": "https://fastgateway.example.com", "username": email,
		"iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix(),
	})
	token.Header["kid"] = "key-1"
	signed, err := token.SignedString(p.key)
	require.NoError(t, err)
	return signed
}

type flowExpiry struct{}

func (flowExpiry) GetJWTExpiry() time.Duration          { return 15 * time.Minute }
func (flowExpiry) GetRefreshTokenExpiry() time.Duration { return time.Hour }

type flowNoForceSSO struct{}

func (flowNoForceSSO) ShouldForceSSO(string, models.UserRole) bool { return false }

// TestProxyJWTFlow takes really signed JWTs through everything between the
// router and the repositories, which are the only mocks.
func TestProxyJWTFlow(t *testing.T) {
	logged := captureLog(t)
	proxy := newTestAccessProxy(t)
	roots := x509.NewCertPool()
	roots.AddCert(proxy.Certificate())

	hash, err := services.HashPassword("old-password")
	require.NoError(t, err)
	ana := &models.User{ID: uuid.New(), Username: "ana", Email: "ana@example.com", PasswordHash: &hash,
		Role: models.UserRoleUser, IsActive: true, AuthProvider: "local", TokenVersion: 3}

	settings := mocks.NewMockSSOConfigRepository(t)
	settings.On("Get").Return(&models.SSOConfig{JWTEnabled: true, AllowedDomains: []string{"example.com"}}, nil)
	settings.On("ListJWTProviders").Return([]models.SignInJWTProvider{{
		Position: 1, Label: "Teleport", Header: flowHeader, Issuer: "proxy.example.com",
		Audience: "https://fastgateway.example.com", JWKSURL: proxy.URL, EmailClaim: "username",
	}}, nil)
	users := mocks.NewMockUserRepository(t)
	users.On("FindByEmailFold", "Ana@example.com").Return([]models.User{*ana}, nil)
	users.On("GetByID", ana.ID).Return(ana, nil)
	auditLog := mocks.NewMockAuditLogRepository(t)
	auditLog.On("Create", mock.Anything).Return(nil)

	authenticator := services.NewProxyJWTAuthenticator(settings, proxyjwt.NewVerifier(proxyjwt.WithRootCAs(roots)))
	authService := services.NewAuthService(services.AuthServiceDeps{
		UserRepo:      users,
		APITokenRepo:  mocks.NewMockAPITokenRepository(t),
		Config:        &config.Config{JWTSecret: "flow-test-secret"},
		SSO:           flowNoForceSSO{},
		Settings:      flowExpiry{},
		ProxySessions: authenticator,
	})
	accounts := services.NewSignInAccounts(users, mocks.NewMockTeamRepository(t), mocks.NewMockTeamEmailInviteRepository(t))
	audit := services.NewAuditService(auditLog)
	auth := handlers.NewAuthHandler(authService, audit)
	router := gin.New()
	router.POST("/proxy-jwt", handlers.NewSignInHandler(services.NewProxyJWTService(authenticator, accounts, authService), new(mocks.MockSignInSettingsService), audit).ProxyJWT)
	router.POST("/refresh", auth.RefreshToken)
	router.PUT("/password", middleware.NewAuthMiddleware(authService).Authenticate(), auth.ChangePassword)

	// send makes one request with a proxy JWT, and the session's tokens if any.
	send := func(method, path, body, proxyToken, refresh, access string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		if proxyToken != "" {
			r.Header.Set(flowHeader, proxyToken)
		}
		if refresh != "" {
			r.AddCookie(&http.Cookie{Name: "fg_refresh", Value: refresh})
		}
		if access != "" {
			r.Header.Set("Authorization", "Bearer "+access)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w
	}
	// session checks that w continues a JWT session, and returns its tokens.
	session := func(w *httptest.ResponseRecorder) (refresh, access string) {
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var body struct {
			AccessToken string `json:"accessToken"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		refresh = refreshCookieOf(t, w).Value
		claims := jwt.MapClaims{}
		_, _, err := jwt.NewParser().ParseUnverified(refresh, claims)
		require.NoError(t, err)
		require.Equal(t, "refresh-jwt", claims["typ"])
		require.NotEmpty(t, body.AccessToken)
		return refresh, body.AccessToken
	}
	anaToken, benToken := proxy.tokenFor(t, "Ana@example.com"), proxy.tokenFor(t, "ben@example.com")

	// No session without a usable JWT. A plain visit leaves no trace in the log.
	w := send("POST", "/proxy-jwt", "", "", "", "")
	assert.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Empty(t, logged.String())
	forged := newTestAccessProxy(t).tokenFor(t, "Ana@example.com")
	w = send("POST", "/proxy-jwt", "", forged, "", "")
	assert.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Empty(t, w.Header().Values("Set-Cookie"))
	assert.Contains(t, logged.String(), "Teleport: signature")
	auditLog.AssertNotCalled(t, "Create", mock.Anything)

	// Sign in, then refresh.
	refresh, _ := session(send("POST", "/proxy-jwt", "", anaToken, "", ""))
	refresh, access := session(send("POST", "/refresh", "", anaToken, refresh, ""))

	// Another person's JWT does not continue the session.
	w = send("POST", "/refresh", "", benToken, refresh, "")
	assert.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Empty(t, refreshCookieOf(t, w).Value)

	// It does not confirm a password change either. ChangePassword of the
	// repository is not set up yet, so calling it would panic.
	const change = `{"currentPassword":"old-password","newPassword":"new-password"}`
	w = send("PUT", "/password", change, benToken, refresh, access)
	assert.Equal(t, http.StatusUnauthorized, w.Code)

	// Ana's does, and the session goes on under the new token version.
	users.On("ChangePassword", ana, mock.Anything).Return(4, nil).Once()
	changed, _ := session(send("PUT", "/password", change, anaToken, refresh, access))
	session(send("POST", "/refresh", "", anaToken, changed, ""))
	w = send("POST", "/refresh", "", anaToken, refresh, "")
	assert.Equal(t, http.StatusUnauthorized, w.Code, "the session from before the change is over")

	// One entry for the sign-in, none for the rest, and no token anywhere.
	require.Len(t, auditLog.Calls, 1)
	entry := auditLog.Calls[0].Arguments.Get(0).(*models.AuditLog)
	assert.Nil(t, entry.ProjectID)
	assert.Equal(t, &ana.ID, entry.UserID)
	assert.Equal(t, "sign_in", entry.Action)
	assert.Equal(t, models.AuditDetails{"method": "jwt", "provider": "Teleport"}, entry.Details)
	written, err := json.Marshal(entry)
	require.NoError(t, err)
	for _, token := range []string{anaToken, benToken, forged, refresh, access} {
		assert.NotContains(t, logged.String(), token)
		assert.NotContains(t, string(written), token)
	}
}
