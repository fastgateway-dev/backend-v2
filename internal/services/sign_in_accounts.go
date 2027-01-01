package services

import (
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/repository"
)

// SignInDeniedError means the person is known but may not sign in. Reason is
// shown to them.
type SignInDeniedError struct{ Reason string }

func (e *SignInDeniedError) Error() string { return e.Reason }

var (
	errNoAccount       = &SignInDeniedError{Reason: "account not found and auto-registration is disabled"}
	errAccountDisabled = &SignInDeniedError{Reason: "user account is disabled"}
	errSeveralAccounts = &SignInDeniedError{Reason: "several accounts use this email address; ask an owner to fix them"}
)

// checkSignInPolicy checks an email against the allowed domains and the
// allowed emails. When both are set, both must match; when neither is, every
// email passes.
func checkSignInPolicy(cfg *models.SSOConfig, email string) error {
	if len(cfg.AllowedDomains) > 0 && !inDomains(email, cfg.AllowedDomains) {
		return &SignInDeniedError{Reason: fmt.Sprintf("email domain %q is not allowed", emailDomain(email))}
	}
	if len(cfg.AllowedEmails) > 0 && !slices.ContainsFunc(cfg.AllowedEmails, func(allowed string) bool {
		return equalFoldASCII(email, allowed)
	}) {
		return &SignInDeniedError{Reason: fmt.Sprintf("email %q is not in the allowed list", email)}
	}
	return nil
}

// forceSSOActive reports whether Force SSO has an effect: it needs a sign-in
// method other than the password.
func forceSSOActive(cfg *models.SSOConfig) bool {
	return cfg.ForceSSO && (cfg.Enabled || cfg.JWTEnabled)
}

// mustEndForcedSessions reports whether a save must end the sessions of the
// users Force SSO covers: it became active, or its domains changed while it
// was. Otherwise their password sessions could renew themselves forever.
func mustEndForcedSessions(before, after *models.SSOConfig) bool {
	return forceSSOActive(after) &&
		(!forceSSOActive(before) || !slices.Equal(domainSet(before), domainSet(after)))
}

// domainSet returns the allowed domains with ASCII letters in lower case,
// sorted and without duplicates.
func domainSet(cfg *models.SSOConfig) []string {
	set := make([]string, len(cfg.AllowedDomains))
	for i, domain := range cfg.AllowedDomains {
		set[i] = lowerASCII(domain)
	}
	slices.Sort(set)
	return slices.Compact(set)
}

// inDomains reports whether an email is in one of the domains, ignoring ASCII
// case. The SQL that ends forced sessions follows the same rule.
func inDomains(email string, domains []string) bool {
	domain := emailDomain(email)
	return slices.ContainsFunc(domains, func(d string) bool { return equalFoldASCII(domain, d) })
}

// emailDomain returns what follows the last @, as the SQL that ends forced
// sessions does. A quoted address can have an @ before that one.
func emailDomain(email string) string {
	at := strings.LastIndex(email, "@")
	if at < 0 {
		return ""
	}
	return email[at+1:]
}

// equalFoldASCII compares two emails or domains, ignoring the case of ASCII
// letters only. Every other character must be identical. Unicode case folding,
// as in strings.EqualFold, also makes different characters equal, such as the
// Kelvin sign (U+212A) and "k", and that would let the owner of one address into
// the account of another.
func equalFoldASCII(a, b string) bool {
	return lowerASCII(a) == lowerASCII(b)
}

// lowerASCII puts ASCII letters in lower case and leaves every other byte alone.
func lowerASCII(s string) string {
	lower := []byte(s)
	for i, c := range lower {
		if 'A' <= c && c <= 'Z' {
			lower[i] = c + 'a' - 'A'
		}
	}
	return string(lower)
}

// SignInAccounts finds and creates the accounts of people who sign in with
// OIDC or a proxy's JWT. Both go through it, so one person never gets two
// accounts.
type SignInAccounts struct {
	users   repository.UserRepositoryInterface
	teams   repository.TeamRepositoryInterface
	invites repository.TeamEmailInviteRepositoryInterface
}

// NewSignInAccounts builds a SignInAccounts. It panics if a dependency is
// missing.
func NewSignInAccounts(users repository.UserRepositoryInterface, teams repository.TeamRepositoryInterface, invites repository.TeamEmailInviteRepositoryInterface) *SignInAccounts {
	var missing []string
	if users == nil {
		missing = append(missing, "UserRepo")
	}
	if teams == nil {
		missing = append(missing, "TeamRepo")
	}
	if invites == nil {
		missing = append(missing, "EmailInviteRepo")
	}
	if len(missing) > 0 {
		panic("services.NewSignInAccounts: missing required dependency: " + strings.Join(missing, ", "))
	}
	return &SignInAccounts{users: users, teams: teams, invites: invites}
}

// Find returns the account with an email, or nil when there is none. An exact
// match wins over one that differs by case. Several that differ by case are
// refused with a *SignInDeniedError, because any choice could be the wrong
// person. The account may be inactive; the caller must check.
func (a *SignInAccounts) Find(email string) (*models.User, error) {
	users, err := a.users.FindByEmailFold(email)
	if err != nil {
		return nil, fmt.Errorf("find the account by email: %w", err)
	}

	var matches []*models.User
	for i := range users {
		if users[i].Email == email {
			return &users[i], nil
		}
		if equalFoldASCII(users[i].Email, email) {
			matches = append(matches, &users[i])
		}
	}
	switch len(matches) {
	case 0:
		return nil, nil
	case 1:
		return matches[0], nil
	}

	ids := make([]uuid.UUID, len(matches))
	for i, user := range matches {
		ids[i] = user.ID
	}
	log.Printf("Sign-in refused: the emails of accounts %v differ only by case", ids)
	return nil, errSeveralAccounts
}

// Register creates an account with the role user and no password, and applies
// the pending team invites for its email. Call it only after Find found none.
// When another request created the account in the meantime, it returns that
// one, which may be inactive, with created false.
func (a *SignInAccounts) Register(email, authProvider string, subject *string) (user *models.User, created bool, err error) {
	user = &models.User{
		ID:              uuid.New(),
		Username:        generateUsernameFromEmail(email),
		Email:           email,
		Role:            models.UserRoleUser,
		IsActive:        true,
		AuthProvider:    authProvider,
		ProviderSubject: subject,
	}
	if createErr := a.users.Create(user); createErr != nil {
		existing, findErr := a.Find(email)
		if existing != nil {
			return existing, false, nil
		}
		return nil, false, fmt.Errorf("create the account: %w", errors.Join(createErr, findErr))
	}

	a.applyInvites(user)
	return user, true, nil
}

// applyInvites adds a new user to the teams that invited their email. A
// failure does not stop the sign-in: it is logged, and the invite stays for an
// owner to see.
func (a *SignInAccounts) applyInvites(user *models.User) {
	invites, err := a.invites.GetByEmail(user.Email)
	if err != nil {
		log.Printf("Failed to read the team invites of new user %s: %v", user.ID, err)
		return
	}
	// One team can have several invites that differ by case, but takes a member
	// only once.
	joined := map[uuid.UUID]bool{}
	for _, invite := range invites {
		if !equalFoldASCII(invite.Email, user.Email) {
			continue
		}
		if !joined[invite.TeamID] {
			if err := a.teams.AddMember(invite.TeamID, user.ID); err != nil {
				log.Printf("Failed to apply team invite %s to new user %s: %v", invite.ID, user.ID, err)
				continue
			}
			joined[invite.TeamID] = true
		}
		if err := a.invites.Delete(invite.ID); err != nil {
			log.Printf("Failed to delete team invite %s, already applied to new user %s: %v", invite.ID, user.ID, err)
		}
	}
}
