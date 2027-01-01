package services

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	oidc "github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
	"gorm.io/gorm"

	"github.com/fastgateway-dev/backend-v2/internal/config"
	"github.com/fastgateway-dev/backend-v2/internal/crypto"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/repository"
)

// SSOPublicConfig is the SSO config returned to the login page (no secrets)
type SSOPublicConfig struct {
	Enabled        bool     `json:"enabled"`
	ProviderName   string   `json:"providerName"`
	ForceSSO       bool     `json:"forceSSO"`
	AllowedDomains []string `json:"allowedDomains"`
	// ProxyJWTEnabled says only that JWT sign-in is on. This is public, so it
	// names no provider, issuer or header.
	ProxyJWTEnabled bool `json:"proxyJwtEnabled"`
}

// SSOConfigInput is the input for saving the OIDC settings.
type SSOConfigInput struct {
	Enabled      *bool    `json:"enabled"` // on when missing
	ProviderName string   `json:"providerName" binding:"required"`
	IssuerURL    string   `json:"issuerUrl" binding:"required"`
	ClientID     string   `json:"clientId" binding:"required"`
	ClientSecret string   `json:"clientSecret"` // blank keeps the stored one, for the same issuer only
	Scopes       []string `json:"scopes"`
}

// ChangesClientSecret reports whether the input has a new client secret.
func (in SSOConfigInput) ChangesClientSecret() bool {
	return strings.TrimSpace(in.ClientSecret) != ""
}

// SSOCallbackResult is returned after a successful SSO callback
type SSOCallbackResult struct {
	AccessToken  string `json:"accessToken"`
	RefreshToken string `json:"refreshToken"`
	IsNewUser    bool   `json:"isNewUser"`

	// For the audit log.
	User         *models.User `json:"-"`
	ProviderName string       `json:"-"`
}

// ssoState represents an in-memory OAuth2 state entry with expiry
type ssoState struct {
	createdAt time.Time
}

// TokenIssuer mints an access/refresh token pair for an authenticated user.
//
// SSOService declares it rather than importing AuthService, so the two do not
// form a type cycle; *AuthService satisfies it structurally. Before Phase 2E
// this arrived as a bound method value handed over at cmd/server/main.go:201
// through SetTokenGenerator, which is why sso_service.go carried a
// "token generator not configured" guard. It is a required constructor
// dependency now, not a determinism seam.
type TokenIssuer interface {
	GenerateTokensForUser(user *models.User) (accessToken, refreshToken string, err error)
}

// BaseURLProvider is the only thing SSOService needs from SystemSettingsService:
// the externally reachable base URL that the OIDC callback is built from.
// *SystemSettingsService satisfies it structurally.
type BaseURLProvider interface {
	GetBaseURL() string
}

// SSOService handles SSO/OIDC operations
type SSOService struct {
	ssoConfigRepo repository.SSOConfigRepositoryInterface
	userRepo      repository.UserRepositoryInterface
	accounts      *SignInAccounts
	config        *config.Config
	settings      BaseURLProvider

	// tokens mints the token pair returned by a successful SSO callback.
	tokens TokenIssuer

	// In-memory state management for OAuth2 CSRF protection
	states   map[string]*ssoState
	statesMu sync.Mutex
}

// SSOServiceDeps carries everything SSOService needs. Every field is
// required: before Phase 2E Tokens and Settings arrived through
// SetTokenGenerator and SetSystemSettingsService, and two nil-guards existed
// to tolerate the ones that might not have been called.
type SSOServiceDeps struct {
	SSOConfigRepo repository.SSOConfigRepositoryInterface
	UserRepo      repository.UserRepositoryInterface
	Accounts      *SignInAccounts
	Config        *config.Config

	// Tokens mints the token pair a successful SSO callback returns.
	// *AuthService satisfies it; see TokenIssuer.
	Tokens TokenIssuer

	// Settings supplies the base URL an SSO callback URL is validated
	// against. *SystemSettingsService satisfies it; see BaseURLProvider.
	Settings BaseURLProvider
}

// NewSSOService builds a fully-wired SSOService. It panics if a required
// dependency is missing: before Phase 2E two of these arrived through setters
// after construction, so a forgotten wiring line degraded silently at runtime
// instead of failing at start-up. Master design section 6.6.
func NewSSOService(deps SSOServiceDeps) *SSOService {
	var missing []string
	if deps.SSOConfigRepo == nil {
		missing = append(missing, "SSOConfigRepo")
	}
	if deps.UserRepo == nil {
		missing = append(missing, "UserRepo")
	}
	if deps.Accounts == nil {
		missing = append(missing, "Accounts")
	}
	if deps.Config == nil {
		missing = append(missing, "Config")
	}
	if deps.Tokens == nil {
		missing = append(missing, "Tokens")
	}
	if deps.Settings == nil {
		missing = append(missing, "Settings")
	}
	if len(missing) > 0 {
		panic("services.NewSSOService: missing required dependency: " + strings.Join(missing, ", "))
	}

	s := &SSOService{
		ssoConfigRepo: deps.SSOConfigRepo,
		userRepo:      deps.UserRepo,
		accounts:      deps.Accounts,
		config:        deps.Config,
		tokens:        deps.Tokens,
		settings:      deps.Settings,
		states:        make(map[string]*ssoState),
	}

	// Start state cleanup goroutine
	go s.cleanupStates()

	return s
}

// GetPublicConfig returns the SSO configuration for the login page (no secrets)
func (s *SSOService) GetPublicConfig() (*SSOPublicConfig, error) {
	cfg, err := readSignInSettings(s.ssoConfigRepo)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		// No config row yet - return disabled
		return &SSOPublicConfig{Enabled: false}, nil
	}
	if err != nil {
		return nil, err
	}

	return &SSOPublicConfig{
		Enabled:        cfg.Enabled,
		ProviderName:   cfg.ProviderName,
		ForceSSO:       cfg.ForceSSO,
		AllowedDomains: cfg.AllowedDomains,

		ProxyJWTEnabled: cfg.JWTEnabled,
	}, nil
}

// GetConfig returns the stored settings. Their JSON has only the OIDC ones.
func (s *SSOService) GetConfig() (*models.SSOConfig, error) {
	return readSignInSettings(s.ssoConfigRepo)
}

// UpdateConfig saves the OIDC settings and returns them as saved. A wrong value
// gives an *InvalidSettingError; any other error is for the log only.
func (s *SSOService) UpdateConfig(input SSOConfigInput) (*models.SSOConfig, error) {
	enabled := input.Enabled == nil || *input.Enabled
	if enabled {
		// The identity provider sends people back to the base URL.
		baseURL := s.settings.GetBaseURL()
		if baseURL == "" {
			return nil, invalidSetting("SSO requires a base URL to be configured in System Settings")
		}
		if !strings.HasPrefix(baseURL, "https://") {
			return nil, invalidSetting("SSO requires an HTTPS base URL (current: %s). Update in System Settings", baseURL)
		}
	}
	input.IssuerURL = strings.TrimSpace(input.IssuerURL)
	if input.IssuerURL == "" {
		return nil, invalidSetting("issuerUrl is required")
	}
	// The lengths are those of the columns in migration 000017.
	for _, field := range []struct {
		name, value string
		maxLength   int
	}{
		{"providerName", input.ProviderName, 255},
		{"issuerUrl", input.IssuerURL, 500},
		{"clientId", input.ClientID, 255},
	} {
		if err := checkText(field.name, field.value, field.maxLength); err != nil {
			return nil, err
		}
	}
	for i, scope := range input.Scopes {
		if err := checkVisible(fmt.Sprintf("scopes[%d]", i), scope); err != nil {
			return nil, err
		}
	}
	// Other hidden characters could be part of a secret.
	if strings.ContainsRune(input.ClientSecret, 0) {
		return nil, invalidSetting("clientSecret must not have a NUL character")
	}

	cfg := &models.SSOConfig{
		Enabled:      enabled,
		ProviderName: input.ProviderName,
		IssuerURL:    input.IssuerURL,
		ClientID:     input.ClientID,
		Scopes:       input.Scopes,
	}
	if len(cfg.Scopes) == 0 {
		cfg.Scopes = []string{"openid", "email", "profile"}
	}
	// Without a new one, the secret stays empty and the stored one is kept.
	if input.ChangesClientSecret() {
		encrypted, err := crypto.Encrypt(input.ClientSecret, s.config.EncryptionKey)
		if err != nil {
			return nil, fmt.Errorf("encrypt the client secret: %w", err)
		}
		cfg.ClientSecretEncrypted = encrypted
	}

	saved, err := s.ssoConfigRepo.UpdateOIDC(cfg, mustEndForcedSessions)
	if errors.Is(err, repository.ErrNoClientSecret) {
		return nil, invalidSetting("clientSecret is required")
	}
	if errors.Is(err, repository.ErrIssuerNeedsSecret) {
		return nil, invalidSetting("clientSecret is required when issuerUrl changes")
	}
	if err != nil {
		return nil, fmt.Errorf("save the OIDC settings: %w", err)
	}
	return saved, nil
}

// DisableSSO turns OIDC off and keeps its settings.
func (s *SSOService) DisableSSO() error {
	if err := s.ssoConfigRepo.DisableOIDC(mustEndForcedSessions); err != nil {
		return fmt.Errorf("turn OIDC off: %w", err)
	}
	return nil
}

// GetAuthorizeURL builds the OIDC authorization URL for redirecting the user
func (s *SSOService) GetAuthorizeURL(callbackURL string) (string, error) {
	cfg, err := s.ssoConfigRepo.Get()
	if err != nil || !cfg.Enabled {
		return "", errors.New("SSO is not enabled")
	}

	// Decrypt client secret
	clientSecret, err := crypto.Decrypt(cfg.ClientSecretEncrypted, s.config.EncryptionKey)
	if err != nil {
		return "", fmt.Errorf("failed to decrypt client secret: %w", err)
	}

	// Discover OIDC provider
	ctx := context.Background()
	provider, err := oidc.NewProvider(ctx, cfg.IssuerURL)
	if err != nil {
		return "", fmt.Errorf("failed to discover OIDC provider: %w", err)
	}

	// Build OAuth2 config
	oauth2Config := &oauth2.Config{
		ClientID:     cfg.ClientID,
		ClientSecret: clientSecret,
		Endpoint:     provider.Endpoint(),
		RedirectURL:  callbackURL,
		Scopes:       cfg.Scopes,
	}

	// Generate state
	state, err := s.generateState()
	if err != nil {
		return "", fmt.Errorf("failed to generate state: %w", err)
	}

	return oauth2Config.AuthCodeURL(state), nil
}

// errSignInUnavailable is for a failure on our side. The login page shows the
// error, so the cause goes only to the log.
var errSignInUnavailable = errors.New("can't sign you in right now, try again")

// HandleCallback handles the OIDC callback after the user authenticates
func (s *SSOService) HandleCallback(ctx context.Context, code, state, callbackURL string) (*SSOCallbackResult, error) {
	// Validate state
	if !s.validateState(state) {
		return nil, errors.New("invalid or expired state parameter")
	}

	cfg, err := s.ssoConfigRepo.Get()
	if err != nil || !cfg.Enabled {
		return nil, errors.New("SSO is not enabled")
	}

	// Decrypt client secret
	clientSecret, err := crypto.Decrypt(cfg.ClientSecretEncrypted, s.config.EncryptionKey)
	if err != nil {
		return nil, fmt.Errorf("failed to decrypt client secret: %w", err)
	}

	// Discover OIDC provider
	provider, err := oidc.NewProvider(ctx, cfg.IssuerURL)
	if err != nil {
		return nil, fmt.Errorf("failed to discover OIDC provider: %w", err)
	}

	// Build OAuth2 config
	oauth2Config := &oauth2.Config{
		ClientID:     cfg.ClientID,
		ClientSecret: clientSecret,
		Endpoint:     provider.Endpoint(),
		RedirectURL:  callbackURL,
		Scopes:       cfg.Scopes,
	}

	// Exchange code for token
	token, err := oauth2Config.Exchange(ctx, code)
	if err != nil {
		return nil, fmt.Errorf("failed to exchange authorization code: %w", err)
	}

	// Extract and verify ID token
	rawIDToken, ok := token.Extra("id_token").(string)
	if !ok {
		return nil, errors.New("no id_token in token response")
	}

	verifier := provider.Verifier(&oidc.Config{ClientID: cfg.ClientID})
	idToken, err := verifier.Verify(ctx, rawIDToken)
	if err != nil {
		return nil, fmt.Errorf("failed to verify ID token: %w", err)
	}

	// Extract claims
	var claims struct {
		Sub           string `json:"sub"`
		Email         string `json:"email"`
		EmailVerified any    `json:"email_verified"`
	}
	if err := idToken.Claims(&claims); err != nil {
		return nil, fmt.Errorf("failed to parse ID token claims: %w", err)
	}

	if claims.Email == "" {
		return nil, errors.New("email claim is required but not present in ID token")
	}

	// Accounts are also found by sub, so everyone without one would share an
	// account.
	if claims.Sub == "" {
		return nil, errors.New("sub claim is required but not present in ID token")
	}

	// Accounts are linked by email, so an unverified one could take over
	// another person's account.
	if emailExplicitlyUnverified(claims.EmailVerified) {
		return nil, errors.New("the identity provider has not verified this email address")
	}

	if err := checkSignInPolicy(cfg, claims.Email); err != nil {
		return nil, err
	}

	user, isNew, err := s.findOrCreateUser(cfg, claims.Sub, claims.Email)
	if err != nil {
		var denied *SignInDeniedError
		if errors.As(err, &denied) {
			return nil, denied
		}
		log.Printf("OIDC sign-in failed: %v", err)
		return nil, errSignInUnavailable
	}

	// Generate tokens.
	accessToken, refreshToken, err := s.tokens.GenerateTokensForUser(user)
	if err != nil {
		log.Printf("OIDC sign-in failed: generate tokens: %v", err)
		if isNew {
			// A failed sign-in has no audit entry, so this is the only trace of
			// the new account.
			log.Printf("An OIDC sign-in created user %s, but then failed", user.ID)
		}
		return nil, errSignInUnavailable
	}

	return &SSOCallbackResult{
		AccessToken:  accessToken,
		RefreshToken: refreshToken,
		IsNewUser:    isNew,
		User:         user,
		ProviderName: cfg.ProviderName,
	}, nil
}

// emailExplicitlyUnverified reports whether the email_verified claim says the
// address was not verified. Some providers send it as a string. A missing claim
// is not a refusal: many providers never send it.
func emailExplicitlyUnverified(claim any) bool {
	switch v := claim.(type) {
	case bool:
		return !v
	case string:
		return strings.EqualFold(v, "false")
	}
	return false
}

// findOrCreateUser returns the account to sign in, and whether it is new. It
// looks for the provider subject, then for the email, and then creates an
// account if the policy allows it. An account found by email is linked to the
// subject. A *SignInDeniedError means the person may not sign in.
func (s *SSOService) findOrCreateUser(cfg *models.SSOConfig, sub, email string) (*models.User, bool, error) {
	user, err := s.userRepo.GetByProviderSubject(sub)
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, false, fmt.Errorf("find the account by provider subject: %w", err)
	}
	linked := err == nil

	created := false
	if !linked {
		user, err = s.accounts.Find(email)
		if err != nil {
			return nil, false, err
		}
		if user == nil {
			if !cfg.AutoRegister {
				return nil, false, errNoAccount
			}
			user, created, err = s.accounts.Register(email, "oidc", &sub)
			if err != nil {
				return nil, false, err
			}
		}
	}

	if !user.IsActive {
		return nil, false, errAccountDisabled
	}

	if !linked && !created {
		user.AuthProvider = "oidc"
		user.ProviderSubject = &sub
		if err := s.userRepo.Update(user); err != nil {
			return nil, false, fmt.Errorf("link the account to OIDC: %w", err)
		}
	}
	return user, created, nil
}

// ForceSSOPolicy answers "must this user authenticate through SSO?" from the
// stored SSO configuration.
//
// It is extracted from SSOService so AuthService can depend on the decision
// without depending on SSOService: SSOService needs AuthService as its
// TokenIssuer, so a direct AuthService -> SSOService dependency would be a
// construction cycle. Both dependencies are required constructor parameters
// because this type needs only the SSO config repository, and so can be built
// before either service. Master design section 6.5.
type ForceSSOPolicy struct {
	ssoConfigRepo repository.SSOConfigRepositoryInterface
}

// NewForceSSOPolicy builds a ForceSSOPolicy. It panics if the repository is
// missing, matching every other Phase 2E constructor.
func NewForceSSOPolicy(ssoConfigRepo repository.SSOConfigRepositoryInterface) *ForceSSOPolicy {
	if ssoConfigRepo == nil {
		panic("services.NewForceSSOPolicy: missing required dependency: SSOConfigRepo")
	}
	return &ForceSSOPolicy{ssoConfigRepo: ssoConfigRepo}
}

// ShouldForceSSO checks if a user should be forced to use SSO login.
// Owners are always exempt from force SSO.
func (p *ForceSSOPolicy) ShouldForceSSO(email string, role models.UserRole) bool {
	return shouldForceSSO(p.ssoConfigRepo, email, role)
}

// ShouldForceSSO checks if a user should be forced to use SSO login.
// Owners are always exempt from force SSO.
//
// It delegates to the same implementation ForceSSOPolicy uses, so the two
// can never disagree.
func (s *SSOService) ShouldForceSSO(email string, role models.UserRole) bool {
	return shouldForceSSO(s.ssoConfigRepo, email, role)
}

// shouldForceSSO is the single implementation behind both ShouldForceSSO
// methods. When the settings can't be read, it returns true for everyone but
// owners: a database failure must not open password sign-in.
func shouldForceSSO(ssoConfigRepo repository.SSOConfigRepositoryInterface, email string, role models.UserRole) bool {
	// Owners are always exempt
	if role == models.UserRoleOwner {
		return false
	}

	cfg, err := ssoConfigRepo.Get()
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false
	}
	if err != nil {
		log.Printf("Password sign-in refused: failed to read the Force SSO setting: %v", err)
		return true
	}
	if !forceSSOActive(cfg) {
		return false
	}

	// Without allowed domains, it covers every non-owner.
	return len(cfg.AllowedDomains) == 0 || inDomains(email, cfg.AllowedDomains)
}

// generateState creates a cryptographically random state parameter and stores it
func (s *SSOService) generateState() (string, error) {
	bytes := make([]byte, 32)
	if _, err := rand.Read(bytes); err != nil {
		return "", err
	}

	state := hex.EncodeToString(bytes)

	s.statesMu.Lock()
	s.states[state] = &ssoState{createdAt: time.Now()}
	s.statesMu.Unlock()

	return state, nil
}

// validateState checks if a state parameter is valid and removes it (one-time use)
func (s *SSOService) validateState(state string) bool {
	s.statesMu.Lock()
	defer s.statesMu.Unlock()

	entry, exists := s.states[state]
	if !exists {
		return false
	}

	// Remove state (one-time use)
	delete(s.states, state)

	// Check if expired (10 minutes)
	if time.Since(entry.createdAt) > 10*time.Minute {
		return false
	}

	return true
}

// cleanupStates periodically removes expired state entries
func (s *SSOService) cleanupStates() {
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()

	for range ticker.C {
		s.statesMu.Lock()
		for state, entry := range s.states {
			if time.Since(entry.createdAt) > 10*time.Minute {
				delete(s.states, state)
			}
		}
		s.statesMu.Unlock()
	}
}

// generateUsernameFromEmail creates a username from an email address.
// Uses the local part and appends random chars to ensure uniqueness.
func generateUsernameFromEmail(email string) string {
	parts := strings.SplitN(email, "@", 2)
	base := parts[0]

	// Clean up the base - keep only alphanumeric, dots, hyphens, underscores
	var cleaned strings.Builder
	for _, c := range base {
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '-' || c == '_' {
			cleaned.WriteRune(c)
		}
	}
	base = cleaned.String()

	if base == "" {
		base = "user"
	}

	// Append random suffix to ensure uniqueness
	randBytes := make([]byte, 4)
	_, _ = rand.Read(randBytes)
	suffix := hex.EncodeToString(randBytes)

	return base + "-" + suffix
}
