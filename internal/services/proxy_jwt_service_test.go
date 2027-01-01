package services_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/fastgateway-dev/backend-v2/internal/mocks"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/proxyjwt"
	"github.com/fastgateway-dev/backend-v2/internal/services"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// proxySignIn is a ProxyJWTService with real parts. Only the repositories and
// the verifier are mocks, and they panic on a call that a test does not set up,
// so a test without one also proves that nothing else is read or written.
type proxySignIn struct {
	service  *services.ProxyJWTService
	settings *mocks.MockSSOConfigRepository
	verifier *mocks.MockProxyTokenVerifier
	users    *mocks.MockUserRepository
	teams    *mocks.MockTeamRepository
	invites  *mocks.MockTeamEmailInviteRepository
	issuer   *countingProxyIssuer
}

// countingProxyIssuer counts the sessions that AuthService issues, or fails.
type countingProxyIssuer struct {
	auth  *services.AuthService
	calls int
	err   error
}

func (i *countingProxyIssuer) IssueProxyJWTTokens(user *models.User) (*services.LoginResponse, error) {
	i.calls++
	if i.err != nil {
		return nil, i.err
	}
	return i.auth.IssueProxyJWTTokens(user)
}

func newProxySignIn(t *testing.T) *proxySignIn {
	t.Helper()
	s := &proxySignIn{issuer: &countingProxyIssuer{auth: newProxySession(t).auth}}
	authenticator, settings, verifier := newTestProxyAuthenticator(t)
	accounts, users, teams, invites := newTestSignInAccounts(t)
	s.settings, s.verifier, s.users, s.teams, s.invites = settings, verifier, users, teams, invites
	s.service = services.NewProxyJWTService(authenticator, accounts, s.issuer)
	return s
}

func TestNewProxyJWTService_RequiresEveryDependency(t *testing.T) {
	authenticator, _, _ := newTestProxyAuthenticator(t)
	accounts, issuer := unusedSignInAccounts(), &countingProxyIssuer{}
	const message = "services.NewProxyJWTService: missing required dependency: "
	assert.PanicsWithValue(t, message+"Authenticator", func() { services.NewProxyJWTService(nil, accounts, issuer) })
	assert.PanicsWithValue(t, message+"Accounts", func() { services.NewProxyJWTService(authenticator, nil, issuer) })
	assert.PanicsWithValue(t, message+"Tokens", func() { services.NewProxyJWTService(authenticator, accounts, nil) })
}

func TestProxyJWTService_SignIn_ExistingAccount(t *testing.T) {
	subject := "subject-1"
	for _, tc := range []struct {
		name    string
		email   string // in the JWT
		account models.User
	}{
		{"a local account", "ana@example.com", models.User{Email: "ana@example.com", AuthProvider: "local"}},
		{"the email in another case", "Ana@Example.com", models.User{Email: "ana@example.com", AuthProvider: "jwt"}},
		{"an account linked to OIDC", "ana@example.com", models.User{Email: "ana@example.com", AuthProvider: "oidc", ProviderSubject: &subject}},
		{"an owner", "ana@example.com", models.User{Email: "ana@example.com", AuthProvider: "local", Role: models.UserRoleOwner}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.account.ID, tc.account.IsActive = uuid.New(), true
			logged := captureLog(t)
			s := newProxySignIn(t)
			signedInAs(s.settings, s.verifier, models.SSOConfig{AutoRegister: true}, tc.email)
			s.users.On("FindByEmailFold", tc.email).Return([]models.User{tc.account}, nil)

			got, err := s.service.SignIn(context.Background(), nil)

			require.NoError(t, err)
			assert.Equal(t, &tc.account, got.Login.User, "nothing on the account changes")
			assert.Equal(t, "Teleport", got.Provider)
			assert.False(t, got.Created)
			assert.Equal(t, "refresh-jwt", tokenType(t, got.Login.RefreshToken))
			assert.Equal(t, "access", tokenType(t, got.Login.AccessToken))
			assert.Empty(t, logged.String())
		})
	}
}

func TestProxyJWTService_SignIn_NewAccount(t *testing.T) {
	s := newProxySignIn(t)
	team, invite := uuid.New(), uuid.New()
	signedInAs(s.settings, s.verifier, models.SSOConfig{AutoRegister: true}, "ana@example.com")
	s.users.On("FindByEmailFold", "ana@example.com").Return(nil, nil)
	s.users.On("Create", mock.MatchedBy(func(u *models.User) bool {
		return u.Email == "ana@example.com" && u.AuthProvider == "jwt" && u.Role == models.UserRoleUser &&
			u.IsActive && u.PasswordHash == nil && u.ProviderSubject == nil
	})).Return(nil).Once()
	s.invites.On("GetByEmail", "ana@example.com").
		Return([]models.TeamEmailInvite{{ID: invite, TeamID: team, Email: "Ana@example.com"}}, nil)
	s.teams.On("AddMember", team, mock.Anything).Return(nil).Once()
	s.invites.On("Delete", invite).Return(nil).Once()

	got, err := s.service.SignIn(context.Background(), nil)

	require.NoError(t, err)
	assert.True(t, got.Created)
	assert.Equal(t, "Teleport", got.Provider)
	assert.Equal(t, "ana@example.com", got.Login.User.Email)
	assert.Equal(t, "refresh-jwt", tokenType(t, got.Login.RefreshToken))
}

// createdMeanwhile sets up a request that loses the race to create an account.
func createdMeanwhile(s *proxySignIn, winner models.User) {
	s.users.On("FindByEmailFold", "ana@example.com").Return(nil, nil).Once()
	s.users.On("Create", mock.Anything).Return(errors.New("duplicate key")).Once()
	s.users.On("FindByEmailFold", "ana@example.com").Return([]models.User{winner}, nil).Once()
}

func TestProxyJWTService_SignIn_AccountCreatedMeanwhile(t *testing.T) {
	s := newProxySignIn(t)
	winner := models.User{ID: uuid.New(), Email: "ana@example.com", IsActive: true, AuthProvider: "oidc"}
	signedInAs(s.settings, s.verifier, models.SSOConfig{AutoRegister: true}, "ana@example.com")
	createdMeanwhile(s, winner)

	got, err := s.service.SignIn(context.Background(), nil)

	require.NoError(t, err)
	assert.Equal(t, &winner, got.Login.User)
	assert.False(t, got.Created)
}

func TestProxyJWTService_SignIn_Denied(t *testing.T) {
	register := models.SSOConfig{AutoRegister: true}
	inactive := models.User{ID: uuid.New(), Email: "ana@example.com"}
	for _, tc := range []struct {
		name   string
		policy models.SSOConfig
		setUp  func(*proxySignIn)
		reason string
	}{
		{"outside the policy", models.SSOConfig{AutoRegister: true, AllowedDomains: []string{"example.org"}},
			func(*proxySignIn) {}, `email domain "example.com" is not allowed`},
		{"no account and auto-register off", models.SSOConfig{}, func(s *proxySignIn) {
			s.users.On("FindByEmailFold", "ana@example.com").Return(nil, nil)
		}, "account not found and auto-registration is disabled"},
		{"deactivated", register, func(s *proxySignIn) {
			s.users.On("FindByEmailFold", "ana@example.com").Return([]models.User{inactive}, nil)
		}, "user account is disabled"},
		{"deactivated and created meanwhile", register, func(s *proxySignIn) {
			createdMeanwhile(s, inactive)
		}, "user account is disabled"},
		{"several accounts", register, func(s *proxySignIn) {
			s.users.On("FindByEmailFold", "ana@example.com").Return([]models.User{
				{ID: uuid.New(), Email: "Ana@example.com", IsActive: true},
				{ID: uuid.New(), Email: "ANA@example.com", IsActive: true},
			}, nil)
		}, "several accounts use this email address; ask an owner to fix them"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logged := captureLog(t)
			s := newProxySignIn(t)
			signedInAs(s.settings, s.verifier, tc.policy, "ana@example.com")
			tc.setUp(s)

			got, err := s.service.SignIn(context.Background(), nil)

			assert.Nil(t, got)
			var denied *services.SignInDeniedError
			require.ErrorAs(t, err, &denied)
			assert.Equal(t, tc.reason, denied.Reason)
			assert.Zero(t, s.issuer.calls, "no token is issued")
			assert.Contains(t, logged.String(), `Refused a proxy JWT sign-in: Teleport: "ana@example.com": `+tc.reason)
		})
	}
}

func TestProxyJWTService_SignIn_Unavailable(t *testing.T) {
	signedIn := func(setUp func(*proxySignIn)) func(*proxySignIn) {
		return func(s *proxySignIn) {
			signedInAs(s.settings, s.verifier, models.SSOConfig{AutoRegister: true}, "ana@example.com")
			setUp(s)
		}
	}
	for _, tc := range []struct {
		name  string
		setUp func(*proxySignIn)
		cause error
	}{
		{"settings", func(s *proxySignIn) { s.settings.On("Get").Return(nil, errDatabase) }, errDatabase},
		{"keys", func(s *proxySignIn) {
			s.settings.On("Get").Return(&models.SSOConfig{JWTEnabled: true}, nil)
			s.settings.On("ListJWTProviders").Return(nil, nil)
			s.verifier.On("Verify", mock.Anything, mock.Anything, mock.Anything).Return(nil, proxyjwt.ErrKeysUnavailable)
		}, proxyjwt.ErrKeysUnavailable},
		// Create is not set up: a failed lookup must never create an account.
		{"account lookup", signedIn(func(s *proxySignIn) {
			s.users.On("FindByEmailFold", "ana@example.com").Return(nil, errDatabase)
		}), errDatabase},
		{"account creation", signedIn(func(s *proxySignIn) {
			s.users.On("FindByEmailFold", "ana@example.com").Return(nil, nil)
			s.users.On("Create", mock.Anything).Return(errDatabase)
		}), errDatabase},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logged := captureLog(t)
			s := newProxySignIn(t)
			tc.setUp(s)

			got, err := s.service.SignIn(context.Background(), nil)

			assert.Nil(t, got)
			assert.ErrorIs(t, err, tc.cause)
			assert.NotErrorIs(t, err, proxyjwt.ErrNoValidToken)
			var denied *services.SignInDeniedError
			assert.False(t, errors.As(err, &denied), "says nothing about the person")
			assert.Zero(t, s.issuer.calls)
			assert.Empty(t, logged.String(), "it is not a refusal; the handler logs the cause")
		})
	}

	t.Run("tokens", func(t *testing.T) {
		logged := captureLog(t)
		s := newProxySignIn(t)
		s.issuer.err = errors.New("signing failed")
		signedInAs(s.settings, s.verifier, models.SSOConfig{}, "ana@example.com")
		s.users.On("FindByEmailFold", "ana@example.com").
			Return([]models.User{{ID: uuid.New(), Email: "ana@example.com", IsActive: true}}, nil)

		got, err := s.service.SignIn(context.Background(), nil)

		assert.Nil(t, got)
		assert.ErrorIs(t, err, s.issuer.err)
		assert.Empty(t, logged.String(), "the handler logs the cause")
	})

	// The sign-in fails, so no audit entry names the account that it created.
	t.Run("tokens of a new account", func(t *testing.T) {
		logged := captureLog(t)
		s := newProxySignIn(t)
		s.issuer.err = errors.New("signing failed")
		signedInAs(s.settings, s.verifier, models.SSOConfig{AutoRegister: true}, "ana@example.com")
		s.users.On("FindByEmailFold", "ana@example.com").Return(nil, nil)
		var id uuid.UUID
		s.users.On("Create", mock.Anything).Run(func(args mock.Arguments) { id = args.Get(0).(*models.User).ID }).Return(nil)
		s.invites.On("GetByEmail", "ana@example.com").Return(nil, nil)

		_, err := s.service.SignIn(context.Background(), nil)

		assert.ErrorIs(t, err, s.issuer.err)
		assert.Contains(t, logged.String(), "created user "+id.String())
	})
}

func TestProxyJWTService_SignIn_NoValidToken(t *testing.T) {
	verifyFails := func(err error) func(*proxySignIn) {
		return func(s *proxySignIn) {
			s.settings.On("Get").Return(&models.SSOConfig{JWTEnabled: true}, nil)
			s.settings.On("ListJWTProviders").Return(nil, nil)
			s.verifier.On("Verify", mock.Anything, mock.Anything, mock.Anything).Return(nil, err)
		}
	}
	for _, tc := range []struct {
		name  string
		setUp func(*proxySignIn)
		log   string // empty: nothing is logged
	}{
		{"a token that fails a check", verifyFails(fmt.Errorf("%w: Teleport: expired", proxyjwt.ErrNoValidToken)), "Teleport: expired"},
		{"no provider's header", verifyFails(fmt.Errorf("%w: Teleport: no_header", proxyjwt.ErrNoToken)), ""},
		{"JWT turned off", func(s *proxySignIn) { s.settings.On("Get").Return(&models.SSOConfig{Enabled: true}, nil) }, ""},
		{"no settings", func(s *proxySignIn) { s.settings.On("Get").Return(nil, gorm.ErrRecordNotFound) }, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logged := captureLog(t)
			s := newProxySignIn(t)
			tc.setUp(s)

			got, err := s.service.SignIn(context.Background(), nil)

			assert.Nil(t, got)
			assert.ErrorIs(t, err, proxyjwt.ErrNoValidToken)
			if tc.log == "" {
				assert.Empty(t, logged.String())
				return
			}
			assert.Contains(t, logged.String(), "Refused a proxy JWT sign-in")
			assert.Contains(t, logged.String(), tc.log)
		})
	}
}

// The email comes from a token, so it must not be able to add a log line.
func TestProxyJWTService_SignIn_LogIsOneLine(t *testing.T) {
	logged := captureLog(t)
	s := newProxySignIn(t)
	email := "ana\r\n2027/01/01 forged\u2028line@example.com"
	signedInAs(s.settings, s.verifier, models.SSOConfig{}, email)
	s.users.On("FindByEmailFold", email).Return(nil, nil)

	_, err := s.service.SignIn(context.Background(), nil)

	assertDenied(t, err, "account not found and auto-registration is disabled")
	assert.Equal(t, 1, strings.Count(logged.String(), "\n"), logged.String())
	assert.NotContains(t, logged.String(), "\r")
	assert.NotContains(t, logged.String(), "\u2028")
}

func TestProxyJWTService_SignIn_PassesTheRequestOn(t *testing.T) {
	s := newProxySignIn(t)
	ctx := context.WithValue(context.Background(), contextKey{}, "request")
	h := http.Header{"Teleport-Jwt-Assertion": {"token"}}
	s.settings.On("Get").Return(&models.SSOConfig{JWTEnabled: true}, nil)
	s.settings.On("ListJWTProviders").Return(nil, nil)
	s.verifier.On("Verify", ctx, h, mock.Anything).Return(nil, proxyjwt.ErrNoToken).Once()

	_, err := s.service.SignIn(ctx, h)

	assert.ErrorIs(t, err, proxyjwt.ErrNoToken)
}
