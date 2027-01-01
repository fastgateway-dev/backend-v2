package services_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/fastgateway-dev/backend-v2/internal/mocks"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/proxyjwt"
	"github.com/fastgateway-dev/backend-v2/internal/services"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

type contextKey struct{}

// The mocks panic on a call that a test does not set up, so a test without a
// call to Verify also proves that there is none.
func newTestProxyAuthenticator(t *testing.T) (*services.ProxyJWTAuthenticator, *mocks.MockSSOConfigRepository, *mocks.MockProxyTokenVerifier) {
	repo := mocks.NewMockSSOConfigRepository(t)
	verifier := mocks.NewMockProxyTokenVerifier(t)
	return services.NewProxyJWTAuthenticator(repo, verifier), repo, verifier
}

// signedInAs sets up JWT sign-in with one provider, whose token names email.
func signedInAs(repo *mocks.MockSSOConfigRepository, verifier *mocks.MockProxyTokenVerifier, policy models.SSOConfig, email string) {
	policy.JWTEnabled = true
	repo.On("Get").Return(&policy, nil)
	repo.On("ListJWTProviders").Return([]models.SignInJWTProvider{{Position: 1, Label: "Teleport"}}, nil)
	verifier.On("Verify", mock.Anything, mock.Anything, mock.Anything).
		Return(&proxyjwt.Identity{Email: email, Provider: "Teleport"}, nil)
}

// assertDeniedBy checks that the error shows reason to the person, and names
// the provider and the email for the log.
func assertDeniedBy(t *testing.T, err error, provider, email, reason string) {
	t.Helper()
	var denied *services.SignInDeniedError
	require.ErrorAs(t, err, &denied)
	assert.Equal(t, reason, denied.Reason)
	assert.EqualError(t, err, fmt.Sprintf("%s: %q: %s", provider, email, reason))
}

func TestNewProxyJWTAuthenticator_RequiresEveryDependency(t *testing.T) {
	repo, verifier := new(mocks.MockSSOConfigRepository), new(mocks.MockProxyTokenVerifier)
	const message = "services.NewProxyJWTAuthenticator: missing required dependency: "
	assert.PanicsWithValue(t, message+"SSOConfigRepo", func() { services.NewProxyJWTAuthenticator(nil, verifier) })
	assert.PanicsWithValue(t, message+"Verifier", func() { services.NewProxyJWTAuthenticator(repo, nil) })
}

func TestProxyJWTAuthenticator_Identify(t *testing.T) {
	t.Run("returns the person and the settings", func(t *testing.T) {
		auth, repo, verifier := newTestProxyAuthenticator(t)
		ctx := context.WithValue(context.Background(), contextKey{}, "request")
		h := http.Header{"Teleport-Jwt-Assertion": {"token"}}
		cfg := &models.SSOConfig{JWTEnabled: true, AllowedDomains: []string{"example.com"}}
		want := &proxyjwt.Identity{Email: "ana@example.com", Provider: "Second"}
		repo.On("Get").Return(cfg, nil)
		repo.On("ListJWTProviders").Return([]models.SignInJWTProvider{
			{Position: 1, Label: "Teleport", Header: "Teleport-Jwt-Assertion", Issuer: "proxy.example.com",
				Audience: "https://fastgateway.example.com", JWKSURL: "https://proxy.example.com/jwks.json", EmailClaim: "username"},
			{Position: 2, Label: "Second", Header: "X-Second-Jwt", Issuer: "second.example.com",
				Audience: "fastgateway", JWKSURL: "https://second.example.com/keys", EmailClaim: "email"},
		}, nil)
		verifier.On("Verify", ctx, h, []proxyjwt.Provider{
			{Label: "Teleport", Header: "Teleport-Jwt-Assertion", Issuer: "proxy.example.com",
				Audience: "https://fastgateway.example.com", JWKSURL: "https://proxy.example.com/jwks.json", EmailClaim: "username"},
			{Label: "Second", Header: "X-Second-Jwt", Issuer: "second.example.com",
				Audience: "fastgateway", JWKSURL: "https://second.example.com/keys", EmailClaim: "email"},
		}).Return(want, nil)

		identity, gotCfg, err := auth.Identify(ctx, h)

		require.NoError(t, err)
		assert.Equal(t, want, identity)
		assert.Equal(t, cfg, gotCfg)
	})

	t.Run("outside the policy", func(t *testing.T) {
		auth, repo, verifier := newTestProxyAuthenticator(t)
		signedInAs(repo, verifier, models.SSOConfig{AllowedDomains: []string{"example.org"}}, "ana@example.com")

		identity, cfg, err := auth.Identify(context.Background(), nil)

		assert.Nil(t, identity)
		assert.Nil(t, cfg)
		assertDeniedBy(t, err, "Teleport", "ana@example.com", `email domain "example.com" is not allowed`)
	})

	enabled := &models.SSOConfig{JWTEnabled: true}
	for _, tc := range []struct {
		name  string
		setUp func(repo *mocks.MockSSOConfigRepository, verifier *mocks.MockProxyTokenVerifier)
		want  error
	}{
		{"JWT off", func(repo *mocks.MockSSOConfigRepository, _ *mocks.MockProxyTokenVerifier) {
			repo.On("Get").Return(&models.SSOConfig{Enabled: true}, nil)
		}, proxyjwt.ErrNoValidToken},
		{"no settings yet", func(repo *mocks.MockSSOConfigRepository, _ *mocks.MockProxyTokenVerifier) {
			repo.On("Get").Return(nil, gorm.ErrRecordNotFound)
		}, proxyjwt.ErrNoValidToken},
		{"no valid token", func(repo *mocks.MockSSOConfigRepository, verifier *mocks.MockProxyTokenVerifier) {
			repo.On("Get").Return(enabled, nil)
			repo.On("ListJWTProviders").Return(nil, nil)
			verifier.On("Verify", mock.Anything, mock.Anything, mock.Anything).Return(nil, proxyjwt.ErrNoValidToken)
		}, proxyjwt.ErrNoValidToken},
		{"keys unavailable", func(repo *mocks.MockSSOConfigRepository, verifier *mocks.MockProxyTokenVerifier) {
			repo.On("Get").Return(enabled, nil)
			repo.On("ListJWTProviders").Return(nil, nil)
			verifier.On("Verify", mock.Anything, mock.Anything, mock.Anything).Return(nil, proxyjwt.ErrKeysUnavailable)
		}, proxyjwt.ErrKeysUnavailable},
		{"settings can't be read", func(repo *mocks.MockSSOConfigRepository, _ *mocks.MockProxyTokenVerifier) {
			repo.On("Get").Return(nil, errDatabase)
		}, errDatabase},
		{"providers can't be read", func(repo *mocks.MockSSOConfigRepository, _ *mocks.MockProxyTokenVerifier) {
			repo.On("Get").Return(enabled, nil)
			repo.On("ListJWTProviders").Return(nil, errDatabase)
		}, errDatabase},
	} {
		t.Run(tc.name, func(t *testing.T) {
			auth, repo, verifier := newTestProxyAuthenticator(t)
			tc.setUp(repo, verifier)

			identity, cfg, err := auth.Identify(context.Background(), nil)

			assert.Nil(t, identity)
			assert.Nil(t, cfg)
			require.ErrorIs(t, err, tc.want)
			if tc.want != proxyjwt.ErrNoValidToken {
				assert.NotErrorIs(t, err, proxyjwt.ErrNoValidToken)
			}
			var denied *services.SignInDeniedError
			assert.NotErrorAs(t, err, &denied)
		})
	}
}

func TestProxyJWTAuthenticator_CheckSession(t *testing.T) {
	t.Run("the same email in another case", func(t *testing.T) {
		auth, repo, verifier := newTestProxyAuthenticator(t)
		signedInAs(repo, verifier, models.SSOConfig{}, "ANA@Example.com")
		assert.NoError(t, auth.CheckSession(context.Background(), nil, "ana@example.com"))
	})

	for _, pair := range append(lookAlikes, struct{ name, a, b string }{"another person", "ben@example.com", "ana@example.com"}) {
		t.Run("a different email: "+pair.name, func(t *testing.T) {
			auth, repo, verifier := newTestProxyAuthenticator(t)
			signedInAs(repo, verifier, models.SSOConfig{}, pair.a)
			assert.EqualError(t, auth.CheckSession(context.Background(), nil, pair.b), "the proxy's token names another person")
		})
	}

	t.Run("an email no longer allowed", func(t *testing.T) {
		auth, repo, verifier := newTestProxyAuthenticator(t)
		signedInAs(repo, verifier, models.SSOConfig{AllowedEmails: []string{"ben@example.com"}}, "ana@example.com")
		assertDeniedBy(t, auth.CheckSession(context.Background(), nil, "ana@example.com"),
			"Teleport", "ana@example.com", `email "ana@example.com" is not in the allowed list`)
	})
}
