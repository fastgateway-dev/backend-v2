package services_test

import (
	"bytes"
	"errors"
	"log"
	"testing"

	"github.com/fastgateway-dev/backend-v2/internal/mocks"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/services"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

var errDatabase = errors.New("connection refused")

// kelvinMike is not mike@example.com: it starts with "mi" and the Kelvin sign
// (U+212A), which Postgres and strings.EqualFold both turn into a plain "k".
const kelvinMike = "mi\u212Ae@example.com"

// lookAlikes are pairs of different emails that strings.EqualFold calls equal.
// In the last two pairs, both emails have the same number of bytes.
var lookAlikes = []struct{ name, a, b string }{
	{"Kelvin sign and k", kelvinMike, "mike@example.com"},
	{"micro sign and Greek mu", "\u00B5@example.com", "\u03BC@example.com"},
	{"Kelvin sign and k swapped", "\u212Ak@example.com", "k\u212A@example.com"},
}

func newTestSignInAccounts(t *testing.T) (*services.SignInAccounts, *mocks.MockUserRepository, *mocks.MockTeamRepository, *mocks.MockTeamEmailInviteRepository) {
	users := mocks.NewMockUserRepository(t)
	teams := mocks.NewMockTeamRepository(t)
	invites := mocks.NewMockTeamEmailInviteRepository(t)
	return services.NewSignInAccounts(users, teams, invites), users, teams, invites
}

// captureLog returns what is logged until the test ends.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var out bytes.Buffer
	before := log.Writer()
	log.SetOutput(&out)
	t.Cleanup(func() { log.SetOutput(before) })
	return &out
}

func assertDenied(t *testing.T, err error, reason string) {
	t.Helper()
	var denied *services.SignInDeniedError
	require.ErrorAs(t, err, &denied)
	assert.Equal(t, reason, denied.Reason)
	assert.EqualError(t, err, reason)
}

func TestSignInPolicy(t *testing.T) {
	const (
		domainDenied = `email domain "example.com" is not allowed`
		emailDenied  = `email "ana@example.com" is not in the allowed list`
	)
	for _, tc := range []struct {
		name    string
		domains []string
		emails  []string
		email   string
		denied  string
	}{
		{"nothing set", nil, nil, "ana@example.com", ""},
		{"domain matches", []string{"example.org", "example.com"}, nil, "ana@example.com", ""},
		{"domain does not match", []string{"example.org"}, nil, "ana@example.com", domainDenied},
		{"a subdomain is another domain", []string{"sub.example.com"}, nil, "ana@example.com", domainDenied},
		{"email matches", nil, []string{"ben@example.com", "ana@example.com"}, "ana@example.com", ""},
		{"email does not match", nil, []string{"ben@example.com"}, "ana@example.com", emailDenied},
		{"both match", []string{"example.com"}, []string{"ana@example.com"}, "ana@example.com", ""},
		{"only the domain matches", []string{"example.com"}, []string{"ben@example.com"}, "ana@example.com", emailDenied},
		{"only the email matches", []string{"example.org"}, []string{"ana@example.com"}, "ana@example.com", domainDenied},
		{"case is ignored", []string{"EXAMPLE.com"}, []string{"ANA@example.com"}, "ana@Example.COM", ""},
		{"the domain is after the last @", []string{"example.com"}, nil, `"a@b"@example.com`, ""},
		{"not after the first @", []string{`b"@example.com`}, nil, `"a@b"@example.com`, domainDenied},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := services.CheckSignInPolicyForTest(&models.SSOConfig{AllowedDomains: tc.domains, AllowedEmails: tc.emails}, tc.email)
			if tc.denied == "" {
				assert.NoError(t, err)
				return
			}
			assertDenied(t, err, tc.denied)
		})
	}
}

func TestSignInPolicy_LookAlikeEmails(t *testing.T) {
	for _, pair := range lookAlikes {
		t.Run(pair.name, func(t *testing.T) {
			cfg := &models.SSOConfig{AllowedEmails: []string{pair.b}}
			assertDenied(t, services.CheckSignInPolicyForTest(cfg, pair.a), `email "`+pair.a+`" is not in the allowed list`)
			assert.NoError(t, services.CheckSignInPolicyForTest(cfg, pair.b))
		})
	}
}

// kelvinDomain starts with the Kelvin sign, which strings.EqualFold and
// strings.ToLower take for a k.
const kelvinDomain = "\u212Aelvin.example.com"

// The allowlist, Force SSO and the comparison of two lists use one rule.
func TestDomains_LookAlikes(t *testing.T) {
	for _, pair := range []struct{ name, allowed, other string }{
		{"Kelvin sign in the email", "kelvin.example.com", kelvinDomain},
		{"Kelvin sign in the list", kelvinDomain, "kelvin.example.com"},
	} {
		t.Run(pair.name, func(t *testing.T) {
			cfg := &models.SSOConfig{Enabled: true, ForceSSO: true, AllowedDomains: []string{pair.allowed}}
			repo := mocks.NewMockSSOConfigRepository(t)
			repo.On("Get").Return(cfg, nil)
			forced := services.NewForceSSOPolicy(repo).ShouldForceSSO

			assert.Error(t, services.CheckSignInPolicyForTest(cfg, "ana@"+pair.other))
			assert.NoError(t, services.CheckSignInPolicyForTest(cfg, "ana@"+pair.allowed))
			assert.False(t, forced("ana@"+pair.other, models.UserRoleUser))
			assert.True(t, forced("ana@"+pair.allowed, models.UserRoleUser))

			replaced := *cfg
			replaced.AllowedDomains = []string{pair.other}
			assert.True(t, services.MustEndForcedSessionsForTest(cfg, &replaced))
		})
	}
}

func TestNewSignInAccounts_RequiresEveryDependency(t *testing.T) {
	users, teams, invites := new(mocks.MockUserRepository), new(mocks.MockTeamRepository), new(mocks.MockTeamEmailInviteRepository)
	const message = "services.NewSignInAccounts: missing required dependency: "
	assert.PanicsWithValue(t, message+"UserRepo", func() { services.NewSignInAccounts(nil, teams, invites) })
	assert.PanicsWithValue(t, message+"TeamRepo", func() { services.NewSignInAccounts(users, nil, invites) })
	assert.PanicsWithValue(t, message+"EmailInviteRepo", func() { services.NewSignInAccounts(users, teams, nil) })
}

func TestSignInAccounts_Find(t *testing.T) {
	lower := models.User{ID: uuid.New(), Email: "ana@example.com"}
	mixed := models.User{ID: uuid.New(), Email: "Ana@example.com"}

	for _, tc := range []struct {
		name   string
		email  string
		stored []models.User
		want   *uuid.UUID
	}{
		{"none", "ana@example.com", nil, nil},
		{"an exact match wins", "Ana@example.com", []models.User{lower, mixed}, &mixed.ID},
		{"one match by case", "ANA@Example.com", []models.User{lower}, &lower.ID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			accounts, users, _, _ := newTestSignInAccounts(t)
			users.On("FindByEmailFold", tc.email).Return(tc.stored, nil)

			got, err := accounts.Find(tc.email)

			require.NoError(t, err)
			if tc.want == nil {
				assert.Nil(t, got)
				return
			}
			require.NotNil(t, got)
			assert.Equal(t, *tc.want, got.ID)
		})
	}

	for _, pair := range lookAlikes {
		t.Run("no match: "+pair.name, func(t *testing.T) {
			accounts, users, _, _ := newTestSignInAccounts(t)
			users.On("FindByEmailFold", pair.a).Return([]models.User{{ID: uuid.New(), Email: pair.b}}, nil)

			got, err := accounts.Find(pair.a)

			require.NoError(t, err)
			assert.Nil(t, got)
		})
	}

	t.Run("several by case are refused and logged", func(t *testing.T) {
		logged := captureLog(t)
		accounts, users, _, _ := newTestSignInAccounts(t)
		users.On("FindByEmailFold", "ANA@example.com").Return([]models.User{lower, mixed}, nil)

		got, err := accounts.Find("ANA@example.com")

		assert.Nil(t, got)
		assertDenied(t, err, "several accounts use this email address; ask an owner to fix them")
		assert.Contains(t, logged.String(), lower.ID.String())
		assert.Contains(t, logged.String(), mixed.ID.String())
	})

	t.Run("a database error is not none", func(t *testing.T) {
		accounts, users, _, _ := newTestSignInAccounts(t)
		users.On("FindByEmailFold", "ana@example.com").Return(nil, errDatabase)

		got, err := accounts.Find("ana@example.com")

		assert.Nil(t, got)
		assert.ErrorIs(t, err, errDatabase)
	})
}

func TestSignInAccounts_Register(t *testing.T) {
	const email = "ana@example.com"

	t.Run("creates a user and applies the invites", func(t *testing.T) {
		accounts, users, teams, invites := newTestSignInAccounts(t)
		subject := "subject-1"
		first := models.TeamEmailInvite{ID: uuid.New(), TeamID: uuid.New(), Email: "Ana@example.com"}
		second := models.TeamEmailInvite{ID: uuid.New(), TeamID: uuid.New(), Email: email}
		users.On("Create", mock.Anything).Return(nil).Once()
		invites.On("GetByEmail", email).Return([]models.TeamEmailInvite{first, second}, nil)
		var members []uuid.UUID
		for _, invite := range []models.TeamEmailInvite{first, second} {
			teams.On("AddMember", invite.TeamID, mock.Anything).Return(nil).Once().
				Run(func(args mock.Arguments) { members = append(members, args.Get(1).(uuid.UUID)) })
			invites.On("Delete", invite.ID).Return(nil).Once()
		}

		user, created, err := accounts.Register(email, "jwt", &subject)

		require.NoError(t, err)
		assert.True(t, created)
		assert.Equal(t, email, user.Email)
		assert.Equal(t, models.UserRoleUser, user.Role)
		assert.True(t, user.IsActive)
		assert.Nil(t, user.PasswordHash)
		assert.Equal(t, "jwt", user.AuthProvider)
		assert.Equal(t, &subject, user.ProviderSubject)
		assert.NotEmpty(t, user.Username)
		assert.Equal(t, []uuid.UUID{user.ID, user.ID}, members)
		users.AssertCalled(t, "Create", user)
	})

	t.Run("an invite that fails is kept and logged", func(t *testing.T) {
		logged := captureLog(t)
		accounts, users, teams, invites := newTestSignInAccounts(t)
		failing := models.TeamEmailInvite{ID: uuid.New(), TeamID: uuid.New(), Email: email}
		working := models.TeamEmailInvite{ID: uuid.New(), TeamID: uuid.New(), Email: email}
		users.On("Create", mock.Anything).Return(nil)
		invites.On("GetByEmail", email).Return([]models.TeamEmailInvite{failing, working}, nil)
		teams.On("AddMember", failing.TeamID, mock.Anything).Return(errDatabase)
		teams.On("AddMember", working.TeamID, mock.Anything).Return(nil)
		invites.On("Delete", working.ID).Return(nil)

		_, created, err := accounts.Register(email, "jwt", nil)

		require.NoError(t, err)
		assert.True(t, created)
		assert.Contains(t, logged.String(), failing.ID.String())
		assert.Contains(t, logged.String(), errDatabase.Error())
		assert.NotContains(t, logged.String(), working.ID.String())
	})

	t.Run("an invite that stays after it was applied is logged", func(t *testing.T) {
		logged := captureLog(t)
		accounts, users, teams, invites := newTestSignInAccounts(t)
		invite := models.TeamEmailInvite{ID: uuid.New(), TeamID: uuid.New(), Email: email}
		users.On("Create", mock.Anything).Return(nil)
		invites.On("GetByEmail", email).Return([]models.TeamEmailInvite{invite}, nil)
		teams.On("AddMember", invite.TeamID, mock.Anything).Return(nil)
		invites.On("Delete", invite.ID).Return(errDatabase)

		_, created, err := accounts.Register(email, "jwt", nil)

		require.NoError(t, err)
		assert.True(t, created)
		assert.Contains(t, logged.String(), invite.ID.String())
	})

	t.Run("invites that can't be read are logged", func(t *testing.T) {
		logged := captureLog(t)
		accounts, users, _, invites := newTestSignInAccounts(t)
		users.On("Create", mock.Anything).Return(nil)
		invites.On("GetByEmail", email).Return(nil, errDatabase)

		_, created, err := accounts.Register(email, "jwt", nil)

		require.NoError(t, err)
		assert.True(t, created)
		assert.Contains(t, logged.String(), errDatabase.Error())
	})

	t.Run("two invites to one team that differ by case are both used up", func(t *testing.T) {
		logged := captureLog(t)
		accounts, users, teams, invites := newTestSignInAccounts(t)
		first := models.TeamEmailInvite{ID: uuid.New(), TeamID: uuid.New(), Email: "Ana@example.com"}
		second := models.TeamEmailInvite{ID: uuid.New(), TeamID: first.TeamID, Email: email}
		users.On("Create", mock.Anything).Return(nil)
		invites.On("GetByEmail", email).Return([]models.TeamEmailInvite{first, second}, nil)
		// The database refuses a second membership in the same team.
		teams.On("AddMember", first.TeamID, mock.Anything).Return(nil).Once()
		invites.On("Delete", first.ID).Return(nil).Once()
		invites.On("Delete", second.ID).Return(nil).Once()

		_, created, err := accounts.Register(email, "jwt", nil)

		require.NoError(t, err)
		assert.True(t, created)
		assert.Empty(t, logged.String())
	})

	for _, pair := range lookAlikes {
		t.Run("an invite is left alone: "+pair.name, func(t *testing.T) {
			accounts, users, _, invites := newTestSignInAccounts(t)
			users.On("Create", mock.Anything).Return(nil)
			invites.On("GetByEmail", pair.a).Return([]models.TeamEmailInvite{
				{ID: uuid.New(), TeamID: uuid.New(), Email: pair.b},
			}, nil)

			_, created, err := accounts.Register(pair.a, "jwt", nil)

			require.NoError(t, err)
			assert.True(t, created)
		})
	}

	errDuplicate := errors.New("duplicate key value violates unique constraint")

	t.Run("an account created at the same moment is returned", func(t *testing.T) {
		accounts, users, _, _ := newTestSignInAccounts(t)
		existing := models.User{ID: uuid.New(), Email: email}
		users.On("Create", mock.Anything).Return(errDuplicate)
		users.On("FindByEmailFold", email).Return([]models.User{existing}, nil)

		user, created, err := accounts.Register(email, "jwt", nil)

		require.NoError(t, err)
		assert.False(t, created)
		assert.Equal(t, &existing, user)
	})

	t.Run("the create error is returned when there is still no account", func(t *testing.T) {
		accounts, users, _, _ := newTestSignInAccounts(t)
		users.On("Create", mock.Anything).Return(errDuplicate)
		users.On("FindByEmailFold", email).Return(nil, nil)

		user, created, err := accounts.Register(email, "jwt", nil)

		assert.Nil(t, user)
		assert.False(t, created)
		assert.ErrorIs(t, err, errDuplicate)
	})

	t.Run("a failed second lookup is returned with the create error", func(t *testing.T) {
		accounts, users, _, _ := newTestSignInAccounts(t)
		users.On("Create", mock.Anything).Return(errDuplicate)
		users.On("FindByEmailFold", email).Return(nil, errDatabase)

		user, created, err := accounts.Register(email, "jwt", nil)

		assert.Nil(t, user)
		assert.False(t, created)
		assert.ErrorIs(t, err, errDuplicate)
		assert.ErrorIs(t, err, errDatabase)
	})
}

func TestForceSSOActive(t *testing.T) {
	for _, tc := range []struct {
		force, oidc, jwt, want bool
	}{
		{true, true, false, true},
		{true, false, true, true},
		{true, true, true, true},
		{true, false, false, false},
		{false, true, true, false},
	} {
		cfg := &models.SSOConfig{ForceSSO: tc.force, Enabled: tc.oidc, JWTEnabled: tc.jwt}
		assert.Equal(t, tc.want, services.ForceSSOActiveForTest(cfg), "%+v", tc)
	}
}

func TestShouldForceSSO_WithOnlyJWTOn(t *testing.T) {
	repo := new(mocks.MockSSOConfigRepository)
	repo.On("Get").Return(&models.SSOConfig{
		ForceSSO: true, JWTEnabled: true, AllowedDomains: []string{"example.com"},
	}, nil)
	policy := services.NewForceSSOPolicy(repo)

	assert.True(t, policy.ShouldForceSSO("ana@example.com", models.UserRoleUser))
	assert.True(t, policy.ShouldForceSSO(`"a@b"@example.com`, models.UserRoleUser), "the domain is after the last @")
	assert.False(t, policy.ShouldForceSSO("ana@example.org", models.UserRoleUser))
	assert.False(t, policy.ShouldForceSSO("ana@example.com", models.UserRoleOwner), "owners are exempt")
}

func TestShouldForceSSO_SettingsThatCannotBeRead(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		forced bool
		log    string
	}{
		{"no settings yet", gorm.ErrRecordNotFound, false, ""},
		{"database error", errDatabase, true, errDatabase.Error()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logged := captureLog(t)
			repo := mocks.NewMockSSOConfigRepository(t)
			repo.On("Get").Return(nil, tc.err).Once()

			assert.Equal(t, tc.forced, services.NewForceSSOPolicy(repo).ShouldForceSSO("ana@example.com", models.UserRoleUser))
			if tc.log == "" {
				assert.Empty(t, logged.String())
			} else {
				assert.Contains(t, logged.String(), tc.log)
			}
		})
	}

	t.Run("owners are exempt without a read", func(t *testing.T) {
		repo := mocks.NewMockSSOConfigRepository(t) // panics on any call
		assert.False(t, services.NewForceSSOPolicy(repo).ShouldForceSSO("ana@example.com", models.UserRoleOwner))
	})
}

func TestMustEndForcedSessions(t *testing.T) {
	active := models.SSOConfig{Enabled: true, ForceSSO: true, AllowedDomains: []string{"example.com", "example.org"}}
	with := func(change func(*models.SSOConfig)) models.SSOConfig {
		cfg := active
		change(&cfg)
		return cfg
	}
	domains := func(list ...string) models.SSOConfig {
		return with(func(c *models.SSOConfig) { c.AllowedDomains = list })
	}
	allOff := with(func(c *models.SSOConfig) { c.Enabled = false })

	for _, tc := range []struct {
		name          string
		before, after models.SSOConfig
		want          bool
	}{
		{"OIDC turned on", allOff, active, true},
		{"JWT turned on", allOff, with(func(c *models.SSOConfig) { c.Enabled, c.JWTEnabled = false, true }), true},
		{"Force SSO turned on", with(func(c *models.SSOConfig) { c.ForceSSO = false }), active, true},
		{"domain added", active, domains("example.com", "example.org", "example.net"), true},
		{"domain removed", active, domains("example.com"), true},
		{"domain replaced", active, domains("example.com", "example.net"), true},
		{"all domains removed", active, domains(), true},
		{"nothing changed", active, active, false},
		{"domains in another order and case", active, domains("Example.ORG", "example.com"), false},
		{"a domain listed twice", active, domains("example.com", "example.org", "EXAMPLE.com"), false},
		{"another field changed", active, with(func(c *models.SSOConfig) { c.AutoRegister = true }), false},
		{"the second method turned on", active, with(func(c *models.SSOConfig) { c.JWTEnabled = true }), false},
		{"turned off", active, allOff, false},
		{"turned off with other domains", active, with(func(c *models.SSOConfig) { c.ForceSSO, c.AllowedDomains = false, nil }), false},
		{"domains changed while off", allOff, with(func(c *models.SSOConfig) { c.Enabled, c.AllowedDomains = false, nil }), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, services.MustEndForcedSessionsForTest(&tc.before, &tc.after))
		})
	}
}

// unavailable is what the login page shows when the database fails.
const unavailable = "can't sign you in right now, try again"

func TestHandleCallback_Accounts(t *testing.T) {
	const subject = "subject-1"
	register := models.SSOConfig{AutoRegister: true}
	claims := func(email string) jwt.MapClaims { return jwt.MapClaims{"sub": subject, "email": email} }

	t.Run("an account with the email in another case is linked", func(t *testing.T) {
		svc, ssoRepo, users, _, _ := newTestSSOService()
		ana := models.User{ID: uuid.New(), Email: "ana@example.com", IsActive: true, AuthProvider: "local"}
		users.On("GetByProviderSubject", subject).Return(nil, gorm.ErrRecordNotFound)
		users.On("FindByEmailFold", "Ana@example.com").Return([]models.User{ana}, nil)
		linked := ana
		linked.AuthProvider, linked.ProviderSubject = "oidc", new(string)
		*linked.ProviderSubject = subject
		users.On("Update", &linked).Return(nil).Once()

		result, err := signInWithOIDC(t, svc, ssoRepo, models.SSOConfig{AutoRegister: true, ProviderName: "Okta"}, claims("Ana@example.com"))

		require.NoError(t, err)
		assert.False(t, result.IsNewUser)
		assert.Equal(t, "access", result.AccessToken)
		assert.Equal(t, &linked, result.User)
		assert.Equal(t, "Okta", result.ProviderName)
		users.AssertExpectations(t)
	})

	t.Run("a new account is created already linked", func(t *testing.T) {
		svc, ssoRepo, users, _, invites := newTestSSOService()
		users.On("GetByProviderSubject", subject).Return(nil, gorm.ErrRecordNotFound)
		users.On("FindByEmailFold", "ana@example.com").Return(nil, nil)
		users.On("Create", mock.MatchedBy(func(u *models.User) bool {
			return u.AuthProvider == "oidc" && u.ProviderSubject != nil && *u.ProviderSubject == subject
		})).Return(nil).Once()
		invites.On("GetByEmail", "ana@example.com").Return(nil, nil)

		result, err := signInWithOIDC(t, svc, ssoRepo, register, claims("ana@example.com"))

		require.NoError(t, err)
		assert.True(t, result.IsNewUser)
		assert.Equal(t, "ana@example.com", result.User.Email)
		users.AssertExpectations(t)
	})

	t.Run("an account created at the same moment is linked", func(t *testing.T) {
		svc, ssoRepo, users, _, _ := newTestSSOService()
		ana := models.User{ID: uuid.New(), Email: "ana@example.com", IsActive: true, AuthProvider: "jwt"}
		users.On("GetByProviderSubject", subject).Return(nil, gorm.ErrRecordNotFound)
		users.On("FindByEmailFold", "ana@example.com").Return(nil, nil).Once()
		users.On("Create", mock.Anything).Return(errors.New("duplicate key"))
		users.On("FindByEmailFold", "ana@example.com").Return([]models.User{ana}, nil).Once()
		users.On("Update", mock.MatchedBy(func(u *models.User) bool {
			return u.ID == ana.ID && u.AuthProvider == "oidc" && u.ProviderSubject != nil && *u.ProviderSubject == subject
		})).Return(nil).Once()

		result, err := signInWithOIDC(t, svc, ssoRepo, register, claims("ana@example.com"))

		require.NoError(t, err)
		assert.False(t, result.IsNewUser)
		users.AssertExpectations(t)
	})

	for name, noSubject := range map[string]jwt.MapClaims{
		"missing": {"email": "ana@example.com"},
		"empty":   {"email": "ana@example.com", "sub": ""},
	} {
		t.Run("sub "+name+" is refused before any lookup", func(t *testing.T) {
			svc, issuer, ssoRepo, users, _, _ := newTestSSOServiceWithIssuer()

			result, err := signInWithOIDC(t, svc, ssoRepo, register, noSubject)

			assert.Nil(t, result)
			assert.EqualError(t, err, "sub claim is required but not present in ID token")
			assert.Zero(t, issuer.calls)
			assert.Empty(t, users.Calls)
		})
	}

	// Calls that a case does not set up panic, so these also prove that a
	// refused sign-in creates and changes nothing.
	inactive := models.User{ID: uuid.New(), Email: "ana@example.com"}
	for _, tc := range []struct {
		name   string
		cfg    models.SSOConfig
		setUp  func(users *mocks.MockUserRepository)
		denied string
	}{
		{"outside the policy", models.SSOConfig{AllowedDomains: []string{"example.org"}},
			func(*mocks.MockUserRepository) {}, `email domain "example.com" is not allowed`},
		{"no account and auto-register off", models.SSOConfig{}, func(users *mocks.MockUserRepository) {
			users.On("GetByProviderSubject", subject).Return(nil, gorm.ErrRecordNotFound)
			users.On("FindByEmailFold", "ana@example.com").Return(nil, nil)
		}, "account not found and auto-registration is disabled"},
		{"inactive, found by subject", register, func(users *mocks.MockUserRepository) {
			users.On("GetByProviderSubject", subject).Return(&inactive, nil)
		}, "user account is disabled"},
		{"inactive, found by email", register, func(users *mocks.MockUserRepository) {
			users.On("GetByProviderSubject", subject).Return(nil, gorm.ErrRecordNotFound)
			users.On("FindByEmailFold", "ana@example.com").Return([]models.User{inactive}, nil)
		}, "user account is disabled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, issuer, ssoRepo, users, _, _ := newTestSSOServiceWithIssuer()
			tc.setUp(users)

			result, err := signInWithOIDC(t, svc, ssoRepo, tc.cfg, claims("ana@example.com"))

			assert.Nil(t, result)
			assertDenied(t, err, tc.denied)
			assert.Zero(t, issuer.calls)
			users.AssertExpectations(t)
		})
	}

	for name, setUp := range map[string]func(users *mocks.MockUserRepository){
		"lookup by subject": func(users *mocks.MockUserRepository) {
			users.On("GetByProviderSubject", subject).Return(nil, errDatabase)
		},
		"lookup by email": func(users *mocks.MockUserRepository) {
			users.On("GetByProviderSubject", subject).Return(nil, gorm.ErrRecordNotFound)
			users.On("FindByEmailFold", "ana@example.com").Return(nil, errDatabase)
		},
		"create": func(users *mocks.MockUserRepository) {
			users.On("GetByProviderSubject", subject).Return(nil, gorm.ErrRecordNotFound)
			users.On("FindByEmailFold", "ana@example.com").Return(nil, nil)
			users.On("Create", mock.Anything).Return(errDatabase)
		},
		"link": func(users *mocks.MockUserRepository) {
			users.On("GetByProviderSubject", subject).Return(nil, gorm.ErrRecordNotFound)
			users.On("FindByEmailFold", "ana@example.com").
				Return([]models.User{{ID: uuid.New(), Email: "ana@example.com", IsActive: true}}, nil)
			users.On("Update", mock.Anything).Return(errDatabase)
		},
	} {
		t.Run("database error: "+name, func(t *testing.T) {
			logged := captureLog(t)
			svc, issuer, ssoRepo, users, _, _ := newTestSSOServiceWithIssuer()
			setUp(users)

			result, err := signInWithOIDC(t, svc, ssoRepo, register, claims("ana@example.com"))

			assert.Nil(t, result)
			assert.EqualError(t, err, unavailable)
			assert.Contains(t, logged.String(), errDatabase.Error(), "the cause is in the log")
			assert.Zero(t, issuer.calls)
			users.AssertExpectations(t)
		})
	}

	// The sign-in fails, so no audit entry names the account that it created.
	for name, isNew := range map[string]bool{"existing account": false, "new account": true} {
		t.Run("no tokens: "+name, func(t *testing.T) {
			logged := captureLog(t)
			svc, issuer, ssoRepo, users, _, invites := newTestSSOServiceWithIssuer()
			issuer.err = errors.New("signing failed")
			id := uuid.New()
			if isNew {
				users.On("GetByProviderSubject", subject).Return(nil, gorm.ErrRecordNotFound)
				users.On("FindByEmailFold", "ana@example.com").Return(nil, nil)
				users.On("Create", mock.Anything).Run(func(args mock.Arguments) { id = args.Get(0).(*models.User).ID }).Return(nil).Once()
				invites.On("GetByEmail", "ana@example.com").Return(nil, nil)
			} else {
				users.On("GetByProviderSubject", subject).Return(&models.User{ID: id, Email: "ana@example.com", IsActive: true}, nil)
			}

			result, err := signInWithOIDC(t, svc, ssoRepo, register, claims("ana@example.com"))

			assert.Nil(t, result)
			assert.EqualError(t, err, unavailable)
			assert.Contains(t, logged.String(), "signing failed", "the cause is in the log")
			if isNew {
				assert.Contains(t, logged.String(), "created user "+id.String())
			} else {
				assert.NotContains(t, logged.String(), "created user")
			}
			users.AssertExpectations(t)
		})
	}
}
