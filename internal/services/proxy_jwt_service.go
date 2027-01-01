package services

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strings"

	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/proxyjwt"
)

// ProxyTokenIssuer makes the tokens of a session that started with a proxy JWT.
// *AuthService satisfies it.
type ProxyTokenIssuer interface {
	IssueProxyJWTTokens(user *models.User) (*LoginResponse, error)
}

// ProxySignIn is a successful sign-in with a proxy JWT.
type ProxySignIn struct {
	Login    *LoginResponse
	Provider string // the label of the provider whose JWT it was
	Created  bool   // the account is new
}

// ProxyJWTService signs people in with the JWT that an access proxy adds to
// their requests.
type ProxyJWTService struct {
	auth     *ProxyJWTAuthenticator
	accounts *SignInAccounts
	tokens   ProxyTokenIssuer
}

// NewProxyJWTService builds a ProxyJWTService. It panics if a dependency is
// missing.
func NewProxyJWTService(auth *ProxyJWTAuthenticator, accounts *SignInAccounts, tokens ProxyTokenIssuer) *ProxyJWTService {
	var missing []string
	if auth == nil {
		missing = append(missing, "Authenticator")
	}
	if accounts == nil {
		missing = append(missing, "Accounts")
	}
	if tokens == nil {
		missing = append(missing, "Tokens")
	}
	if len(missing) > 0 {
		panic("services.NewProxyJWTService: missing required dependency: " + strings.Join(missing, ", "))
	}
	return &ProxyJWTService{auth: auth, accounts: accounts, tokens: tokens}
}

// SignIn starts a session for the person that the proxy JWT in h names. It
// creates their account when there is none and the policy allows it, and never
// changes an existing one. The error is proxyjwt.ErrNoValidToken when there is
// no valid JWT or JWT sign-in is off, and a *SignInDeniedError when the person
// may not sign in. Any other error means that it could not be checked, and is
// for the log only.
func (s *ProxyJWTService) SignIn(ctx context.Context, h http.Header) (*ProxySignIn, error) {
	identity, cfg, err := s.auth.Identify(ctx, h)
	if err != nil {
		logProxyRefusal(err)
		return nil, err
	}

	user, created, err := s.findOrRegister(cfg, identity.Email)
	if err != nil {
		var denied *SignInDeniedError
		if errors.As(err, &denied) {
			// %q, because the email comes from the token.
			log.Printf("Refused a proxy JWT sign-in: %s: %q: %v", identity.Provider, identity.Email, denied)
		}
		return nil, err
	}

	login, err := s.tokens.IssueProxyJWTTokens(user)
	if err != nil {
		if created {
			// A failed sign-in has no audit entry, so this is the only trace of
			// the new account.
			log.Printf("A proxy JWT sign-in created user %s, but then failed", user.ID)
		}
		return nil, err
	}
	return &ProxySignIn{Login: login, Provider: identity.Provider, Created: created}, nil
}

// findOrRegister returns the active account with this email, and whether it is
// new. Only a lookup that worked and found nothing leads to a new account.
func (s *ProxyJWTService) findOrRegister(cfg *models.SSOConfig, email string) (user *models.User, created bool, err error) {
	user, err = s.accounts.Find(email)
	if err != nil {
		return nil, false, err
	}
	if user == nil {
		if !cfg.AutoRegister {
			return nil, false, errNoAccount
		}
		user, created, err = s.accounts.Register(email, "jwt", nil)
		if err != nil {
			return nil, false, err
		}
	}
	// Register can also return an account that someone else made meanwhile.
	if !user.IsActive {
		return nil, false, errAccountDisabled
	}
	return user, created, nil
}

// logProxyRefusal logs why Identify refused a JWT. A request that has none, or
// that arrives while JWT sign-in is off, is a plain visit and would only fill
// the log. Errors that are not refusals are left to the caller. The text of a
// refusal names the provider, and has nothing from the token except for an email
// that is quoted.
func logProxyRefusal(err error) {
	if errors.Is(err, proxyjwt.ErrNoToken) || errors.Is(err, errProxyJWTOff) {
		return
	}
	var denied *SignInDeniedError
	if errors.Is(err, proxyjwt.ErrNoValidToken) || errors.As(err, &denied) {
		log.Printf("Refused a proxy JWT sign-in: %v", err)
	}
}
