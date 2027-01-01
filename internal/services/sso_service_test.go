package services_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/fastgateway-dev/backend-v2/internal/config"
	"github.com/fastgateway-dev/backend-v2/internal/crypto"
	"github.com/fastgateway-dev/backend-v2/internal/mocks"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/services"
	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// stubTokenIssuer stands in for *AuthService as SSOService's TokenIssuer.
// Phase 2E Task 4 made it a required constructor parameter; before that it
// arrived as a bound method value through SetTokenGenerator, and every test
// here left it unset.
type stubTokenIssuer struct {
	access  string
	refresh string
	err     error
	calls   int
}

func (s *stubTokenIssuer) GenerateTokensForUser(*models.User) (string, string, error) {
	s.calls++
	return s.access, s.refresh, s.err
}

// stubBaseURLProvider stands in for *SystemSettingsService as SSOService's
// BaseURLProvider. The zero value answers "no base URL configured", which is
// the reachable equivalent of the pre-2E unset systemSettingsService.
type stubBaseURLProvider struct{ baseURL string }

func (s stubBaseURLProvider) GetBaseURL() string { return s.baseURL }

// newTestSSOService creates a SSOService with mocks.
func newTestSSOService() (*services.SSOService, *mocks.MockSSOConfigRepository, *mocks.MockUserRepository, *mocks.MockTeamRepository, *mocks.MockTeamEmailInviteRepository) {
	svc, _, mockSSORepo, mockUserRepo, mockTeamRepo, mockInviteRepo := newTestSSOServiceWithIssuer()
	return svc, mockSSORepo, mockUserRepo, mockTeamRepo, mockInviteRepo
}

// newTestSSOServiceWithIssuer also hands back the TokenIssuer stub, for the
// tests that need to observe it.
func newTestSSOServiceWithIssuer() (*services.SSOService, *stubTokenIssuer, *mocks.MockSSOConfigRepository, *mocks.MockUserRepository, *mocks.MockTeamRepository, *mocks.MockTeamEmailInviteRepository) {
	mockSSORepo := new(mocks.MockSSOConfigRepository)
	mockUserRepo := new(mocks.MockUserRepository)
	mockTeamRepo := new(mocks.MockTeamRepository)
	mockInviteRepo := new(mocks.MockTeamEmailInviteRepository)
	cfg := &config.Config{
		EncryptionKey: "test-encryption-key-1234567890ab",
	}
	issuer := &stubTokenIssuer{access: "access", refresh: "refresh"}

	svc := services.NewSSOService(services.SSOServiceDeps{
		SSOConfigRepo: mockSSORepo,
		UserRepo:      mockUserRepo,
		Accounts:      services.NewSignInAccounts(mockUserRepo, mockTeamRepo, mockInviteRepo),
		Config:        cfg,
		Tokens:        issuer,
		// The zero value answers "" -- see stubBaseURLProvider.
		Settings: stubBaseURLProvider{},
	})
	return svc, issuer, mockSSORepo, mockUserRepo, mockTeamRepo, mockInviteRepo
}

// unusedSignInAccounts is for tests that never sign anyone in.
func unusedSignInAccounts() *services.SignInAccounts {
	return services.NewSignInAccounts(new(mocks.MockUserRepository), new(mocks.MockTeamRepository), new(mocks.MockTeamEmailInviteRepository))
}

func TestSSOService_GetPublicConfig_Success(t *testing.T) {
	svc, mockSSORepo, _, _, _ := newTestSSOService()

	ssoConfig := &models.SSOConfig{
		ID:             uuid.New(),
		Enabled:        true,
		ProviderName:   "Okta",
		ForceSSO:       true,
		AllowedDomains: []string{"example.com"},
	}
	mockSSORepo.On("Get").Return(ssoConfig, nil)

	result, err := svc.GetPublicConfig()

	require.NoError(t, err)
	assert.True(t, result.Enabled)
	assert.Equal(t, "Okta", result.ProviderName)
	assert.True(t, result.ForceSSO)
	assert.Equal(t, []string{"example.com"}, result.AllowedDomains)
	mockSSORepo.AssertExpectations(t)
}

func TestSSOService_GetPublicConfig_NoConfig(t *testing.T) {
	svc, mockSSORepo, _, _, _ := newTestSSOService()

	mockSSORepo.On("Get").Return(nil, errors.New("not found"))

	result, err := svc.GetPublicConfig()

	require.NoError(t, err)
	assert.False(t, result.Enabled)
	assert.False(t, result.ProxyJWTEnabled)
	mockSSORepo.AssertExpectations(t)
}

func TestSSOService_GetPublicConfig_ProxyJWT(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		// ListJWTProviders is not set up: the public config never reads them.
		svc, repo, _, _, _ := newTestSSOService()
		repo.On("Get").Return(&models.SSOConfig{JWTEnabled: enabled}, nil)

		result, err := svc.GetPublicConfig()

		require.NoError(t, err)
		body, err := json.Marshal(result)
		require.NoError(t, err)
		assert.JSONEq(t, fmt.Sprintf(
			`{"enabled":false,"providerName":"","forceSSO":false,"allowedDomains":null,"proxyJwtEnabled":%t}`, enabled), string(body))
	}
}

func TestSSOService_ShouldForceSSO_OwnerExempt(t *testing.T) {
	svc, mockSSORepo, _, _, _ := newTestSSOService()

	ssoConfig := &models.SSOConfig{
		Enabled:  true,
		ForceSSO: true,
	}
	_ = ssoConfig
	_ = mockSSORepo

	// Owners should always be exempt, regardless of config
	result := svc.ShouldForceSSO("admin@example.com", models.UserRoleOwner)
	assert.False(t, result)
}

func TestSSOService_ShouldForceSSO_Disabled(t *testing.T) {
	svc, mockSSORepo, _, _, _ := newTestSSOService()

	ssoConfig := &models.SSOConfig{
		Enabled:  false,
		ForceSSO: true,
	}
	mockSSORepo.On("Get").Return(ssoConfig, nil)

	result := svc.ShouldForceSSO("user@example.com", models.UserRoleUser)
	assert.False(t, result)
	mockSSORepo.AssertExpectations(t)
}

func TestSSOService_ShouldForceSSO_NotForced(t *testing.T) {
	svc, mockSSORepo, _, _, _ := newTestSSOService()

	ssoConfig := &models.SSOConfig{
		Enabled:  true,
		ForceSSO: false,
	}
	mockSSORepo.On("Get").Return(ssoConfig, nil)

	result := svc.ShouldForceSSO("user@example.com", models.UserRoleUser)
	assert.False(t, result)
	mockSSORepo.AssertExpectations(t)
}

func TestSSOService_ShouldForceSSO_ForcedAllDomains(t *testing.T) {
	svc, mockSSORepo, _, _, _ := newTestSSOService()

	ssoConfig := &models.SSOConfig{
		Enabled:  true,
		ForceSSO: true,
		// No AllowedDomains = force for everyone
	}
	mockSSORepo.On("Get").Return(ssoConfig, nil)

	result := svc.ShouldForceSSO("user@example.com", models.UserRoleUser)
	assert.True(t, result)
	mockSSORepo.AssertExpectations(t)
}

func TestSSOService_ShouldForceSSO_ForcedMatchingDomain(t *testing.T) {
	svc, mockSSORepo, _, _, _ := newTestSSOService()

	ssoConfig := &models.SSOConfig{
		Enabled:        true,
		ForceSSO:       true,
		AllowedDomains: []string{"example.com"},
	}
	mockSSORepo.On("Get").Return(ssoConfig, nil)

	result := svc.ShouldForceSSO("user@example.com", models.UserRoleUser)
	assert.True(t, result)
	mockSSORepo.AssertExpectations(t)
}

func TestSSOService_ShouldForceSSO_ForcedNonMatchingDomain(t *testing.T) {
	svc, mockSSORepo, _, _, _ := newTestSSOService()

	ssoConfig := &models.SSOConfig{
		Enabled:        true,
		ForceSSO:       true,
		AllowedDomains: []string{"example.com"},
	}
	mockSSORepo.On("Get").Return(ssoConfig, nil)

	result := svc.ShouldForceSSO("user@other.com", models.UserRoleUser)
	assert.False(t, result)
	mockSSORepo.AssertExpectations(t)
}

// newTestOIDCSettings returns an SSOService whose repository mock panics on a
// call that a test does not set up.
func newTestOIDCSettings(t *testing.T, baseURL string) (*services.SSOService, *mocks.MockSSOConfigRepository) {
	t.Helper()
	repo := mocks.NewMockSSOConfigRepository(t)
	return services.NewSSOService(services.SSOServiceDeps{
		SSOConfigRepo: repo,
		UserRepo:      new(mocks.MockUserRepository),
		Accounts:      unusedSignInAccounts(),
		Config:        &config.Config{EncryptionKey: testEncryptionKey},
		Tokens:        &stubTokenIssuer{},
		Settings:      stubBaseURLProvider{baseURL: baseURL},
	}), repo
}

const (
	testEncryptionKey = "test-encryption-key-1234567890ab"
	testBaseURL       = "https://gateway.example.com"
)

func oktaInput() services.SSOConfigInput {
	return services.SSOConfigInput{ProviderName: "Okta", IssuerURL: "https://okta.example.com", ClientID: "client-id", ClientSecret: "client-secret"}
}

func TestSSOService_UpdateConfig(t *testing.T) {
	t.Run("saves the OIDC settings and keeps the others", func(t *testing.T) {
		svc, repo := newTestOIDCSettings(t, testBaseURL)
		stored := models.SSOConfig{
			ProviderName: "old", ClientSecretEncrypted: "old-encrypted", JWTEnabled: true,
			AllowedDomains: []string{"example.com"}, AllowedEmails: []string{"ana@example.com"}, AutoRegister: true,
		}
		unchanged := stored
		repo.On("Get").Return(&stored, nil).Once()
		var saved models.SSOConfig
		repo.On("UpdateOIDC", mock.Anything, false).Run(func(args mock.Arguments) { saved = *args.Get(0).(*models.SSOConfig) }).Return(nil).Once()

		result, err := svc.UpdateConfig(oktaInput())

		require.NoError(t, err)
		secret, err := crypto.Decrypt(saved.ClientSecretEncrypted, testEncryptionKey)
		require.NoError(t, err)
		assert.Equal(t, "client-secret", secret)
		want := unchanged
		want.Enabled, want.ProviderName, want.IssuerURL, want.ClientID = true, "Okta", "https://okta.example.com", "client-id"
		want.Scopes = pq.StringArray{"openid", "email", "profile"}
		want.ClientSecretEncrypted = saved.ClientSecretEncrypted
		want.UpdatedAt = result.UpdatedAt
		assert.Equal(t, want, *result)
		assert.WithinDuration(t, time.Now(), result.UpdatedAt, time.Minute)
		assert.Equal(t, unchanged, stored, "before and after are two values")
	})

	for name, tc := range map[string]struct {
		enabled *bool
		want    bool
	}{"missing": {nil, true}, "true": {new(true), true}, "false": {new(false), false}} {
		t.Run("enabled "+name, func(t *testing.T) {
			svc, repo := newTestOIDCSettings(t, testBaseURL)
			repo.On("Get").Return(&models.SSOConfig{Enabled: !tc.want}, nil)
			repo.On("UpdateOIDC", mock.MatchedBy(func(cfg *models.SSOConfig) bool { return cfg.Enabled == tc.want }), false).Return(nil).Once()
			in := oktaInput()
			in.Enabled = tc.enabled

			result, err := svc.UpdateConfig(in)

			require.NoError(t, err)
			assert.Equal(t, tc.want, result.Enabled)
		})
	}

	t.Run("scopes as sent", func(t *testing.T) {
		svc, repo := newTestOIDCSettings(t, testBaseURL)
		repo.On("Get").Return(&models.SSOConfig{}, nil)
		repo.On("UpdateOIDC", mock.Anything, false).Return(nil)
		in := oktaInput()
		in.Scopes = []string{"openid", "groups"}
		result, err := svc.UpdateConfig(in)
		require.NoError(t, err)
		assert.Equal(t, pq.StringArray{"openid", "groups"}, result.Scopes)
	})
}

func TestSSOService_UpdateConfig_BlankSecret(t *testing.T) {
	for _, blank := range []string{"", "  "} {
		t.Run(fmt.Sprintf("%q keeps the stored one", blank), func(t *testing.T) {
			svc, repo := newTestOIDCSettings(t, testBaseURL)
			// It can't be decrypted, so this also proves that nobody tries.
			repo.On("Get").Return(&models.SSOConfig{ClientSecretEncrypted: "not decryptable"}, nil)
			repo.On("UpdateOIDC", mock.MatchedBy(func(cfg *models.SSOConfig) bool {
				return cfg.ClientSecretEncrypted == "not decryptable"
			}), false).Return(nil).Once()
			in := oktaInput()
			in.ClientSecret = blank
			_, err := svc.UpdateConfig(in)
			assert.NoError(t, err)
		})

		t.Run(fmt.Sprintf("%q when none is stored", blank), func(t *testing.T) {
			svc, repo := newTestOIDCSettings(t, testBaseURL)
			repo.On("Get").Return(&models.SSOConfig{}, nil)
			in := oktaInput()
			in.ClientSecret = blank
			_, err := svc.UpdateConfig(in)
			assertInvalid(t, err, "clientSecret is required")
		})
	}
}

func TestSSOService_UpdateConfig_Invalid(t *testing.T) {
	for _, tc := range []struct {
		name    string
		baseURL string
		change  func(*services.SSOConfigInput)
		want    string
	}{
		{"no base URL", "", func(*services.SSOConfigInput) {}, "SSO requires a base URL to be configured in System Settings"},
		{"base URL with http", "http://gateway.example.com", func(*services.SSOConfigInput) {},
			"SSO requires an HTTPS base URL (current: http://gateway.example.com). Update in System Settings"},
		{"provider name too long", testBaseURL, func(in *services.SSOConfigInput) { in.ProviderName = strings.Repeat("a", 256) },
			"providerName can have at most 255 characters"},
		{"issuer URL too long", testBaseURL, func(in *services.SSOConfigInput) { in.IssuerURL = strings.Repeat("a", 501) },
			"issuerUrl can have at most 500 characters"},
		{"client ID too long", testBaseURL, func(in *services.SSOConfigInput) { in.ClientID = strings.Repeat("a", 256) },
			"clientId can have at most 255 characters"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, _ := newTestOIDCSettings(t, tc.baseURL)
			in := oktaInput()
			tc.change(&in)
			result, err := svc.UpdateConfig(in)
			assert.Nil(t, result)
			assertInvalid(t, err, tc.want)
		})
	}

	// Otherwise OIDC could not be turned off after the base URL changed.
	t.Run("turned off without a base URL", func(t *testing.T) {
		svc, repo := newTestOIDCSettings(t, "")
		repo.On("Get").Return(&models.SSOConfig{Enabled: true}, nil)
		repo.On("UpdateOIDC", mock.Anything, false).Return(nil).Once()
		in := oktaInput()
		in.Enabled = new(false)
		_, err := svc.UpdateConfig(in)
		assert.NoError(t, err)
	})
}

func TestSSOService_OIDCSaves_EndForcedSessions(t *testing.T) {
	off := models.SSOConfig{ForceSSO: true, ClientSecretEncrypted: "encrypted"}
	on := off
	on.Enabled = true
	offWithJWT := off
	offWithJWT.JWTEnabled = true
	enable := func(svc *services.SSOService) error { _, err := svc.UpdateConfig(oktaInput()); return err }

	for _, tc := range []struct {
		name   string
		before models.SSOConfig
		save   func(*services.SSOService) error
		want   bool
	}{
		{"OIDC turned on", off, enable, true},
		{"OIDC turned on next to JWT", offWithJWT, enable, false},
		{"OIDC still on", on, enable, false},
		{"OIDC turned on without Force SSO", models.SSOConfig{}, enable, false},
		{"DisableSSO", on, (*services.SSOService).DisableSSO, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, repo := newTestOIDCSettings(t, testBaseURL)
			repo.On("Get").Return(&tc.before, nil)
			repo.On("UpdateOIDC", mock.Anything, tc.want).Return(nil).Once()
			assert.NoError(t, tc.save(svc))
		})
	}
}

func TestSSOService_DisableSSO_KeepsTheOtherSettings(t *testing.T) {
	svc, repo := newTestOIDCSettings(t, "")
	repo.On("Get").Return(&models.SSOConfig{Enabled: true, ProviderName: "Okta", ClientID: "client-id", ClientSecretEncrypted: "encrypted"}, nil)
	repo.On("UpdateOIDC", &models.SSOConfig{ProviderName: "Okta", ClientID: "client-id", ClientSecretEncrypted: "encrypted"}, false).Return(nil).Once()

	require.NoError(t, svc.DisableSSO())
}

// The cause is kept for the log, and it is not the owner's input.
func TestSSOService_SettingsFailures(t *testing.T) {
	calls := map[string]func(*services.SSOService) error{
		"GetConfig":    func(svc *services.SSOService) error { _, err := svc.GetConfig(); return err },
		"UpdateConfig": func(svc *services.SSOService) error { _, err := svc.UpdateConfig(oktaInput()); return err },
		"DisableSSO":   (*services.SSOService).DisableSSO,
	}
	for name, call := range calls {
		t.Run(name+", read", func(t *testing.T) {
			svc, repo := newTestOIDCSettings(t, testBaseURL)
			repo.On("Get").Return(nil, errDatabase)
			err := call(svc)
			assert.ErrorIs(t, err, errDatabase)
			assertNotInvalid(t, err)
		})
		if name == "GetConfig" {
			continue
		}
		t.Run(name+", save", func(t *testing.T) {
			svc, repo := newTestOIDCSettings(t, testBaseURL)
			repo.On("Get").Return(&models.SSOConfig{}, nil)
			repo.On("UpdateOIDC", mock.Anything, mock.Anything).Return(errDatabase)
			err := call(svc)
			assert.ErrorIs(t, err, errDatabase)
			assertNotInvalid(t, err)
		})
	}
}

// The policy has its own endpoint, and the JWT switch belongs to another
// section.
func TestSSOConfig_JSONHasOnlyOIDC(t *testing.T) {
	body, err := json.Marshal(models.SSOConfig{ClientSecretEncrypted: "encrypted", AllowedDomains: []string{"example.com"}})
	require.NoError(t, err)
	var fields map[string]any
	require.NoError(t, json.Unmarshal(body, &fields))
	assert.ElementsMatch(t, []string{"id", "enabled", "providerName", "issuerUrl", "clientId", "scopes", "createdAt", "updatedAt"},
		slices.Collect(maps.Keys(fields)))
}

// ---------------------------------------------------------------------------
// TokenIssuer / BaseURLProvider (Phase 2E Task 4: these replaced
// SetTokenGenerator and SetSystemSettingsService)
// ---------------------------------------------------------------------------

func TestSSOService_UsesInjectedTokenIssuer(t *testing.T) {
	_, issuer, _, _, _, _ := newTestSSOServiceWithIssuer()

	// The two assertions that matter are the compile-time ones: they fail to
	// build if TokenIssuer/BaseURLProvider stop existing, or if the real
	// implementations stop satisfying them.
	var _ services.TokenIssuer = issuer
	var _ services.TokenIssuer = (*services.AuthService)(nil)
	var _ services.BaseURLProvider = stubBaseURLProvider{}
	var _ services.BaseURLProvider = (*services.SystemSettingsService)(nil)

	assert.Equal(t, 0, issuer.calls, "the issuer is only used on a callback")
}

func TestNewSSOService_RequiresEveryDependency(t *testing.T) {
	full := func() services.SSOServiceDeps {
		return services.SSOServiceDeps{
			SSOConfigRepo: new(mocks.MockSSOConfigRepository),
			UserRepo:      new(mocks.MockUserRepository),
			Accounts:      unusedSignInAccounts(),
			Config:        &config.Config{},
			Tokens:        &stubTokenIssuer{},
			Settings:      stubBaseURLProvider{},
		}
	}
	require.NotPanics(t, func() { services.NewSSOService(full()) })

	cases := map[string]func(*services.SSOServiceDeps){
		"SSOConfigRepo": func(d *services.SSOServiceDeps) { d.SSOConfigRepo = nil },
		"UserRepo":      func(d *services.SSOServiceDeps) { d.UserRepo = nil },
		"Accounts":      func(d *services.SSOServiceDeps) { d.Accounts = nil },
		"Config":        func(d *services.SSOServiceDeps) { d.Config = nil },
		"Tokens":        func(d *services.SSOServiceDeps) { d.Tokens = nil },
		"Settings":      func(d *services.SSOServiceDeps) { d.Settings = nil },
	}
	for name, breakIt := range cases {
		t.Run("nil "+name, func(t *testing.T) {
			d := full()
			breakIt(&d)
			assert.PanicsWithValue(t,
				"services.NewSSOService: missing required dependency: "+name,
				func() { services.NewSSOService(d) })
		})
	}
}

func TestNewForceSSOPolicy_MatchesSSOService(t *testing.T) {
	// ForceSSOPolicy is the force-SSO decision extracted out of SSOService so
	// AuthService can take it as a required constructor parameter.
	var _ services.SSOPolicy = (*services.ForceSSOPolicy)(nil)
	var _ services.SSOPolicy = (*services.SSOService)(nil)

	repo := new(mocks.MockSSOConfigRepository)
	repo.On("Get").Return(&models.SSOConfig{Enabled: true, ForceSSO: true}, nil)
	policy := services.NewForceSSOPolicy(repo)

	assert.True(t, policy.ShouldForceSSO("user@example.com", models.UserRoleUser))
	assert.False(t, policy.ShouldForceSSO("owner@example.com", models.UserRoleOwner),
		"owners are always exempt")

	assert.PanicsWithValue(t,
		"services.NewForceSSOPolicy: missing required dependency: SSOConfigRepo",
		func() { services.NewForceSSOPolicy(nil) })
}

// ---------------------------------------------------------------------------
// GetConfig
// ---------------------------------------------------------------------------

func TestSSOService_GetConfig_Success(t *testing.T) {
	svc, mockSSORepo, _, _, _ := newTestSSOService()

	ssoConfig := &models.SSOConfig{
		ID:           uuid.New(),
		Enabled:      true,
		ProviderName: "Okta",
	}
	mockSSORepo.On("Get").Return(ssoConfig, nil)

	result, err := svc.GetConfig()

	require.NoError(t, err)
	assert.Equal(t, ssoConfig, result)
	mockSSORepo.AssertExpectations(t)
}

// ---------------------------------------------------------------------------
// ShouldForceSSO - admin role
// ---------------------------------------------------------------------------

func TestSSOService_ShouldForceSSO_UserNotExempt(t *testing.T) {
	svc, mockSSORepo, _, _, _ := newTestSSOService()

	ssoConfig := &models.SSOConfig{
		Enabled:  true,
		ForceSSO: true,
	}
	mockSSORepo.On("Get").Return(ssoConfig, nil)

	// Regular users should be forced (only Owner is exempt)
	result := svc.ShouldForceSSO("user@example.com", models.UserRoleUser)
	assert.True(t, result)
	mockSSORepo.AssertExpectations(t)
}

func TestSSOService_ShouldForceSSO_CaseInsensitiveDomain(t *testing.T) {
	svc, mockSSORepo, _, _, _ := newTestSSOService()

	ssoConfig := &models.SSOConfig{
		Enabled:        true,
		ForceSSO:       true,
		AllowedDomains: []string{"Example.COM"},
	}
	mockSSORepo.On("Get").Return(ssoConfig, nil)

	result := svc.ShouldForceSSO("user@example.com", models.UserRoleUser)
	assert.True(t, result)
	mockSSORepo.AssertExpectations(t)
}
