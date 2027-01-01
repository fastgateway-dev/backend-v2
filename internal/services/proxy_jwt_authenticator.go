package services

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"gorm.io/gorm"

	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/proxyjwt"
	"github.com/fastgateway-dev/backend-v2/internal/repository"
)

// errAnotherPerson means the request has a valid proxy JWT, but not for the
// person whose session it is.
var errAnotherPerson = errors.New("the proxy's token names another person")

// errProxyJWTOff is the proxyjwt.ErrNoValidToken of every request while JWT
// sign-in is off.
var errProxyJWTOff = fmt.Errorf("%w: JWT sign-in is off", proxyjwt.ErrNoValidToken)

// ProxyTokenVerifier finds the person that a proxy's JWT names.
// *proxyjwt.Verifier satisfies it.
type ProxyTokenVerifier interface {
	Verify(ctx context.Context, h http.Header, ps []proxyjwt.Provider) (*proxyjwt.Identity, error)
}

// ProxyJWTAuthenticator checks the proxy JWT on a request against the stored
// sign-in settings. It does not look at accounts.
type ProxyJWTAuthenticator struct {
	repo     repository.SSOConfigRepositoryInterface
	verifier ProxyTokenVerifier
}

// NewProxyJWTAuthenticator builds a ProxyJWTAuthenticator. It panics if a
// dependency is missing.
func NewProxyJWTAuthenticator(repo repository.SSOConfigRepositoryInterface, v ProxyTokenVerifier) *ProxyJWTAuthenticator {
	var missing []string
	if repo == nil {
		missing = append(missing, "SSOConfigRepo")
	}
	if v == nil {
		missing = append(missing, "Verifier")
	}
	if len(missing) > 0 {
		panic("services.NewProxyJWTAuthenticator: missing required dependency: " + strings.Join(missing, ", "))
	}
	return &ProxyJWTAuthenticator{repo: repo, verifier: v}
}

// Identify returns the person the request's proxy JWT names, who passed the
// sign-in policy, and the settings it used. The error is
// proxyjwt.ErrNoValidToken when there is no valid JWT or JWT sign-in is off. It
// wraps a *SignInDeniedError when the policy refuses the person; its text then
// also names the provider and the email, for the log. Any other error means
// that it could not be checked, and says nothing about the person.
func (a *ProxyJWTAuthenticator) Identify(ctx context.Context, h http.Header) (*proxyjwt.Identity, *models.SSOConfig, error) {
	cfg, err := a.repo.Get()
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil, fmt.Errorf("read the sign-in settings: %w", err)
	}
	if err != nil || !cfg.JWTEnabled {
		return nil, nil, errProxyJWTOff
	}

	stored, err := a.repo.ListJWTProviders()
	if err != nil {
		return nil, nil, fmt.Errorf("read the JWT providers: %w", err)
	}
	identity, err := a.verifier.Verify(ctx, h, proxyProviders(stored))
	if err != nil {
		return nil, nil, err
	}
	if err := checkSignInPolicy(cfg, identity.Email); err != nil {
		// %q, because the email comes from the token.
		return nil, nil, fmt.Errorf("%s: %q: %w", identity.Provider, identity.Email, err)
	}
	return identity, cfg, nil
}

// CheckSession checks that the request's proxy JWT still lets in the person
// with this email. Its errors are those of Identify, and errAnotherPerson.
func (a *ProxyJWTAuthenticator) CheckSession(ctx context.Context, h http.Header, email string) error {
	identity, _, err := a.Identify(ctx, h)
	if err != nil {
		return err
	}
	if !equalFoldASCII(identity.Email, email) {
		return errAnotherPerson
	}
	return nil
}

// proxyProviders returns the stored providers in the form the verifier takes,
// in the same order.
func proxyProviders(stored []models.SignInJWTProvider) []proxyjwt.Provider {
	providers := make([]proxyjwt.Provider, len(stored))
	for i, p := range stored {
		providers[i] = proxyjwt.Provider{
			Label:      p.Label,
			Header:     p.Header,
			Issuer:     p.Issuer,
			Audience:   p.Audience,
			JWKSURL:    p.JWKSURL,
			EmailClaim: p.EmailClaim,
		}
	}
	return providers
}
