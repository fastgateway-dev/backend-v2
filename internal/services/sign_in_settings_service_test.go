package services_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/fastgateway-dev/backend-v2/internal/mocks"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/proxyjwt"
	"github.com/fastgateway-dev/backend-v2/internal/services"
	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// signInSettings is a SignInSettingsService over mocks that panic on a call
// that a test does not set up. A test that sets up no save therefore also
// proves that nothing is saved.
type signInSettings struct {
	service *services.SignInSettingsService
	repo    *mocks.MockSSOConfigRepository
	users   *mocks.MockUserRepository
	prober  *mocks.MockProxyTokenProber
}

func newSignInSettings(t *testing.T) signInSettings {
	t.Helper()
	s := signInSettings{
		repo:   mocks.NewMockSSOConfigRepository(t),
		users:  mocks.NewMockUserRepository(t),
		prober: mocks.NewMockProxyTokenProber(t),
	}
	s.service = services.NewSignInSettingsService(s.repo, s.users, s.prober)
	return s
}

// theRule matches mustEndForcedSessions, which a save hands to the repository.
// Functions can't be compared, so it asks about cases that other rules, such as
// always or never, get wrong. TestMustEndForcedSessions tests the rule itself.
var theRule = mock.MatchedBy(func(rule func(before, after *models.SSOConfig) bool) bool {
	off := models.SSOConfig{Enabled: true}
	on := models.SSOConfig{Enabled: true, ForceSSO: true, AllowedDomains: pq.StringArray{"example.com"}}
	otherDomain := models.SSOConfig{Enabled: true, ForceSSO: true, AllowedDomains: pq.StringArray{"example.org"}}
	return rule(&off, &on) && rule(&on, &otherDomain) && !rule(&on, &on) && !rule(&on, &off)
})

func assertInvalid(t *testing.T, err error, reason string) {
	t.Helper()
	var invalid *services.InvalidSettingError
	require.ErrorAs(t, err, &invalid)
	assert.EqualError(t, err, reason)
}

func assertNotInvalid(t *testing.T, err error) {
	t.Helper()
	var invalid *services.InvalidSettingError
	assert.NotErrorAs(t, err, &invalid, "the owner sent nothing wrong")
}

func assertJSON(t *testing.T, want string, got any) {
	t.Helper()
	body, err := json.Marshal(got)
	require.NoError(t, err)
	assert.JSONEq(t, want, string(body))
}

func TestNewSignInSettingsService_RequiresEveryDependency(t *testing.T) {
	var _ services.ProxyTokenProber = (*proxyjwt.Verifier)(nil)

	repo, users, prober := new(mocks.MockSSOConfigRepository), new(mocks.MockUserRepository), new(mocks.MockProxyTokenProber)
	const message = "services.NewSignInSettingsService: missing required dependency: "
	assert.PanicsWithValue(t, message+"SSOConfigRepo", func() { services.NewSignInSettingsService(nil, users, prober) })
	assert.PanicsWithValue(t, message+"UserRepo", func() { services.NewSignInSettingsService(repo, nil, prober) })
	assert.PanicsWithValue(t, message+"Prober", func() { services.NewSignInSettingsService(repo, users, nil) })
}

func TestSignInSettings_GetPolicy(t *testing.T) {
	t.Run("lists that are not set", func(t *testing.T) {
		s := newSignInSettings(t)
		s.repo.On("Get").Return(&models.SSOConfig{AutoRegister: true}, nil)
		s.users.On("CountPasswordOwners").Return(0, nil)

		view, err := s.service.GetPolicy()

		require.NoError(t, err)
		assertJSON(t, `{"allowedDomains":[],"allowedEmails":[],"autoRegister":true,"forceSSO":false,"hasPasswordOwner":false}`, view)
	})

	t.Run("everything set", func(t *testing.T) {
		s := newSignInSettings(t)
		s.repo.On("Get").Return(&models.SSOConfig{
			AllowedDomains: pq.StringArray{"example.com"}, AllowedEmails: pq.StringArray{"ana@example.com"}, ForceSSO: true}, nil)
		s.users.On("CountPasswordOwners").Return(2, nil)

		view, err := s.service.GetPolicy()

		require.NoError(t, err)
		assertJSON(t, `{"allowedDomains":["example.com"],"allowedEmails":["ana@example.com"],"autoRegister":false,"forceSSO":true,"hasPasswordOwner":true}`, view)
	})

	// Saved before such entries were refused. An owner must see them to fix them.
	t.Run("entries that can't be saved any more", func(t *testing.T) {
		s := newSignInSettings(t)
		s.repo.On("Get").Return(&models.SSOConfig{
			AllowedDomains: pq.StringArray{"example.com\u200b", "@example.com"}, AllowedEmails: pq.StringArray{"example.com"}}, nil)
		s.users.On("CountPasswordOwners").Return(1, nil)

		view, err := s.service.GetPolicy()

		require.NoError(t, err)
		assert.Equal(t, []string{"example.com\u200b", "@example.com"}, view.AllowedDomains)
		assert.Equal(t, []string{"example.com"}, view.AllowedEmails)
	})
}

// A missing row is a failure too, as in GET /settings/sso: the migration made
// it, so defaults would hide that something is wrong.
func TestSignInSettings_ReadFailures(t *testing.T) {
	for name, cause := range map[string]error{"database": errDatabase, "no row": gorm.ErrRecordNotFound} {
		for call, run := range map[string]func(*services.SignInSettingsService) (any, error){
			"GetPolicy": func(s *services.SignInSettingsService) (any, error) { return s.GetPolicy() },
			"GetJWT":    func(s *services.SignInSettingsService) (any, error) { return s.GetJWT() },
		} {
			t.Run(call+", "+name, func(t *testing.T) {
				s := newSignInSettings(t)
				s.repo.On("Get").Return(nil, cause)
				s.users.On("CountPasswordOwners").Return(1, nil).Maybe()

				got, err := run(s.service)

				assert.Nil(t, got)
				assert.ErrorIs(t, err, cause)
				assertNotInvalid(t, err)
			})
		}
	}

	t.Run("GetPolicy, owners", func(t *testing.T) {
		s := newSignInSettings(t)
		s.repo.On("Get").Return(&models.SSOConfig{}, nil).Maybe()
		s.users.On("CountPasswordOwners").Return(0, errDatabase)
		_, err := s.service.GetPolicy()
		assert.ErrorIs(t, err, errDatabase)
	})

	// Counting after the save would answer with an error although it is saved.
	t.Run("UpdatePolicy, owners: nothing is saved", func(t *testing.T) {
		s := newSignInSettings(t)
		s.users.On("CountPasswordOwners").Return(0, errDatabase)
		_, err := s.service.UpdatePolicy(policyInput(nil, nil, true, false))
		assert.ErrorIs(t, err, errDatabase)
	})

	t.Run("GetJWT, providers", func(t *testing.T) {
		s := newSignInSettings(t)
		s.repo.On("Get").Return(&models.SSOConfig{}, nil)
		s.repo.On("ListJWTProviders").Return(nil, errDatabase)
		_, err := s.service.GetJWT()
		assert.ErrorIs(t, err, errDatabase)
	})
}

func TestSignInSettings_SaveFailures(t *testing.T) {
	s := newSignInSettings(t)
	s.users.On("CountPasswordOwners").Return(1, nil)
	s.repo.On("UpdatePolicy", mock.Anything, mock.Anything).Return(errDatabase)
	s.repo.On("UpdateJWT", mock.Anything, mock.Anything, mock.Anything).Return(errDatabase)

	policy, err := s.service.UpdatePolicy(policyInput(nil, nil, true, false))
	assert.Nil(t, policy)
	assert.ErrorIs(t, err, errDatabase)
	assertNotInvalid(t, err)

	jwt, err := s.service.UpdateJWT(jwtInput(false))
	assert.Nil(t, jwt)
	assert.ErrorIs(t, err, errDatabase)
	assertNotInvalid(t, err)
}

func policyInput(domains, emails []string, autoRegister, forceSSO bool) services.SignInPolicyInput {
	return services.SignInPolicyInput{
		AllowedDomains: &domains, AllowedEmails: &emails, AutoRegister: &autoRegister, ForceSSO: &forceSSO}
}

func TestSignInSettings_UpdatePolicy_NeedsEveryField(t *testing.T) {
	for field, leaveOut := range map[string]func(*services.SignInPolicyInput){
		"allowedDomains": func(in *services.SignInPolicyInput) { in.AllowedDomains = nil },
		"allowedEmails":  func(in *services.SignInPolicyInput) { in.AllowedEmails = nil },
		"autoRegister":   func(in *services.SignInPolicyInput) { in.AutoRegister = nil },
		"forceSSO":       func(in *services.SignInPolicyInput) { in.ForceSSO = nil },
	} {
		t.Run(field, func(t *testing.T) {
			s := newSignInSettings(t)
			in := policyInput([]string{"example.com"}, []string{}, true, true)
			leaveOut(&in)

			view, err := s.service.UpdatePolicy(in)

			assert.Nil(t, view)
			assertInvalid(t, err, field+" is required")
		})
	}
}

// Dropping every entry would turn a list that was meant to limit who gets in
// into one that lets everyone in.
func TestSignInSettings_UpdatePolicy_OnlyBlankEntries(t *testing.T) {
	for _, blank := range [][]string{{""}, {" ", "\t\n"}} {
		for field, in := range map[string]services.SignInPolicyInput{
			"allowedDomains": policyInput(blank, []string{"ana@example.com"}, true, true),
			"allowedEmails":  policyInput([]string{"example.com"}, blank, true, true),
		} {
			t.Run(fmt.Sprintf("%s %q", field, blank), func(t *testing.T) {
				s := newSignInSettings(t)
				view, err := s.service.UpdatePolicy(in)
				assert.Nil(t, view)
				assertInvalid(t, err, field+" must not contain only blank entries")
			})
		}
	}
}

// Such an entry looks right and matches nobody, so Force SSO would cover no one.
func TestSignInSettings_UpdatePolicy_HiddenCharacters(t *testing.T) {
	for name, hidden := range map[string]string{
		"zero-width space at the end":                  "example.com\u200b",
		"zero-width space at the start, after a space": " \u200bexample.com",
		"only a zero-width space":                      "\u200b",
		"soft hyphen":                                  "exam\u00adple.com",
		"no-break space":                               "exam\u00a0ple.com",
		"NUL":                                          "example.com\x00",
		"line break":                                   "example.com\nexample.org",
	} {
		for field, in := range map[string]services.SignInPolicyInput{
			"allowedDomains": policyInput([]string{"example.org", hidden}, nil, true, true),
			"allowedEmails":  policyInput(nil, []string{"ana@example.org", hidden}, true, true),
		} {
			t.Run(field+": "+name, func(t *testing.T) {
				s := newSignInSettings(t)
				view, err := s.service.UpdatePolicy(in)
				assert.Nil(t, view)
				assertInvalid(t, err, field+"[1] must not have control or invisible characters")
			})
		}
	}
}

// These entries match nobody either. The position counts every entry that was
// sent, from 0, also the blank ones.
func TestSignInSettings_UpdatePolicy_NotADomain(t *testing.T) {
	for _, entry := range []string{
		"@example.com", "ana@example.com", "exam ple.com", "example.com example.org", "example.com,example.org",
		"https://example.com", "example.com/", "example.com/path", "example.com:443", "*.example.com", "*",
		".example.com", "example.com.", "example..com", ".", "<example.com>", "[192.0.2.1]",
		"exam'ple.com", "exam+ple.com", "example.com;", "exam\u2022ple.com",
	} {
		t.Run(entry, func(t *testing.T) {
			s := newSignInSettings(t)
			view, err := s.service.UpdatePolicy(policyInput([]string{"example.org", " ", entry}, nil, true, true))
			assert.Nil(t, view)
			assertInvalid(t, err, "allowedDomains[2] must be a domain such as example.com")
		})
	}
}

func TestSignInSettings_UpdatePolicy_NotAnEmail(t *testing.T) {
	for _, entry := range []string{
		"example.com", "@example.com", "ana", "ana@", "ana @example.com", "ana@example.com ben@example.com",
		"ana@example.com,ben@example.com", "Ana <ana@example.com>", "<ana@example.com>", "ana@@example.com",
		"mailto:ana@example.com", "ana@[192.0.2.1]", "*@example.com", "ana@*.example.com", "ana@example.com/",
	} {
		t.Run(entry, func(t *testing.T) {
			s := newSignInSettings(t)
			view, err := s.service.UpdatePolicy(policyInput(nil, []string{"ben@example.com", "", entry}, true, true))
			assert.Nil(t, view)
			assertInvalid(t, err, "allowedEmails[2] must be one plain email address")
		})
	}
}

func TestSignInSettings_UpdatePolicy_UnusualEntries(t *testing.T) {
	domains := []string{"localhost", "a-b.example.com", "xn--mnchen-3ya.example", "m\u00fcnchen.example", "1.example.com", "a_b.example.com",
		// Valid names with a character that is not a letter, mark or digit.
		"col\u00b7legi.cat", "paral\u00b7lel.cat", "\u30a2\u30fb\u30a4.jp", "\u05e6\u05d4\u05f4\u05dc.example",
		"\u03b1\u0375.example", "\u05d2\u05f3.example"}
	emails := []string{"ana+fastgateway@example.com", "ana.o'neil@example.com", "an\u00e1@m\u00fcnchen.example", "ana@localhost", "ana@col\u00b7legi.cat"}
	s := newSignInSettings(t)
	s.users.On("CountPasswordOwners").Return(1, nil)
	s.repo.On("UpdatePolicy", models.SignInPolicy{AllowedDomains: domains, AllowedEmails: emails}, theRule).Return(nil).Once()

	_, err := s.service.UpdatePolicy(policyInput(domains, emails, false, false))

	assert.NoError(t, err)
}

func TestSignInSettings_UpdatePolicy(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   services.SignInPolicyInput
		want models.SignInPolicy
		body string
	}{
		{"empty lists and false", policyInput([]string{}, []string{}, false, false),
			models.SignInPolicy{AllowedDomains: pq.StringArray{}, AllowedEmails: pq.StringArray{}},
			`{"allowedDomains":[],"allowedEmails":[],"autoRegister":false,"forceSSO":false,"hasPasswordOwner":true}`},
		{"entries are trimmed, blank ones dropped, and the case is kept",
			policyInput([]string{" Example.com ", "", "example.org"}, []string{"\tAna@Example.com", "  "}, true, true),
			models.SignInPolicy{AllowedDomains: pq.StringArray{"Example.com", "example.org"},
				AllowedEmails: pq.StringArray{"Ana@Example.com"}, AutoRegister: true, ForceSSO: true},
			`{"allowedDomains":["Example.com","example.org"],"allowedEmails":["Ana@Example.com"],"autoRegister":true,"forceSSO":true,"hasPasswordOwner":true}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSignInSettings(t)
			s.users.On("CountPasswordOwners").Return(1, nil)
			s.repo.On("UpdatePolicy", tc.want, theRule).Return(nil).Once()

			view, err := s.service.UpdatePolicy(tc.in)

			require.NoError(t, err)
			assertJSON(t, tc.body, view)
		})
	}
}

func TestSignInSettings_GetJWT(t *testing.T) {
	s := newSignInSettings(t)
	s.repo.On("Get").Return(&models.SSOConfig{Enabled: true}, nil)
	s.repo.On("ListJWTProviders").Return(nil, nil)

	got, err := s.service.GetJWT()

	require.NoError(t, err)
	assertJSON(t, `{"enabled":false,"providers":[]}`, got)

	s = newSignInSettings(t)
	s.repo.On("Get").Return(&models.SSOConfig{JWTEnabled: true}, nil)
	s.repo.On("ListJWTProviders").Return([]models.SignInJWTProvider{
		{Position: 1, Label: "Teleport", Header: "Teleport-Jwt-Assertion", Issuer: "proxy.example.com",
			Audience: "https://fastgateway.example.com", JWKSURL: "https://proxy.example.com/jwks.json", EmailClaim: "username"},
		{Position: 2, Label: "Second"},
	}, nil)

	got, err = s.service.GetJWT()

	require.NoError(t, err)
	assertJSON(t, `{"enabled":true,"providers":[
		{"label":"Teleport","header":"Teleport-Jwt-Assertion","issuer":"proxy.example.com","audience":"https://fastgateway.example.com","jwksUrl":"https://proxy.example.com/jwks.json","emailClaim":"username"},
		{"label":"Second","header":"","issuer":"","audience":"","jwksUrl":"","emailClaim":""}]}`, got)
}

func teleport() services.JWTProviderInput {
	return services.JWTProviderInput{Label: "Teleport", Header: "Teleport-Jwt-Assertion", Issuer: "proxy.example.com",
		Audience: "https://fastgateway.example.com", JWKSURL: "https://proxy.example.com/jwks.json", EmailClaim: "username"}
}

// teleports returns n valid providers with different issuers.
func teleports(n int) []services.JWTProviderInput {
	list := make([]services.JWTProviderInput, n)
	for i := range list {
		list[i] = teleport()
		list[i].Issuer = fmt.Sprintf("proxy-%d.example.com", i)
	}
	return list
}

func jwtInput(enabled bool, providers ...services.JWTProviderInput) services.JWTSettingsInput {
	providers = append([]services.JWTProviderInput{}, providers...)
	return services.JWTSettingsInput{Enabled: &enabled, Providers: &providers}
}

// Reading a missing field as false or empty would turn JWT sign-in off or
// remove every provider.
func TestSignInSettings_UpdateJWT_NeedsEveryField(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   services.JWTSettingsInput
		want string
	}{
		{"neither", services.JWTSettingsInput{}, "enabled is required"},
		{"no enabled", services.JWTSettingsInput{Providers: jwtInput(true, teleport()).Providers}, "enabled is required"},
		{"no providers while on", services.JWTSettingsInput{Enabled: new(true)}, "providers is required"},
		{"no providers while off", services.JWTSettingsInput{Enabled: new(false)}, "providers is required"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSignInSettings(t)
			got, err := s.service.UpdateJWT(tc.in)
			assert.Nil(t, got)
			assertInvalid(t, err, tc.want)
		})
	}
}

func TestSignInSettings_UpdateJWT(t *testing.T) {
	t.Run("values are trimmed and defaults filled in", func(t *testing.T) {
		s := newSignInSettings(t)
		s.repo.On("UpdateJWT", true, []models.SignInJWTProvider{
			{Label: "Teleport", Header: "Teleport-Jwt-Assertion", Issuer: "proxy.example.com",
				Audience: "https://fastgateway.example.com", JWKSURL: "https://proxy.example.com/jwks.json", EmailClaim: "username"},
			{Label: "JWT 2", Header: "X-Second", Issuer: "second", Audience: "fastgateway",
				JWKSURL: "https://second.example.com:8443/keys?set=1", EmailClaim: "email"},
		}, theRule).Return(nil).Once()

		got, err := s.service.UpdateJWT(jwtInput(true,
			services.JWTProviderInput{Label: " Teleport ", Header: " Teleport-Jwt-Assertion ", Issuer: "\tproxy.example.com ", Audience: " https://fastgateway.example.com\n",
				JWKSURL: " https://proxy.example.com/jwks.json ", EmailClaim: " username "},
			services.JWTProviderInput{Label: "  ", Header: "X-Second", Issuer: "second", Audience: "fastgateway", JWKSURL: "https://second.example.com:8443/keys?set=1", EmailClaim: " "},
		))

		require.NoError(t, err)
		assertJSON(t, `{"enabled":true,"providers":[
			{"label":"Teleport","header":"Teleport-Jwt-Assertion","issuer":"proxy.example.com","audience":"https://fastgateway.example.com","jwksUrl":"https://proxy.example.com/jwks.json","emailClaim":"username"},
			{"label":"JWT 2","header":"X-Second","issuer":"second","audience":"fastgateway","jwksUrl":"https://second.example.com:8443/keys?set=1","emailClaim":"email"}]}`, got)
	})

	t.Run("no providers while disabled", func(t *testing.T) {
		s := newSignInSettings(t)
		s.repo.On("UpdateJWT", false, []models.SignInJWTProvider{}, theRule).Return(nil).Once()

		got, err := s.service.UpdateJWT(jwtInput(false))

		require.NoError(t, err)
		assertJSON(t, `{"enabled":false,"providers":[]}`, got)
	})

	t.Run("the most and the longest that fit", func(t *testing.T) {
		s := newSignInSettings(t)
		list := teleports(10)
		// Postgres counts characters, not bytes.
		list[0].Label = strings.Repeat("é", 64)
		list[0].Header = strings.Repeat("h", 255)
		list[0].Issuer = strings.Repeat("é", 500)
		list[0].Audience = strings.Repeat("a", 500)
		list[0].JWKSURL = "https://proxy.example.com/" + strings.Repeat("k", 500-len("https://proxy.example.com/"))
		list[0].EmailClaim = strings.Repeat("c", 255)
		s.repo.On("UpdateJWT", true, mock.Anything, theRule).Return(nil).Once()

		got, err := s.service.UpdateJWT(jwtInput(true, list...))

		require.NoError(t, err)
		assert.Equal(t, list, got.Providers)
	})
}

// invalidProviders are the rules for one provider. Each breaks one rule of a
// valid provider; want has no index.
var invalidProviders = []struct {
	name   string
	change func(*services.JWTProviderInput)
	want   string
}{
	{"label too long", func(p *services.JWTProviderInput) { p.Label = strings.Repeat("a", 65) }, "label can have at most 64 characters"},
	{"label with a line break", func(p *services.JWTProviderInput) { p.Label = "a\nb" }, "label must not have control or invisible characters"},
	{"label with a zero-width space", func(p *services.JWTProviderInput) { p.Label = "a\u200bb" }, "label must not have control or invisible characters"},
	{"no header", func(p *services.JWTProviderInput) { p.Header = " " }, "header is required"},
	{"header too long", func(p *services.JWTProviderInput) { p.Header = strings.Repeat("a", 256) }, "header can have at most 255 characters"},
	{"header with a space", func(p *services.JWTProviderInput) { p.Header = "X Jwt" }, "header is not a valid header name"},
	{"header with a colon", func(p *services.JWTProviderInput) { p.Header = "X-Jwt:" }, "header is not a valid header name"},
	{"header with a letter outside ASCII", func(p *services.JWTProviderInput) { p.Header = "X-Jwé" }, "header is not a valid header name"},
	{"header with a control character", func(p *services.JWTProviderInput) { p.Header = "X\x00Jwt" }, "header must not have control or invisible characters"},
	{"Authorization", func(p *services.JWTProviderInput) { p.Header = "Authorization" }, "header can't be Authorization or Cookie"},
	{"authorization in lower case", func(p *services.JWTProviderInput) { p.Header = "authorization" }, "header can't be Authorization or Cookie"},
	{"cookie", func(p *services.JWTProviderInput) { p.Header = " cOOkie " }, "header can't be Authorization or Cookie"},
	{"no issuer", func(p *services.JWTProviderInput) { p.Issuer = "" }, "issuer is required"},
	{"issuer too long", func(p *services.JWTProviderInput) { p.Issuer = strings.Repeat("a", 501) }, "issuer can have at most 500 characters"},
	{"issuer with a line separator", func(p *services.JWTProviderInput) { p.Issuer = "a\u2028b" }, "issuer must not have control or invisible characters"},
	{"no audience", func(p *services.JWTProviderInput) { p.Audience = "" }, "audience is required"},
	{"audience too long", func(p *services.JWTProviderInput) { p.Audience = strings.Repeat("a", 501) }, "audience can have at most 500 characters"},
	{"audience with an escape", func(p *services.JWTProviderInput) { p.Audience = "a\x1b[2Jb" }, "audience must not have control or invisible characters"},
	{"no JWKS URL", func(p *services.JWTProviderInput) { p.JWKSURL = "" }, "jwksUrl is required"},
	{"JWKS URL too long", func(p *services.JWTProviderInput) { p.JWKSURL = "https://a.example.com/" + strings.Repeat("a", 500) }, "jwksUrl can have at most 500 characters"},
	{"JWKS URL with http", func(p *services.JWTProviderInput) { p.JWKSURL = "http://proxy.example.com/jwks.json" }, "jwksUrl must be an https URL with a host"},
	{"JWKS URL without a scheme", func(p *services.JWTProviderInput) { p.JWKSURL = "proxy.example.com/jwks.json" }, "jwksUrl must be an https URL with a host"},
	{"JWKS URL without a host", func(p *services.JWTProviderInput) { p.JWKSURL = "https:///jwks.json" }, "jwksUrl must be an https URL with a host"},
	{"JWKS URL with only a port", func(p *services.JWTProviderInput) { p.JWKSURL = "https://:443/jwks.json" }, "jwksUrl must be an https URL with a host"},
	{"JWKS URL that can't be read", func(p *services.JWTProviderInput) { p.JWKSURL = "https://proxy.example.com:port/" }, "jwksUrl must be an https URL with a host"},
	{"JWKS URL with credentials", func(p *services.JWTProviderInput) { p.JWKSURL = "https://ana:pass@proxy.example.com/" }, "jwksUrl must not have a user name or password"},
	{"JWKS URL with a user", func(p *services.JWTProviderInput) { p.JWKSURL = "https://ana@proxy.example.com/" }, "jwksUrl must not have a user name or password"},
	{"JWKS URL with a fragment", func(p *services.JWTProviderInput) { p.JWKSURL = "https://proxy.example.com/#keys" }, "jwksUrl must not have a fragment"},
	{"JWKS URL with an empty fragment", func(p *services.JWTProviderInput) { p.JWKSURL = "https://proxy.example.com/#" }, "jwksUrl must not have a fragment"},
	{"email claim too long", func(p *services.JWTProviderInput) { p.EmailClaim = strings.Repeat("a", 256) }, "emailClaim can have at most 255 characters"},
	{"email claim with a tab", func(p *services.JWTProviderInput) { p.EmailClaim = "a\tb" }, "emailClaim must not have control or invisible characters"},
}

func TestSignInSettings_UpdateJWT_InvalidProvider(t *testing.T) {
	for _, tc := range invalidProviders {
		for _, enabled := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, enabled %t", tc.name, enabled), func(t *testing.T) {
				s := newSignInSettings(t)
				list := teleports(3)
				tc.change(&list[2])

				got, err := s.service.UpdateJWT(jwtInput(enabled, list...))

				assert.Nil(t, got)
				assertInvalid(t, err, "providers[2]."+tc.want)
			})
		}
	}
}

func TestSignInSettings_UpdateJWT_InvalidList(t *testing.T) {
	sameIssuer := teleports(3)
	sameIssuer[0].Issuer, sameIssuer[2].Issuer = "proxy.example.com ", " proxy.example.com"
	for _, tc := range []struct {
		name string
		in   services.JWTSettingsInput
		want string
	}{
		{"none while enabled", jwtInput(true), "providers must have at least 1 entry when JWT sign-in is on"},
		{"11", jwtInput(true, teleports(11)...), "providers can have at most 10 entries"},
		{"11 while disabled", jwtInput(false, teleports(11)...), "providers can have at most 10 entries"},
		{"an issuer used twice", jwtInput(true, sameIssuer...), "providers[2].issuer is already used by providers[0]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSignInSettings(t)
			got, err := s.service.UpdateJWT(tc.in)
			assert.Nil(t, got)
			assertInvalid(t, err, tc.want)
		})
	}

	t.Run("issuers that differ by case are different", func(t *testing.T) {
		s := newSignInSettings(t)
		list := teleports(2)
		list[1].Issuer = strings.ToUpper(list[0].Issuer)
		s.repo.On("UpdateJWT", true, mock.Anything, theRule).Return(nil).Once()
		_, err := s.service.UpdateJWT(jwtInput(true, list...))
		assert.NoError(t, err)
	})
}

func TestSignInSettings_TestJWT(t *testing.T) {
	t.Run("probes the normalized provider with the request's headers", func(t *testing.T) {
		s := newSignInSettings(t)
		ctx := context.WithValue(context.Background(), contextKey{}, "request")
		h := http.Header{"Teleport-Jwt-Assertion": {"token"}}
		in := teleport()
		in.Label, in.JWKSURL, in.EmailClaim = "", " "+in.JWKSURL+" ", ""
		want := proxyjwt.ProbeResult{Keys: 2, Check: "audience", Issuer: "proxy.example.com", Audience: []string{"other"}}
		s.prober.On("Probe", ctx, h, proxyjwt.Provider{
			Label: "JWT 1", Header: in.Header, Issuer: in.Issuer, Audience: in.Audience,
			JWKSURL: "https://proxy.example.com/jwks.json", EmailClaim: "email",
		}).Return(want).Once()

		got, err := s.service.TestJWT(ctx, h, in)

		require.NoError(t, err)
		assert.Equal(t, &want, got)
	})

	// Probe is not set up: it panics on an empty JWKS URL.
	for _, tc := range invalidProviders {
		t.Run(tc.name, func(t *testing.T) {
			s := newSignInSettings(t)
			in := teleport()
			tc.change(&in)
			got, err := s.service.TestJWT(context.Background(), http.Header{}, in)
			assert.Nil(t, got)
			assertInvalid(t, err, tc.want)
		})
	}
}
