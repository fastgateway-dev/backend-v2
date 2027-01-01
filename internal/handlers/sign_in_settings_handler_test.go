package handlers_test

import (
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/fastgateway-dev/backend-v2/internal/handlers"
	"github.com/fastgateway-dev/backend-v2/internal/mocks"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/proxyjwt"
	"github.com/fastgateway-dev/backend-v2/internal/services"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// settingsAPI serves the three sections of the sign-in settings to an owner.
// Its mocks panic on a call that a test does not set up, so a test without an
// audit entry also proves that there is none.
type settingsAPI struct {
	router   *gin.Engine
	owner    *models.User
	settings *mocks.MockSignInSettingsService
	sso      *mocks.MockSSOService
	audit    *mocks.MockAuditService
}

func newSettingsAPI(t *testing.T) settingsAPI {
	t.Helper()
	a := settingsAPI{
		router:   gin.New(),
		owner:    &models.User{ID: uuid.New(), Username: "olga", Role: models.UserRoleOwner},
		settings: mocks.NewMockSignInSettingsService(t),
		sso:      mocks.NewMockSSOService(t),
		audit:    mocks.NewMockAuditService(t),
	}
	signIn := handlers.NewSignInHandler(new(mocks.MockProxyJWTService), a.settings, a.audit)
	sso := handlers.NewSSOHandler(a.sso, new(mocks.MockSystemSettingsService), a.audit, "")
	a.router.Use(func(c *gin.Context) { c.Set("user", a.owner) })
	a.router.GET("/policy", signIn.GetPolicy)
	a.router.PUT("/policy", signIn.UpdatePolicy)
	a.router.GET("/jwt", signIn.GetJWT)
	a.router.PUT("/jwt", signIn.UpdateJWT)
	a.router.POST("/jwt/test", signIn.TestJWT)
	a.router.GET("/sso", sso.GetConfig)
	a.router.PUT("/sso", sso.UpdateConfig)
	a.router.DELETE("/sso", sso.DisableSSO)
	return a
}

func (a settingsAPI) send(method, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.RemoteAddr = "192.0.2.7:4711"
	r.Header.Set("User-Agent", "test-agent")
	r.Header.Set("Teleport-Jwt-Assertion", "secret-token")
	w := httptest.NewRecorder()
	a.router.ServeHTTP(w, r)
	return w
}

// expectEntry sets up the one audit entry of a save. details is compared as
// JSON, the form it is stored in.
func (a settingsAPI) expectEntry(t *testing.T, resourceType, name, details string, err error) {
	t.Helper()
	a.audit.On("LogAction", (*uuid.UUID)(nil), a.owner, "update", resourceType, (*uuid.UUID)(nil), name,
		mock.MatchedBy(func(got models.AuditDetails) bool {
			stored, marshalErr := json.Marshal(got)
			return assert.NoError(t, marshalErr) && assert.JSONEq(t, details, string(stored))
		}), "192.0.2.7", "test-agent").Return(err).Once()
}

const (
	policyBody = `{"allowedDomains":["example.com"],"allowedEmails":[],"autoRegister":true,"forceSSO":false}`
	policyView = `{"allowedDomains":["example.com"],"allowedEmails":[],"autoRegister":true,"forceSSO":false,"hasPasswordOwner":true}`
	jwtBody    = `{"enabled":true,"providers":[{"label":"Teleport","header":"Teleport-Jwt-Assertion","issuer":"proxy.example.com","audience":"fastgateway","jwksUrl":"https://proxy.example.com/jwks.json","emailClaim":"username"}]}`
	ssoBody    = `{"providerName":"Okta","issuerUrl":"https://okta.example.com","clientId":"client-id","clientSecret":"s3cret","scopes":["openid"]}`
	ssoDetails = `{"enabled":true,"providerName":"Okta","issuerUrl":"https://okta.example.com","clientId":"client-id","scopes":["openid"],"clientSecretChanged":true}`
)

func signInPolicy() *services.SignInPolicyView {
	return &services.SignInPolicyView{AllowedDomains: []string{"example.com"}, AllowedEmails: []string{}, AutoRegister: true, HasPasswordOwner: true}
}

func jwtSettings() services.JWTSettings {
	return services.JWTSettings{Enabled: true, Providers: []services.JWTProviderInput{{
		Label: "Teleport", Header: "Teleport-Jwt-Assertion", Issuer: "proxy.example.com", Audience: "fastgateway",
		JWKSURL: "https://proxy.example.com/jwks.json", EmailClaim: "username"}}}
}

func oidcSettings() *models.SSOConfig {
	return &models.SSOConfig{Enabled: true, ProviderName: "Okta", IssuerURL: "https://okta.example.com", ClientID: "client-id",
		ClientSecretEncrypted: "encrypted-s3cret", Scopes: []string{"openid"}, AllowedDomains: []string{"example.com"}}
}

func TestSignInSettings_Get(t *testing.T) {
	a := newSettingsAPI(t)
	jwt := jwtSettings()
	a.settings.On("GetPolicy").Return(signInPolicy(), nil)
	a.settings.On("GetJWT").Return(&jwt, nil)
	a.sso.On("GetConfig").Return(oidcSettings(), nil)

	w := a.send("GET", "/policy", "")
	assert.Equal(t, http.StatusOK, w.Code)
	assert.JSONEq(t, policyView, w.Body.String())

	w = a.send("GET", "/jwt", "")
	assert.Equal(t, http.StatusOK, w.Code)
	assert.JSONEq(t, jwtBody, w.Body.String())

	w = a.send("GET", "/sso", "")
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), `"providerName":"Okta"`)
	for _, hidden := range []string{"allowedDomains", "allowedEmails", "autoRegister", "forceSSO", "jwtEnabled", "s3cret"} {
		assert.NotContains(t, strings.ToLower(w.Body.String()), strings.ToLower(hidden))
	}
}

// settingsSaves are the saves of each section, with the answer and the audit
// entry of a successful one.
var settingsSaves = []struct {
	name, method, path, body        string
	setUp                           func(a settingsAPI, err error)
	resourceType, resource, details string
}{
	{"policy", "PUT", "/policy", policyBody, func(a settingsAPI, err error) {
		in := services.SignInPolicyInput{AllowedDomains: &[]string{"example.com"}, AllowedEmails: &[]string{}, AutoRegister: new(true), ForceSSO: new(false)}
		if err != nil {
			a.settings.On("UpdatePolicy", in).Return(nil, err).Once()
			return
		}
		a.settings.On("UpdatePolicy", in).Return(signInPolicy(), nil).Once()
	}, "sign_in_policy", "Sign-in policy", policyBody},
	{"JWT", "PUT", "/jwt", jwtBody, func(a settingsAPI, err error) {
		saved := jwtSettings()
		in := services.JWTSettingsInput{Enabled: new(true), Providers: &saved.Providers}
		if err != nil {
			a.settings.On("UpdateJWT", in).Return(nil, err).Once()
			return
		}
		a.settings.On("UpdateJWT", in).Return(&saved, nil).Once()
	}, "sign_in_jwt", "JWT sign-in", jwtBody},
	{"OIDC", "PUT", "/sso", ssoBody, func(a settingsAPI, err error) {
		in := services.SSOConfigInput{ProviderName: "Okta", IssuerURL: "https://okta.example.com", ClientID: "client-id", ClientSecret: "s3cret", Scopes: []string{"openid"}}
		if err != nil {
			a.sso.On("UpdateConfig", in).Return(nil, err).Once()
			return
		}
		a.sso.On("UpdateConfig", in).Return(oidcSettings(), nil).Once()
	}, "sso", "SSO", ssoDetails},
	{"OIDC turned off", "DELETE", "/sso", "", func(a settingsAPI, err error) {
		a.sso.On("DisableSSO").Return(err).Once()
	}, "sso", "SSO", `{"enabled":false}`},
}

func TestSignInSettings_Save(t *testing.T) {
	for _, tc := range settingsSaves {
		t.Run(tc.name, func(t *testing.T) {
			a := newSettingsAPI(t)
			tc.setUp(a, nil)
			a.expectEntry(t, tc.resourceType, tc.resource, tc.details, nil)

			w := a.send(tc.method, tc.path, tc.body)

			assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
			a.audit.AssertNumberOfCalls(t, "LogAction", 1)
			assert.NotContains(t, w.Body.String(), "s3cret")
			assert.NotContains(t, fmt.Sprint(a.audit.Calls[0].Arguments...), "s3cret")
		})

		t.Run(tc.name+", audit log fails", func(t *testing.T) {
			logged := captureLog(t)
			a := newSettingsAPI(t)
			tc.setUp(a, nil)
			a.expectEntry(t, tc.resourceType, tc.resource, tc.details, errors.New("audit table is gone"))

			w := a.send(tc.method, tc.path, tc.body)

			assert.Equal(t, http.StatusOK, w.Code, "it is saved")
			assert.Contains(t, logged.String(), "audit table is gone")
			assert.Contains(t, logged.String(), tc.resourceType)
		})

		t.Run(tc.name+", refused", func(t *testing.T) {
			logged := captureLog(t)
			a := newSettingsAPI(t)
			tc.setUp(a, &services.InvalidSettingError{Reason: "header is required"})

			w := a.send(tc.method, tc.path, tc.body)

			assert.Equal(t, http.StatusBadRequest, w.Code)
			assert.JSONEq(t, `{"error":"header is required"}`, w.Body.String())
			assert.Empty(t, logged.String())
		})

		t.Run(tc.name+", database fails", func(t *testing.T) {
			logged := captureLog(t)
			a := newSettingsAPI(t)
			tc.setUp(a, fmt.Errorf("save: %w", errors.New("connection refused")))

			w := a.send(tc.method, tc.path, tc.body)

			assert.Equal(t, http.StatusInternalServerError, w.Code)
			assert.JSONEq(t, `{"error":"can't save the sign-in settings right now, try again"}`, w.Body.String())
			assert.Contains(t, logged.String(), "connection refused")
		})
	}

	t.Run("OIDC with a blank secret", func(t *testing.T) {
		a := newSettingsAPI(t)
		a.sso.On("UpdateConfig", mock.Anything).Return(oidcSettings(), nil).Once()
		a.expectEntry(t, "sso", "SSO", strings.Replace(ssoDetails, `"clientSecretChanged":true`, `"clientSecretChanged":false`, 1), nil)
		w := a.send("PUT", "/sso", strings.Replace(ssoBody, "s3cret", " ", 1))
		assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
	})
}

func TestSignInSettings_ReadFailuresHideTheCause(t *testing.T) {
	for _, path := range []string{"/policy", "/jwt", "/sso"} {
		t.Run(path, func(t *testing.T) {
			logged := captureLog(t)
			a := newSettingsAPI(t)
			cause := errors.New("connection refused")
			a.settings.On("GetPolicy").Return(nil, cause).Maybe()
			a.settings.On("GetJWT").Return(nil, cause).Maybe()
			a.sso.On("GetConfig").Return(nil, cause).Maybe()

			w := a.send("GET", path, "")

			assert.Equal(t, http.StatusInternalServerError, w.Code)
			assert.JSONEq(t, `{"error":"can't read the sign-in settings right now, try again"}`, w.Body.String())
			assert.Contains(t, logged.String(), "connection refused")
		})
	}
}

func TestSignInSettings_BadBody(t *testing.T) {
	for _, path := range []string{"PUT /policy", "PUT /jwt", "POST /jwt/test", "PUT /sso"} {
		for _, body := range []string{"", "{", `[]`} {
			t.Run(path+" "+body, func(t *testing.T) {
				method, target, _ := strings.Cut(path, " ")
				w := newSettingsAPI(t).send(method, target, body)
				assert.Equal(t, http.StatusBadRequest, w.Code)
			})
		}
	}
}

// A null or missing field reaches the service as nil, which it refuses.
func TestSignInSettings_UpdatePolicy_MissingFields(t *testing.T) {
	a := newSettingsAPI(t)
	a.settings.On("UpdatePolicy", services.SignInPolicyInput{AllowedEmails: &[]string{}}).
		Return(nil, &services.InvalidSettingError{Reason: "allowedDomains is required"}).Once()

	w := a.send("PUT", "/policy", `{"allowedDomains":null,"allowedEmails":[]}`)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.JSONEq(t, `{"error":"allowedDomains is required"}`, w.Body.String())
}

// With the real service, over mocks that panic on a save.
func TestSignInSettings_UpdateJWT_MissingFields(t *testing.T) {
	for body, want := range map[string]string{
		`{}`:                                 "enabled is required",
		`{"providers":[]}`:                   "enabled is required",
		`{"enabled":null,"providers":[]}`:    "enabled is required",
		`{"enabled":false}`:                  "providers is required",
		`{"enabled":false,"providers":null}`: "providers is required",
	} {
		t.Run(body, func(t *testing.T) {
			settings := services.NewSignInSettingsService(mocks.NewMockSSOConfigRepository(t), mocks.NewMockUserRepository(t), mocks.NewMockProxyTokenProber(t))
			router := gin.New()
			router.PUT("/jwt", handlers.NewSignInHandler(new(mocks.MockProxyJWTService), settings, mocks.NewMockAuditService(t)).UpdateJWT)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest("PUT", "/jwt", strings.NewReader(body)))
			assert.Equal(t, http.StatusBadRequest, w.Code)
			assert.JSONEq(t, fmt.Sprintf(`{"error":%q}`, want), w.Body.String())
		})
	}
}

// The service mock panics on a call, so this also proves that nothing is saved.
func TestSSO_Update_RefusesPolicyFields(t *testing.T) {
	for _, tc := range []struct{ key, value, field string }{
		{"allowedDomains", `["example.com"]`, "allowedDomains"},
		{"allowedDomains", `[]`, "allowedDomains"},
		{"allowedDomains", `null`, "allowedDomains"},
		{"allowedEmails", `[]`, "allowedEmails"},
		{"autoRegister", `false`, "autoRegister"},
		{"forceSSO", `false`, "forceSSO"},
		{"forceSSO", `true`, "forceSSO"},
		// encoding/json reads keys in any case, and so did this endpoint.
		{"forcesso", `true`, "forceSSO"},
	} {
		t.Run(tc.key+" "+tc.value, func(t *testing.T) {
			w := newSettingsAPI(t).send("PUT", "/sso", strings.Replace(ssoBody, "{", fmt.Sprintf(`{%q:%s,`, tc.key, tc.value), 1))

			assert.Equal(t, http.StatusBadRequest, w.Code)
			assert.JSONEq(t, fmt.Sprintf(`{"error":"%s has moved to PUT /settings/sign-in/policy"}`, tc.field), w.Body.String())
		})
	}
}

func TestSSO_Update_PassesEnabledOn(t *testing.T) {
	a := newSettingsAPI(t)
	a.sso.On("UpdateConfig", mock.MatchedBy(func(in services.SSOConfigInput) bool { return in.Enabled != nil && !*in.Enabled })).
		Return(oidcSettings(), nil).Once()
	a.audit.On("LogAction", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything,
		mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(nil)

	w := a.send("PUT", "/sso", strings.Replace(ssoBody, "{", `{"enabled":false,`, 1))

	assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
}

func TestSSO_Update_NeedsTheProvider(t *testing.T) {
	for _, field := range []string{"providerName", "issuerUrl", "clientId"} {
		t.Run(field, func(t *testing.T) {
			var body map[string]any
			require.NoError(t, json.Unmarshal([]byte(ssoBody), &body))
			delete(body, field)
			without, err := json.Marshal(body)
			require.NoError(t, err)
			w := newSettingsAPI(t).send("PUT", "/sso", string(without))
			assert.Equal(t, http.StatusBadRequest, w.Code)
		})
	}
}

// The audit mock panics on a call: a test saves nothing and is not recorded.
func TestSignInSettings_TestJWT(t *testing.T) {
	provider := `{"header":"Teleport-Jwt-Assertion","issuer":"proxy.example.com","audience":"fastgateway","jwksUrl":"https://proxy.example.com/jwks.json"}`
	in := services.JWTProviderInput{Header: "Teleport-Jwt-Assertion", Issuer: "proxy.example.com", Audience: "fastgateway", JWKSURL: "https://proxy.example.com/jwks.json"}

	t.Run("a result, also of a failed check", func(t *testing.T) {
		a := newSettingsAPI(t)
		a.settings.On("TestJWT", mock.Anything, mock.MatchedBy(func(h http.Header) bool {
			return h.Get("Teleport-Jwt-Assertion") == "secret-token"
		}), in).Return(&proxyjwt.ProbeResult{Keys: 2, Check: "audience", Issuer: "proxy.example.com", Audience: []string{"other"}}, nil).Once()

		w := a.send("POST", "/jwt/test", provider)

		assert.Equal(t, http.StatusOK, w.Code)
		assert.JSONEq(t, `{"keys":2,"check":"audience","issuer":"proxy.example.com","audience":["other"]}`, w.Body.String())
		assert.NotContains(t, w.Body.String(), "secret-token")
	})

	t.Run("an invalid provider", func(t *testing.T) {
		a := newSettingsAPI(t)
		a.settings.On("TestJWT", mock.Anything, mock.Anything, in).Return(nil, &services.InvalidSettingError{Reason: "jwksUrl is required"}).Once()

		w := a.send("POST", "/jwt/test", provider)

		assert.Equal(t, http.StatusBadRequest, w.Code)
		assert.JSONEq(t, `{"error":"jwksUrl is required"}`, w.Body.String())
	})
}

// The same with the real service and verifier, a key server and signed tokens.
func TestSignInSettings_TestJWT_RealToken(t *testing.T) {
	logged := captureLog(t)
	proxy := newTestAccessProxy(t)
	roots := x509.NewCertPool()
	roots.AddCert(proxy.Certificate())
	settings := services.NewSignInSettingsService(mocks.NewMockSSOConfigRepository(t), mocks.NewMockUserRepository(t),
		proxyjwt.NewVerifier(proxyjwt.WithRootCAs(roots)))
	router := gin.New()
	router.POST("/test", handlers.NewSignInHandler(new(mocks.MockProxyJWTService), settings, mocks.NewMockAuditService(t)).TestJWT)
	token := proxy.tokenFor(t, "ana@example.com")

	for _, tc := range []struct{ name, token, audience, want string }{
		{"good", token, "https://fastgateway.example.com", `{"keys":1,"check":"ok","issuer":"proxy.example.com","audience":["https://fastgateway.example.com"]}`},
		{"another audience", token, "other", `{"keys":1,"check":"audience","issuer":"proxy.example.com","audience":["https://fastgateway.example.com"]}`},
		{"not a token", "secret-token", "other", `{"keys":1,"check":"malformed"}`},
		{"no header", "", "other", `{"keys":1,"check":"no_header"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, err := json.Marshal(services.JWTProviderInput{Header: flowHeader, Issuer: "proxy.example.com",
				Audience: tc.audience, JWKSURL: proxy.URL, EmailClaim: "username"})
			require.NoError(t, err)
			r := httptest.NewRequest("POST", "/test", strings.NewReader(string(body)))
			if tc.token != "" {
				r.Header.Set(flowHeader, tc.token)
			}
			w := httptest.NewRecorder()

			router.ServeHTTP(w, r)

			assert.Equal(t, http.StatusOK, w.Code)
			assert.JSONEq(t, tc.want, w.Body.String())
			assert.Empty(t, logged.String())
		})
	}
}
