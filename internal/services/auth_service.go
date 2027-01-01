package services

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/fastgateway-dev/backend-v2/internal/config"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/proxyjwt"
	"github.com/fastgateway-dev/backend-v2/internal/repository"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
)

// SSOPolicy reports whether a user must authenticate through SSO.
// It is all AuthService needs from the SSO side (auth_service.go Login).
//
// AuthService declares it rather than importing *SSOService: SSOService needs
// *AuthService as its TokenIssuer, so a concrete dependency here would be a
// construction cycle. *ForceSSOPolicy and *SSOService both satisfy it; main.go
// passes the former, which needs only the SSO config repository and so can be
// built before either service.
type SSOPolicy interface {
	ShouldForceSSO(email string, role models.UserRole) bool
}

// TokenExpirySettings is the only thing AuthService needs from
// SystemSettingsService: the effective token lifetimes, which fall back to the
// process configuration when no setting is stored.
// *SystemSettingsService satisfies it structurally.
type TokenExpirySettings interface {
	GetJWTExpiry() time.Duration
	GetRefreshTokenExpiry() time.Duration
}

// ProxySessionChecker checks that the proxy JWT on a request still lets in the
// person with this email. *ProxyJWTAuthenticator satisfies it.
type ProxySessionChecker interface {
	CheckSession(ctx context.Context, h http.Header, email string) error
}

// AuthService handles authentication logic
type AuthService struct {
	userRepo      repository.UserRepositoryInterface
	apiTokenRepo  repository.APITokenRepositoryInterface
	config        *config.Config
	sso           SSOPolicy
	settings      TokenExpirySettings
	proxySessions ProxySessionChecker
}

// AuthServiceDeps carries everything AuthService needs. Every field is
// required: before Phase 2E SSO and Settings arrived through SetSSOService and
// SetSystemSettingsService, and three nil-guards existed to tolerate the ones
// that might not have been called.
type AuthServiceDeps struct {
	UserRepo     repository.UserRepositoryInterface
	APITokenRepo repository.APITokenRepositoryInterface
	Config       *config.Config

	// SSO decides whether a user is barred from password login. See SSOPolicy.
	SSO SSOPolicy

	// Settings supplies the effective access/refresh token lifetimes.
	// See TokenExpirySettings.
	Settings TokenExpirySettings

	// ProxySessions checks the sessions that started with a proxy JWT, on
	// every refresh. See ProxySessionChecker.
	ProxySessions ProxySessionChecker
}

// NewAuthService builds a fully-wired AuthService. It panics if a required
// dependency is missing: before Phase 2E these arrived through setters after
// construction, so a forgotten wiring line degraded silently at runtime
// instead of failing at start-up. Master design section 6.6.
func NewAuthService(deps AuthServiceDeps) *AuthService {
	var missing []string
	if deps.UserRepo == nil {
		missing = append(missing, "UserRepo")
	}
	if deps.APITokenRepo == nil {
		missing = append(missing, "APITokenRepo")
	}
	if deps.Config == nil {
		missing = append(missing, "Config")
	}
	if deps.SSO == nil {
		missing = append(missing, "SSO")
	}
	if deps.Settings == nil {
		missing = append(missing, "Settings")
	}
	if deps.ProxySessions == nil {
		missing = append(missing, "ProxySessions")
	}
	if len(missing) > 0 {
		panic("services.NewAuthService: missing required dependency: " + strings.Join(missing, ", "))
	}

	return &AuthService{
		userRepo:      deps.UserRepo,
		apiTokenRepo:  deps.APITokenRepo,
		config:        deps.Config,
		sso:           deps.SSO,
		settings:      deps.Settings,
		proxySessions: deps.ProxySessions,
	}
}

// Token types. An access token authenticates API calls; a refresh token is
// only good for /auth/refresh. They are signed with the same secret, so the
// type claim is what keeps a long-lived refresh token from being used as an
// access token.
const (
	tokenTypeAccess  = "access"
	tokenTypeRefresh = "refresh"
	// tokenTypeRefreshProxy is the refresh token of a session that started
	// with a proxy JWT. Each refresh needs a valid one for the same person.
	// It is a type of its own so that older releases, which don't check the
	// proxy, refuse it.
	tokenTypeRefreshProxy = "refresh-jwt"
)

// Claims represents JWT claims
type Claims struct {
	UserID   string `json:"userId"`
	Username string `json:"username"`
	Role     string `json:"role"`
	// TokenType is one of the token types above. Tokens issued before it
	// existed have none and are refused.
	TokenType string `json:"typ"`
	// TokenVersion must equal the user's current token_version.
	TokenVersion int `json:"ver"`
	jwt.RegisteredClaims
}

// LoginResponse represents the login response. The refresh token never goes
// in a response body: handlers put it in an HttpOnly cookie.
type LoginResponse struct {
	AccessToken      string       `json:"accessToken"`
	RefreshToken     string       `json:"-"`
	RefreshExpiresAt time.Time    `json:"-"`
	ExpiresAt        time.Time    `json:"expiresAt"`
	User             *models.User `json:"user"`
}

// ErrSessionCheckUnavailable means that a session or sign-in could not be
// checked, for example because the database or the proxy's keys are
// unavailable. It may still be good, so a session must not end. An error that
// wraps it also has the cause, which is for the log only.
var ErrSessionCheckUnavailable = errors.New("can't check your sign-in right now, try again")

// ErrAccountChanged means that someone changed the account while its user was
// changing the password, for example an owner who reset or deactivated it. The
// password was not changed, and the session must end.
var ErrAccountChanged = errors.New("your account changed while the password was being changed; sign in again")

// ErrPasswordChangeFailed means that the password was not changed because of a
// failure that is not the user's. An error that wraps it also has the cause,
// which is for the log only.
var ErrPasswordChangeFailed = errors.New("can't change the password right now, try again")

// ErrProxySessionEnded means that a session started with a proxy JWT, and the
// proxy JWT on the request no longer lets its person in. The session must end.
var ErrProxySessionEnded = errors.New("the proxy no longer confirms this sign-in")

var (
	errInvalidToken = errors.New("invalid token")
	errTokenRevoked = errors.New("token revoked")
)

// parseClaims checks signature, expiry and type. Any failure is
// errInvalidToken.
func (s *AuthService) parseClaims(tokenString string, wantTypes ...string) (*Claims, error) {
	claims := &Claims{}
	token, err := jwt.ParseWithClaims(tokenString, claims, func(token *jwt.Token) (interface{}, error) {
		return []byte(s.config.JWTSecret), nil
	}, jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}), jwt.WithExpirationRequired())
	if err != nil || !token.Valid || !slices.Contains(wantTypes, claims.TokenType) {
		return nil, errInvalidToken
	}
	return claims, nil
}

// parseToken checks signature, expiry, type and version, and returns the
// token's user and its type, which is one of wantTypes. An unusable token
// returns errInvalidToken; a token from before the user's last revocation
// returns errTokenRevoked; a lookup failure is returned as is.
func (s *AuthService) parseToken(tokenString string, wantTypes ...string) (user *models.User, tokenType string, err error) {
	claims, err := s.parseClaims(tokenString, wantTypes...)
	if err != nil {
		return nil, "", err
	}

	userID, err := uuid.Parse(claims.UserID)
	if err != nil {
		return nil, "", errInvalidToken
	}

	user, err = s.userRepo.GetByID(userID)
	if err != nil {
		return nil, "", err
	}
	if user.TokenVersion != claims.TokenVersion {
		return nil, "", errTokenRevoked
	}
	return user, claims.TokenType, nil
}

// RevokeSessions ends every access and refresh token issued for the user so
// far, on every device. API tokens are separate and stay valid.
func (s *AuthService) RevokeSessions(userID uuid.UUID) error {
	_, err := s.userRepo.BumpTokenVersion(userID)
	return err
}

// IssueProxyJWTTokens returns the tokens of a new session for a person whom a
// proxy JWT signed in. The caller must have checked the JWT and the account.
func (s *AuthService) IssueProxyJWTTokens(user *models.User) (*LoginResponse, error) {
	return s.issueTokens(user, tokenTypeRefreshProxy)
}

// issueTokens returns a fresh access and refresh token for the user's current
// token version. refreshType is the type of the refresh token.
func (s *AuthService) issueTokens(user *models.User, refreshType string) (*LoginResponse, error) {
	accessToken, expiresAt, err := s.generateAccessToken(user)
	if err != nil {
		return nil, err
	}
	refreshToken, refreshExpiresAt, err := s.generateRefreshToken(user, refreshType)
	if err != nil {
		return nil, err
	}
	return &LoginResponse{
		AccessToken:      accessToken,
		RefreshToken:     refreshToken,
		RefreshExpiresAt: refreshExpiresAt,
		ExpiresAt:        expiresAt,
		User:             user,
	}, nil
}

// Login authenticates a user and returns tokens. The error wraps
// ErrSessionCheckUnavailable when the user could not be looked up; any other
// error refuses the sign-in.
func (s *AuthService) Login(username, password string) (*LoginResponse, error) {
	user, err := s.userRepo.GetByUsername(username)
	// An unknown username answers like a wrong password.
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, errors.New("invalid credentials")
	}
	if err != nil {
		return nil, fmt.Errorf("%w: find the user: %w", ErrSessionCheckUnavailable, err)
	}

	if !user.IsActive {
		return nil, errors.New("user account is disabled")
	}

	// Check if user is OIDC-only (no password set, SSO provider)
	if user.AuthProvider == "oidc" {
		return nil, errors.New("please use SSO to log in")
	}

	// Check if force SSO applies to this user.
	if s.sso.ShouldForceSSO(user.Email, user.Role) {
		return nil, errors.New("please use SSO to log in")
	}

	// Check password is set
	if user.PasswordHash == nil {
		return nil, errors.New("invalid credentials")
	}
	if err := bcrypt.CompareHashAndPassword([]byte(*user.PasswordHash), []byte(password)); err != nil {
		return nil, errors.New("invalid credentials")
	}

	return s.issueTokens(user, tokenTypeRefresh)
}

// RefreshToken exchanges a valid refresh token for a new access token and a new
// refresh token of the same type. Only a refresh token of the user's current
// token version works. When the session started with a proxy JWT, h must hold a
// valid one for the same person. The error wraps ErrSessionCheckUnavailable
// when the session could not be checked; any other error ends it.
func (s *AuthService) RefreshToken(ctx context.Context, refreshToken string, h http.Header) (*LoginResponse, error) {
	user, tokenType, err := s.parseToken(refreshToken, tokenTypeRefresh, tokenTypeRefreshProxy)
	switch {
	case errors.Is(err, errInvalidToken):
		return nil, errors.New("invalid refresh token")
	case errors.Is(err, errTokenRevoked):
		return nil, err
	case errors.Is(err, gorm.ErrRecordNotFound):
		return nil, errors.New("user not found")
	case err != nil:
		return nil, fmt.Errorf("%w: find the user: %w", ErrSessionCheckUnavailable, err)
	}

	if !user.IsActive {
		return nil, errors.New("user account is disabled")
	}

	if tokenType == tokenTypeRefreshProxy {
		if err := s.checkProxySession(ctx, h, user); err != nil {
			return nil, err
		}
	}
	return s.issueTokens(user, tokenType)
}

// checkProxySession returns ErrProxySessionEnded when the proxy JWT in h does
// not let the user in any more. Every error it does not know counts as "could
// not be checked", so that a failure never ends a valid session.
func (s *AuthService) checkProxySession(ctx context.Context, h http.Header, user *models.User) error {
	err := s.proxySessions.CheckSession(ctx, h, user.Email)
	if err == nil {
		return nil
	}
	var denied *SignInDeniedError
	if errors.Is(err, proxyjwt.ErrNoValidToken) || errors.Is(err, errAnotherPerson) || errors.As(err, &denied) {
		log.Printf("Refused the proxy session of user %s: %v", user.ID, err)
		return ErrProxySessionEnded
	}
	return fmt.Errorf("%w: %w", ErrSessionCheckUnavailable, err)
}

// ValidateToken validates a JWT token and returns the user
func (s *AuthService) ValidateToken(tokenString string) (*models.User, error) {
	user, _, err := s.parseToken(tokenString, tokenTypeAccess)
	return user, err
}

// ValidateAPIToken validates an API token and returns the user
func (s *AuthService) ValidateAPIToken(tokenString string) (*models.User, error) {
	hash := hashToken(tokenString)
	token, err := s.apiTokenRepo.GetByTokenHash(hash)
	if err != nil {
		return nil, errors.New("invalid API token")
	}

	if token.ExpiresAt != nil && token.ExpiresAt.Before(time.Now()) {
		return nil, errors.New("API token expired")
	}

	// Update last used
	_ = s.apiTokenRepo.UpdateLastUsed(token.ID)

	return &token.User, nil
}

// CreateAPIToken creates a new API token
func (s *AuthService) CreateAPIToken(userID uuid.UUID, name string, expiresAt *time.Time) (*models.APIToken, string, error) {
	// Check token limit (max 10 per user)
	count, err := s.apiTokenRepo.CountByUserID(userID)
	if err != nil {
		return nil, "", errors.New("failed to check token count")
	}
	if count >= 10 {
		return nil, "", errors.New("maximum number of API tokens reached (10)")
	}

	// Generate random token
	rawToken, err := generateRandomToken(32)
	if err != nil {
		return nil, "", err
	}

	token := &models.APIToken{
		UserID:    userID,
		Name:      name,
		TokenHash: hashToken(rawToken),
		ExpiresAt: expiresAt,
	}

	if err := s.apiTokenRepo.Create(token); err != nil {
		return nil, "", err
	}

	return token, rawToken, nil
}

// ListAPITokens lists API tokens for a user
func (s *AuthService) ListAPITokens(userID uuid.UUID) ([]models.APIToken, error) {
	return s.apiTokenRepo.ListByUserID(userID)
}

// CountAPITokens counts API tokens for a user
func (s *AuthService) CountAPITokens(userID uuid.UUID) (int64, error) {
	return s.apiTokenRepo.CountByUserID(userID)
}

// RevokeAPIToken revokes an API token
func (s *AuthService) RevokeAPIToken(tokenID, userID uuid.UUID) error {
	token, err := s.apiTokenRepo.GetByID(tokenID)
	if err != nil {
		return err
	}

	if token.UserID != userID {
		return errors.New("token not found")
	}

	return s.apiTokenRepo.Delete(tokenID)
}

// maxPasswordBytes is the longest password that bcrypt takes.
const maxPasswordBytes = 72

// HashPassword hashes a password
func HashPassword(password string) (string, error) {
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return "", err
	}
	return string(hash), nil
}

// ChangePassword changes a user's password and revokes every session of the
// user, on every device. refreshToken is the one of the caller's own session.
// When it is valid, that session carries on with the tokens returned, whose
// refresh token has the same type. Otherwise the response is nil: nobody can
// tell whether the caller's session needs the proxy's consent.
//
// When the session started with a proxy JWT, h must hold a valid one for the
// same person, as in RefreshToken. The error is ErrProxySessionEnded when it
// does not, and wraps ErrSessionCheckUnavailable when that could not be
// checked. It is ErrAccountChanged when the account changed since the checks,
// and wraps ErrPasswordChangeFailed when the database or the hashing failed.
// The password is changed only when there is no error.
func (s *AuthService) ChangePassword(ctx context.Context, userID uuid.UUID, currentPassword, newPassword, refreshToken string, h http.Header) (*LoginResponse, error) {
	user, err := s.userRepo.GetByID(userID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, errors.New("user not found")
	}
	if err != nil {
		return nil, fmt.Errorf("%w: find the user: %w", ErrPasswordChangeFailed, err)
	}

	// Validate current password
	if user.PasswordHash == nil {
		return nil, errors.New("password login not available for this account")
	}
	if err := bcrypt.CompareHashAndPassword([]byte(*user.PasswordHash), []byte(currentPassword)); err != nil {
		return nil, errors.New("current password is incorrect")
	}

	// Validate new password
	if len(newPassword) < 8 {
		return nil, errors.New("new password must be at least 8 characters")
	}
	if len(newPassword) > maxPasswordBytes {
		return nil, fmt.Errorf("new password must be at most %d bytes", maxPasswordBytes)
	}

	// Hash new password
	newHash, err := HashPassword(newPassword)
	if err != nil {
		return nil, fmt.Errorf("%w: hash the password: %w", ErrPasswordChangeFailed, err)
	}

	refreshType := s.refreshTypeFor(user, refreshToken)
	if refreshType == tokenTypeRefreshProxy {
		if err := s.checkProxySession(ctx, h, user); err != nil {
			return nil, err
		}
	}

	// The proxy check can take seconds, so this saves only if the account is
	// still the one that was checked.
	version, err := s.userRepo.ChangePassword(user, newHash)
	if errors.Is(err, repository.ErrUserChanged) {
		return nil, ErrAccountChanged
	}
	if err != nil {
		return nil, fmt.Errorf("%w: save the password: %w", ErrPasswordChangeFailed, err)
	}
	user.PasswordHash = &newHash
	user.TokenVersion = version

	if refreshType == "" {
		return nil, nil
	}
	return s.issueTokens(user, refreshType)
}

// refreshTypeFor returns the type of a refresh token, or "" when it is not a
// valid one of this user.
func (s *AuthService) refreshTypeFor(user *models.User, refreshToken string) string {
	claims, err := s.parseClaims(refreshToken, tokenTypeRefresh, tokenTypeRefreshProxy)
	if err != nil || claims.UserID != user.ID.String() || claims.TokenVersion != user.TokenVersion {
		return ""
	}
	return claims.TokenType
}

// GenerateTokensForUser generates access and refresh tokens for a given user.
// This is a public wrapper used by SSOService to generate tokens after SSO authentication.
func (s *AuthService) GenerateTokensForUser(user *models.User) (accessToken, refreshToken string, err error) {
	access, _, err := s.generateAccessToken(user)
	if err != nil {
		return "", "", err
	}

	refresh, _, err := s.generateRefreshToken(user, tokenTypeRefresh)
	if err != nil {
		return "", "", err
	}

	return access, refresh, nil
}

func (s *AuthService) generateAccessToken(user *models.User) (string, time.Time, error) {
	// SystemSettingsService.GetJWTExpiry falls back to config.JWTExpiry when
	// nothing is stored, so there is no second fallback to make here.
	expiresAt := time.Now().Add(s.settings.GetJWTExpiry())
	claims := &Claims{
		UserID:       user.ID.String(),
		Username:     user.Username,
		Role:         string(user.Role),
		TokenType:    tokenTypeAccess,
		TokenVersion: user.TokenVersion,
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(expiresAt),
			IssuedAt:  jwt.NewNumericDate(time.Now()),
			Subject:   user.ID.String(),
		},
	}

	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	tokenString, err := token.SignedString([]byte(s.config.JWTSecret))
	if err != nil {
		return "", time.Time{}, err
	}

	return tokenString, expiresAt, nil
}

func (s *AuthService) generateRefreshToken(user *models.User, tokenType string) (string, time.Time, error) {
	// SystemSettingsService.GetRefreshTokenExpiry falls back to
	// config.RefreshTokenExpiry when nothing is stored.
	expiresAt := time.Now().Add(s.settings.GetRefreshTokenExpiry())
	claims := &Claims{
		UserID:       user.ID.String(),
		Username:     user.Username,
		Role:         string(user.Role),
		TokenType:    tokenType,
		TokenVersion: user.TokenVersion,
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(expiresAt),
			IssuedAt:  jwt.NewNumericDate(time.Now()),
			Subject:   user.ID.String(),
		},
	}

	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	signed, err := token.SignedString([]byte(s.config.JWTSecret))
	if err != nil {
		return "", time.Time{}, err
	}
	return signed, expiresAt, nil
}

func generateRandomToken(length int) (string, error) {
	bytes := make([]byte, length)
	if _, err := rand.Read(bytes); err != nil {
		return "", err
	}
	return hex.EncodeToString(bytes), nil
}

func hashToken(token string) string {
	hash := sha256.Sum256([]byte(token))
	return hex.EncodeToString(hash[:])
}
