package services_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/fastgateway-dev/backend-v2/internal/crypto"
	"github.com/fastgateway-dev/backend-v2/internal/mocks"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/services"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func TestEmailExplicitlyUnverified(t *testing.T) {
	for _, claim := range []any{false, "false", "False"} {
		assert.True(t, services.EmailExplicitlyUnverifiedForTest(claim), "%#v", claim)
	}
	for _, claim := range []any{true, "true", nil, 0} {
		assert.False(t, services.EmailExplicitlyUnverifiedForTest(claim), "%#v", claim)
	}
}

// newFakeIdentityProvider serves discovery, /token and /jwks. The ID token it
// returns is signed with RS256 and carries claims on top of the standard ones.
func newFakeIdentityProvider(t *testing.T, clientID string, claims jwt.MapClaims) *httptest.Server {
	t.Helper()

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)

	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	idClaims := jwt.MapClaims{
		"iss": server.URL,
		"aud": clientID,
		"iat": time.Now().Unix(),
		"exp": time.Now().Add(time.Hour).Unix(),
	}
	for name, value := range claims {
		idClaims[name] = value
	}
	token := jwt.NewWithClaims(jwt.SigningMethodRS256, idClaims)
	token.Header["kid"] = "test-key"
	idToken, err := token.SignedString(key)
	require.NoError(t, err)

	writeJSON := func(w http.ResponseWriter, body any) {
		w.Header().Set("Content-Type", "application/json")
		assert.NoError(t, json.NewEncoder(w).Encode(body))
	}

	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{
			"issuer":                                server.URL,
			"authorization_endpoint":                server.URL + "/authorize",
			"token_endpoint":                        server.URL + "/token",
			"jwks_uri":                              server.URL + "/jwks",
			"id_token_signing_alg_values_supported": []string{"RS256"},
		})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{
			"access_token": "provider-access-token",
			"token_type":   "Bearer",
			"id_token":     idToken,
		})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"keys": []map[string]string{{
			"kty": "RSA",
			"use": "sig",
			"alg": "RS256",
			"kid": "test-key",
			"n":   base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
			"e":   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
		}}})
	})

	return server
}

// signInWithOIDC takes svc through a whole OIDC sign-in, with an identity
// provider that returns claims. cfg needs only the sign-in policy.
func signInWithOIDC(t *testing.T, svc *services.SSOService, ssoRepo *mocks.MockSSOConfigRepository, cfg models.SSOConfig, claims jwt.MapClaims) (*services.SSOCallbackResult, error) {
	t.Helper()
	const callbackURL = "https://fastgateway.example.com/auth/sso/callback"

	secret, err := crypto.Encrypt("client-secret", "test-encryption-key-1234567890ab")
	require.NoError(t, err)
	cfg.Enabled = true
	cfg.ClientID = "client-id"
	cfg.ClientSecretEncrypted = secret
	cfg.IssuerURL = newFakeIdentityProvider(t, cfg.ClientID, claims).URL
	ssoRepo.On("Get").Return(&cfg, nil)

	authorizeURL, err := svc.GetAuthorizeURL(callbackURL)
	require.NoError(t, err)
	parsed, err := url.Parse(authorizeURL)
	require.NoError(t, err)
	return svc.HandleCallback(context.Background(), "code", parsed.Query().Get("state"), callbackURL)
}

func TestHandleCallback_EmailVerified(t *testing.T) {
	cases := []struct {
		name    string
		claims  jwt.MapClaims
		wantErr string
	}{
		{
			name:    "false is refused",
			claims:  jwt.MapClaims{"email_verified": false},
			wantErr: "the identity provider has not verified this email address",
		},
		{name: "true signs in", claims: jwt.MapClaims{"email_verified": true}},
		{name: "missing signs in", claims: jwt.MapClaims{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.claims["sub"] = "subject-1"
			tc.claims["email"] = "user@example.com"
			svc, ssoRepo, userRepo, _, _ := newTestSSOService()
			if tc.wantErr == "" {
				userRepo.On("GetByProviderSubject", "subject-1").
					Return(&models.User{ID: uuid.New(), IsActive: true}, nil)
			}

			result, err := signInWithOIDC(t, svc, ssoRepo, models.SSOConfig{}, tc.claims)

			if tc.wantErr != "" {
				assert.EqualError(t, err, tc.wantErr)
				assert.Nil(t, result)
				userRepo.AssertNotCalled(t, "GetByProviderSubject", mock.Anything)
				userRepo.AssertNotCalled(t, "FindByEmailFold", mock.Anything)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, "access", result.AccessToken)
			assert.Equal(t, "refresh", result.RefreshToken)
			userRepo.AssertExpectations(t)
		})
	}
}
