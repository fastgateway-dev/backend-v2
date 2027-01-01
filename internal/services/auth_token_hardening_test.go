package services_test

import (
	"context"
	"testing"
	"time"

	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/services"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

const testJWTSecret = "test-secret-key-for-testing-only"

func activeUser(version int) *models.User {
	return &models.User{
		ID:           uuid.New(),
		Username:     "testuser",
		Role:         models.UserRoleUser,
		IsActive:     true,
		TokenVersion: version,
	}
}

// signLegacy signs claims the way releases before token types did: no typ,
// no ver. Such a token must not work after the upgrade, or a refresh token
// issued before it would keep working as a 7-day access token.
func signLegacy(t *testing.T, userID uuid.UUID, method jwt.SigningMethod) string {
	t.Helper()
	claims := jwt.MapClaims{
		"userId": userID.String(),
		"exp":    time.Now().Add(time.Hour).Unix(),
	}
	s, err := jwt.NewWithClaims(method, claims).SignedString([]byte(testJWTSecret))
	require.NoError(t, err)
	return s
}

func TestAuthService_RefreshTokenIsNotAnAccessToken(t *testing.T) {
	svc, repo, _ := newTestAuthService()
	user := activeUser(0)
	_, refresh, err := svc.GenerateTokensForUser(user)
	require.NoError(t, err)
	repo.On("GetByID", user.ID).Return(user, nil).Maybe()

	got, err := svc.ValidateToken(refresh)

	assert.Nil(t, got)
	assert.EqualError(t, err, "invalid token")
}

func TestAuthService_AccessTokenCannotRefresh(t *testing.T) {
	svc, repo, _ := newTestAuthService()
	user := activeUser(0)
	access, _, err := svc.GenerateTokensForUser(user)
	require.NoError(t, err)
	repo.On("GetByID", user.ID).Return(user, nil).Maybe()

	resp, err := svc.RefreshToken(context.Background(), access, nil)

	assert.Nil(t, resp)
	assert.EqualError(t, err, "invalid refresh token")
}

func TestAuthService_LegacyTokenWithoutTypeIsRejected(t *testing.T) {
	svc, repo, _ := newTestAuthService()
	user := activeUser(0)
	repo.On("GetByID", user.ID).Return(user, nil).Maybe()
	legacy := signLegacy(t, user.ID, jwt.SigningMethodHS256)

	_, err := svc.ValidateToken(legacy)
	assert.EqualError(t, err, "invalid token")

	_, err = svc.RefreshToken(context.Background(), legacy, nil)
	assert.EqualError(t, err, "invalid refresh token")
}

func TestAuthService_OnlyHS256IsAccepted(t *testing.T) {
	svc, repo, _ := newTestAuthService()
	user := activeUser(0)
	repo.On("GetByID", user.ID).Return(user, nil).Maybe()
	claims := jwt.MapClaims{
		"userId": user.ID.String(),
		"typ":    "access",
		"ver":    0,
		"exp":    time.Now().Add(time.Hour).Unix(),
	}
	tok, err := jwt.NewWithClaims(jwt.SigningMethodHS512, claims).SignedString([]byte(testJWTSecret))
	require.NoError(t, err)

	_, err = svc.ValidateToken(tok)

	assert.EqualError(t, err, "invalid token")
}

func TestAuthService_RevokedVersionEndsAccessAndRefresh(t *testing.T) {
	svc, repo, _ := newTestAuthService()
	issued := activeUser(3)
	access, refresh, err := svc.GenerateTokensForUser(issued)
	require.NoError(t, err)

	// The user's sessions were revoked after these tokens were issued.
	current := *issued
	current.TokenVersion = 4
	repo.On("GetByID", issued.ID).Return(&current, nil)

	_, err = svc.ValidateToken(access)
	assert.EqualError(t, err, "token revoked")

	resp, err := svc.RefreshToken(context.Background(), refresh, nil)
	assert.Nil(t, resp)
	assert.EqualError(t, err, "token revoked")
}

func TestAuthService_CurrentVersionStillWorks(t *testing.T) {
	svc, repo, _ := newTestAuthService()
	user := activeUser(7)
	access, refresh, err := svc.GenerateTokensForUser(user)
	require.NoError(t, err)
	repo.On("GetByID", user.ID).Return(user, nil)

	got, err := svc.ValidateToken(access)
	require.NoError(t, err)
	assert.Equal(t, user.ID, got.ID)

	resp, err := svc.RefreshToken(context.Background(), refresh, nil)
	require.NoError(t, err)
	assert.NotEmpty(t, resp.AccessToken)
	assert.NotEmpty(t, resp.RefreshToken)
}

func TestAuthService_RevokeSessionsBumpsVersion(t *testing.T) {
	svc, repo, _ := newTestAuthService()
	id := uuid.New()
	repo.On("BumpTokenVersion", id).Return(5, nil).Once()

	require.NoError(t, svc.RevokeSessions(id))

	repo.AssertExpectations(t)
}

func TestAuthService_ChangePasswordRevokesOldTokensAndIssuesNew(t *testing.T) {
	svc, repo, _ := newTestAuthService()
	hash, _ := services.HashPassword("old-password")
	user := activeUser(2)
	user.PasswordHash = &hash
	oldAccess, oldRefresh, err := svc.GenerateTokensForUser(user)
	require.NoError(t, err)

	var order []string
	repo.On("GetByID", user.ID).Return(user, nil).Once()
	repo.On("Update", mock.AnythingOfType("*models.User")).
		Run(func(mock.Arguments) { order = append(order, "update") }).Return(nil).Once()
	repo.On("BumpTokenVersion", user.ID).
		Run(func(mock.Arguments) { order = append(order, "bump") }).Return(3, nil).Once()

	resp, err := svc.ChangePassword(context.Background(), user.ID, "old-password", "new-password-123", oldRefresh, nil)

	require.NoError(t, err)
	assert.Equal(t, []string{"update", "bump"}, order)
	require.NotNil(t, resp)

	// New tokens carry the new version; the old access token does not.
	after := *user
	after.TokenVersion = 3
	repo.On("GetByID", user.ID).Return(&after, nil)

	_, err = svc.ValidateToken(resp.AccessToken)
	assert.NoError(t, err)
	_, err = svc.RefreshToken(context.Background(), resp.RefreshToken, nil)
	assert.NoError(t, err)
	_, err = svc.ValidateToken(oldAccess)
	assert.EqualError(t, err, "token revoked")
}
