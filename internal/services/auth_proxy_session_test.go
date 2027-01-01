package services_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/fastgateway-dev/backend-v2/internal/config"
	"github.com/fastgateway-dev/backend-v2/internal/mocks"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/proxyjwt"
	"github.com/fastgateway-dev/backend-v2/internal/services"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// proxySession is a session that started with a proxy's JWT. Only the
// repositories and the verifier are mocks, and they panic on a call that a
// test does not set up.
type proxySession struct {
	auth     *services.AuthService
	users    *mocks.MockUserRepository
	settings *mocks.MockSSOConfigRepository
	verifier *mocks.MockProxyTokenVerifier
	user     *models.User
	refresh  string
}

func newProxySession(t *testing.T) *proxySession {
	t.Helper()
	s := &proxySession{users: mocks.NewMockUserRepository(t), user: activeUser(3)}
	s.user.Email = "ana@example.com"

	var authenticator *services.ProxyJWTAuthenticator
	authenticator, s.settings, s.verifier = newTestProxyAuthenticator(t)
	cfg := &config.Config{JWTSecret: testJWTSecret, JWTExpiry: time.Hour, RefreshTokenExpiry: 24 * time.Hour}
	s.auth = services.NewAuthService(services.AuthServiceDeps{
		UserRepo:      s.users,
		APITokenRepo:  new(mocks.MockAPITokenRepository),
		Config:        cfg,
		SSO:           noForceSSOPolicy{},
		Settings:      configExpirySettings{cfg: cfg},
		ProxySessions: authenticator,
	})

	login, err := s.auth.IssueProxyJWTTokens(s.user)
	require.NoError(t, err)
	s.refresh = login.RefreshToken
	return s
}

// tokenType returns the typ claim of one of FastGateway's own tokens.
func tokenType(t *testing.T, token string) string {
	t.Helper()
	claims := jwt.MapClaims{}
	_, err := jwt.ParseWithClaims(token, claims, func(*jwt.Token) (any, error) { return []byte(testJWTSecret), nil })
	require.NoError(t, err)
	typ, _ := claims["typ"].(string)
	return typ
}

func TestIssueProxyJWTTokens(t *testing.T) {
	s := newProxySession(t)
	s.users.On("GetByID", s.user.ID).Return(s.user, nil)

	login, err := s.auth.IssueProxyJWTTokens(s.user)

	require.NoError(t, err)
	assert.Equal(t, "refresh-jwt", tokenType(t, login.RefreshToken))
	assert.Equal(t, s.user, login.User)
	assert.False(t, login.RefreshExpiresAt.IsZero())
	user, err := s.auth.ValidateToken(login.AccessToken)
	require.NoError(t, err)
	assert.Equal(t, s.user.ID, user.ID)
}

func TestProxyRefreshTokenIsNotAnAccessToken(t *testing.T) {
	s := newProxySession(t)
	user, err := s.auth.ValidateToken(s.refresh)
	assert.Nil(t, user)
	assert.EqualError(t, err, "invalid token")
}

func TestRefreshToken_ProxySession(t *testing.T) {
	noToken := fmt.Errorf("%w: Teleport: no_header", proxyjwt.ErrNoValidToken)
	noKeys := fmt.Errorf("%w: Teleport: keys_unavailable", proxyjwt.ErrKeysUnavailable)
	enabled := &models.SSOConfig{JWTEnabled: true}
	identity := func(policy models.SSOConfig, email string) func(*proxySession) {
		return func(s *proxySession) { signedInAs(s.settings, s.verifier, policy, email) }
	}
	verifyFails := func(err error) func(*proxySession) {
		return func(s *proxySession) {
			s.settings.On("Get").Return(enabled, nil)
			s.settings.On("ListJWTProviders").Return(nil, nil)
			s.verifier.On("Verify", mock.Anything, mock.Anything, mock.Anything).Return(nil, err)
		}
	}

	for _, tc := range []struct {
		name  string
		setUp func(*proxySession)
	}{
		{"the same email", identity(models.SSOConfig{}, "ana@example.com")},
		{"the same email in another case", identity(models.SSOConfig{}, "Ana@Example.com")},
		{"an email still allowed", identity(models.SSOConfig{AllowedDomains: []string{"example.com"}}, "ana@example.com")},
	} {
		t.Run("continues: "+tc.name, func(t *testing.T) {
			s := newProxySession(t)
			s.users.On("GetByID", s.user.ID).Return(s.user, nil)
			tc.setUp(s)

			login, err := s.auth.RefreshToken(context.Background(), s.refresh, nil)

			require.NoError(t, err)
			assert.Equal(t, "refresh-jwt", tokenType(t, login.RefreshToken))
			assert.Equal(t, "access", tokenType(t, login.AccessToken))
		})
	}

	for _, tc := range []struct {
		name  string
		setUp func(*proxySession)
		log   string
	}{
		{"no valid JWT", verifyFails(noToken), "Teleport: no_header"},
		{"JWT turned off", func(s *proxySession) {
			s.settings.On("Get").Return(&models.SSOConfig{Enabled: true}, nil)
		}, "JWT sign-in is off"},
		{"no settings", func(s *proxySession) {
			s.settings.On("Get").Return(nil, gorm.ErrRecordNotFound)
		}, "JWT sign-in is off"},
		{"a different email", identity(models.SSOConfig{}, "ben@example.com"), "names another person"},
		{"a domain no longer allowed", identity(models.SSOConfig{AllowedDomains: []string{"example.org"}}, "ana@example.com"), "not allowed"},
		{"an email no longer allowed", identity(models.SSOConfig{AllowedEmails: []string{"ben@example.com"}}, "ana@example.com"), "not in the allowed list"},
	} {
		t.Run("ends: "+tc.name, func(t *testing.T) {
			logged := captureLog(t)
			s := newProxySession(t)
			s.users.On("GetByID", s.user.ID).Return(s.user, nil)
			tc.setUp(s)

			login, err := s.auth.RefreshToken(context.Background(), s.refresh, nil)

			assert.Nil(t, login)
			assert.EqualError(t, err, "the proxy no longer confirms this sign-in")
			assert.NotErrorIs(t, err, services.ErrSessionCheckUnavailable)
			assert.Contains(t, logged.String(), tc.log)
			assert.Contains(t, logged.String(), s.user.ID.String())
			assert.NotContains(t, logged.String(), s.refresh)
		})
	}

	for _, tc := range []struct {
		name  string
		setUp func(*proxySession)
		cause error
	}{
		{"keys unavailable", verifyFails(noKeys), noKeys},
		{"the client disconnected", verifyFails(context.Canceled), context.Canceled},
		{"settings can't be read", func(s *proxySession) {
			s.settings.On("Get").Return(nil, errDatabase)
		}, errDatabase},
		{"providers can't be read", func(s *proxySession) {
			s.settings.On("Get").Return(enabled, nil)
			s.settings.On("ListJWTProviders").Return(nil, errDatabase)
		}, errDatabase},
	} {
		t.Run("can't be checked: "+tc.name, func(t *testing.T) {
			s := newProxySession(t)
			s.users.On("GetByID", s.user.ID).Return(s.user, nil)
			tc.setUp(s)

			login, err := s.auth.RefreshToken(context.Background(), s.refresh, nil)

			assert.Nil(t, login)
			assert.ErrorIs(t, err, services.ErrSessionCheckUnavailable)
			assert.ErrorIs(t, err, tc.cause, "the cause is there for the log")
		})
	}

	t.Run("the verifier gets the request's context and headers", func(t *testing.T) {
		s := newProxySession(t)
		ctx := context.WithValue(context.Background(), contextKey{}, "request")
		h := http.Header{"Teleport-Jwt-Assertion": {"token"}}
		s.users.On("GetByID", s.user.ID).Return(s.user, nil)
		s.settings.On("Get").Return(enabled, nil)
		s.settings.On("ListJWTProviders").Return(nil, nil)
		s.verifier.On("Verify", ctx, h, mock.Anything).Return(&proxyjwt.Identity{Email: s.user.Email}, nil).Once()

		_, err := s.auth.RefreshToken(ctx, s.refresh, h)

		assert.NoError(t, err)
	})

	// FastGateway's own checks come first: the settings and the verifier are
	// not set up here, so asking them would panic.
	for _, tc := range []struct {
		name   string
		change func(*models.User)
		want   string
	}{
		{"revoked", func(u *models.User) { u.TokenVersion++ }, "token revoked"},
		{"deactivated", func(u *models.User) { u.IsActive = false }, "user account is disabled"},
	} {
		t.Run("the proxy is not asked about a user who is "+tc.name, func(t *testing.T) {
			s := newProxySession(t)
			current := *s.user
			tc.change(&current)
			s.users.On("GetByID", s.user.ID).Return(&current, nil)

			login, err := s.auth.RefreshToken(context.Background(), s.refresh, nil)

			assert.Nil(t, login)
			assert.EqualError(t, err, tc.want)
		})
	}
}

func TestRefreshToken_OtherSessionsDoNotAskTheProxy(t *testing.T) {
	s := newProxySession(t) // asking the proxy would panic
	s.users.On("GetByID", s.user.ID).Return(s.user, nil)
	_, refresh, err := s.auth.GenerateTokensForUser(s.user)
	require.NoError(t, err)

	login, err := s.auth.RefreshToken(context.Background(), refresh, nil)

	require.NoError(t, err)
	assert.Equal(t, "refresh", tokenType(t, login.RefreshToken))
}

func TestRefreshToken_UserLookupFails(t *testing.T) {
	for _, typ := range []string{"refresh", "refresh-jwt"} {
		t.Run(typ, func(t *testing.T) {
			s := newProxySession(t)
			token := s.refresh
			if typ == "refresh" {
				var err error
				_, token, err = s.auth.GenerateTokensForUser(s.user)
				require.NoError(t, err)
			}
			require.Equal(t, typ, tokenType(t, token))

			s.users.On("GetByID", s.user.ID).Return(nil, errDatabase).Once()
			login, err := s.auth.RefreshToken(context.Background(), token, nil)
			assert.Nil(t, login)
			assert.ErrorIs(t, err, services.ErrSessionCheckUnavailable)
			assert.ErrorIs(t, err, errDatabase)

			s.users.On("GetByID", s.user.ID).Return(nil, gorm.ErrRecordNotFound).Once()
			login, err = s.auth.RefreshToken(context.Background(), token, nil)
			assert.Nil(t, login)
			assert.EqualError(t, err, "user not found")
		})
	}
}

// The auth middleware treats every error the same, so this stays as it was.
func TestValidateToken_UserLookupFails(t *testing.T) {
	s := newProxySession(t)
	access, _, err := s.auth.GenerateTokensForUser(s.user)
	require.NoError(t, err)
	s.users.On("GetByID", s.user.ID).Return(nil, errDatabase)

	user, err := s.auth.ValidateToken(access)

	assert.Nil(t, user)
	assert.Equal(t, errDatabase, err)
}

func TestChangePassword_KeepsTheSessionType(t *testing.T) {
	hash, err := services.HashPassword("old-password")
	require.NoError(t, err)

	// refreshTokenOf signs a refresh token that expires in the given time.
	refreshTokenOf := func(t *testing.T, user *models.User, typ string, expiresIn time.Duration) string {
		t.Helper()
		token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
			"userId": user.ID.String(), "typ": typ, "ver": user.TokenVersion,
			"exp": time.Now().Add(expiresIn).Unix(),
		}).SignedString([]byte(testJWTSecret))
		require.NoError(t, err)
		return token
	}

	for _, tc := range []struct {
		name   string
		cookie func(t *testing.T, user *models.User) string
		want   string // empty: no refresh token
	}{
		{"password or OIDC session", func(t *testing.T, u *models.User) string {
			return refreshTokenOf(t, u, "refresh", time.Hour)
		}, "refresh"},
		{"JWT session", func(t *testing.T, u *models.User) string {
			return refreshTokenOf(t, u, "refresh-jwt", time.Hour)
		}, "refresh-jwt"},
		{"no cookie", func(*testing.T, *models.User) string { return "" }, ""},
		{"expired", func(t *testing.T, u *models.User) string {
			return refreshTokenOf(t, u, "refresh", -time.Minute)
		}, ""},
		{"another user's", func(t *testing.T, u *models.User) string {
			other := *u
			other.ID = uuid.New()
			return refreshTokenOf(t, &other, "refresh", time.Hour)
		}, ""},
		{"revoked", func(t *testing.T, u *models.User) string {
			old := *u
			old.TokenVersion--
			return refreshTokenOf(t, &old, "refresh", time.Hour)
		}, ""},
		{"an access token", func(t *testing.T, u *models.User) string {
			return refreshTokenOf(t, u, "access", time.Hour)
		}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newProxySession(t)
			s.user.PasswordHash = &hash
			cookie := tc.cookie(t, s.user)
			s.users.On("GetByID", s.user.ID).Return(s.user, nil)
			s.users.On("Update", mock.Anything).Return(nil).Once()
			s.users.On("BumpTokenVersion", s.user.ID).Return(s.user.TokenVersion+1, nil).Once()

			login, err := s.auth.ChangePassword(s.user.ID, "old-password", "new-password-123", cookie)

			require.NoError(t, err)
			_, err = s.auth.ValidateToken(login.AccessToken)
			assert.NoError(t, err, "the access token has the new version")
			assert.False(t, login.ExpiresAt.IsZero())
			if tc.want == "" {
				assert.Empty(t, login.RefreshToken)
				return
			}
			assert.Equal(t, tc.want, tokenType(t, login.RefreshToken))
		})
	}
}
