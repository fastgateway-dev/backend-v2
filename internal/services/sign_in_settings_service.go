package services

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/proxyjwt"
	"github.com/fastgateway-dev/backend-v2/internal/repository"
)

// maxJWTProviders is also the highest position that the database accepts.
const maxJWTProviders = 10

// InvalidSettingError means that an owner sent a value that can't be saved.
// Reason is shown to them.
type InvalidSettingError struct{ Reason string }

func (e *InvalidSettingError) Error() string { return e.Reason }

func invalidSetting(format string, args ...any) error {
	return &InvalidSettingError{Reason: fmt.Sprintf(format, args...)}
}

// SignInPolicyInput is the whole sign-in policy. A nil field was not sent, and
// is refused: reading a missing allowlist as empty would let everyone in.
type SignInPolicyInput struct {
	AllowedDomains *[]string `json:"allowedDomains"`
	AllowedEmails  *[]string `json:"allowedEmails"`
	AutoRegister   *bool     `json:"autoRegister"`
	ForceSSO       *bool     `json:"forceSSO"`
}

// SignInPolicyView is the stored sign-in policy. HasPasswordOwner says whether
// an owner could still sign in if OIDC and the proxy failed.
type SignInPolicyView struct {
	AllowedDomains   []string `json:"allowedDomains"`
	AllowedEmails    []string `json:"allowedEmails"`
	AutoRegister     bool     `json:"autoRegister"`
	ForceSSO         bool     `json:"forceSSO"`
	HasPasswordOwner bool     `json:"hasPasswordOwner"`
}

// JWTProviderInput is one access proxy whose JWTs sign people in.
type JWTProviderInput struct {
	Label      string `json:"label"`
	Header     string `json:"header"`
	Issuer     string `json:"issuer"`
	Audience   string `json:"audience"`
	JWKSURL    string `json:"jwksUrl"`
	EmailClaim string `json:"emailClaim"`
}

// JWTSettings are the settings of JWT sign-in. The providers are tried in the
// order of the list.
type JWTSettings struct {
	Enabled   bool               `json:"enabled"`
	Providers []JWTProviderInput `json:"providers"`
}

// ProxyTokenProber tries out a provider on one request. *proxyjwt.Verifier
// satisfies it.
type ProxyTokenProber interface {
	Probe(ctx context.Context, h http.Header, p proxyjwt.Provider) proxyjwt.ProbeResult
}

// SignInSettingsService reads and saves the sign-in policy and the JWT
// providers. The OIDC settings are in SSOService. A wrong value gives an
// *InvalidSettingError; any other error is for the log only.
type SignInSettingsService struct {
	repo   repository.SSOConfigRepositoryInterface
	users  repository.UserRepositoryInterface
	prober ProxyTokenProber
}

// NewSignInSettingsService builds a SignInSettingsService. It panics if a
// dependency is missing.
func NewSignInSettingsService(repo repository.SSOConfigRepositoryInterface, users repository.UserRepositoryInterface, prober ProxyTokenProber) *SignInSettingsService {
	var missing []string
	if repo == nil {
		missing = append(missing, "SSOConfigRepo")
	}
	if users == nil {
		missing = append(missing, "UserRepo")
	}
	if prober == nil {
		missing = append(missing, "Prober")
	}
	if len(missing) > 0 {
		panic("services.NewSignInSettingsService: missing required dependency: " + strings.Join(missing, ", "))
	}
	return &SignInSettingsService{repo: repo, users: users, prober: prober}
}

// GetPolicy returns the sign-in policy.
func (s *SignInSettingsService) GetPolicy() (*SignInPolicyView, error) {
	hasPasswordOwner, err := s.hasPasswordOwner()
	if err != nil {
		return nil, err
	}
	cfg, err := readSignInSettings(s.repo)
	if err != nil {
		return nil, err
	}
	return policyView(cfg, hasPasswordOwner), nil
}

// UpdatePolicy saves the sign-in policy and returns it as saved. Entries of the
// lists are trimmed, and blank ones are dropped.
func (s *SignInSettingsService) UpdatePolicy(in SignInPolicyInput) (*SignInPolicyView, error) {
	switch {
	case in.AllowedDomains == nil:
		return nil, invalidSetting("allowedDomains is required")
	case in.AllowedEmails == nil:
		return nil, invalidSetting("allowedEmails is required")
	case in.AutoRegister == nil:
		return nil, invalidSetting("autoRegister is required")
	case in.ForceSSO == nil:
		return nil, invalidSetting("forceSSO is required")
	}

	// This comes before the save, because afterwards it could only fail a
	// request whose policy is already in force.
	hasPasswordOwner, err := s.hasPasswordOwner()
	if err != nil {
		return nil, err
	}

	before, err := readSignInSettings(s.repo)
	if err != nil {
		return nil, err
	}
	after := *before
	after.AllowedDomains = trimmedEntries(*in.AllowedDomains)
	after.AllowedEmails = trimmedEntries(*in.AllowedEmails)
	after.AutoRegister = *in.AutoRegister
	after.ForceSSO = *in.ForceSSO
	if err := s.repo.UpdatePolicy(models.SignInPolicy{
		AllowedDomains: after.AllowedDomains,
		AllowedEmails:  after.AllowedEmails,
		AutoRegister:   after.AutoRegister,
		ForceSSO:       after.ForceSSO,
	}, mustEndForcedSessions(before, &after)); err != nil {
		return nil, fmt.Errorf("save the sign-in policy: %w", err)
	}
	return policyView(&after, hasPasswordOwner), nil
}

func (s *SignInSettingsService) hasPasswordOwner() (bool, error) {
	count, err := s.users.CountPasswordOwners()
	if err != nil {
		return false, fmt.Errorf("count the owners with a password: %w", err)
	}
	return count > 0, nil
}

// GetJWT returns the settings of JWT sign-in.
func (s *SignInSettingsService) GetJWT() (*JWTSettings, error) {
	cfg, err := readSignInSettings(s.repo)
	if err != nil {
		return nil, err
	}
	stored, err := s.repo.ListJWTProviders()
	if err != nil {
		return nil, fmt.Errorf("read the JWT providers: %w", err)
	}
	providers := make([]JWTProviderInput, len(stored))
	for i, p := range stored {
		providers[i] = JWTProviderInput{
			Label:      p.Label,
			Header:     p.Header,
			Issuer:     p.Issuer,
			Audience:   p.Audience,
			JWKSURL:    p.JWKSURL,
			EmailClaim: p.EmailClaim,
		}
	}
	return &JWTSettings{Enabled: cfg.JWTEnabled, Providers: providers}, nil
}

// UpdateJWT turns JWT sign-in on or off, replaces the whole provider list, and
// returns both as saved. Values are trimmed and defaults filled in. Errors name
// the entry, counted from 0: "providers[2].issuer is required".
func (s *SignInSettingsService) UpdateJWT(in JWTSettings) (*JWTSettings, error) {
	providers, err := validateJWTProviders(in)
	if err != nil {
		return nil, err
	}

	before, err := readSignInSettings(s.repo)
	if err != nil {
		return nil, err
	}
	after := *before
	after.JWTEnabled = in.Enabled

	rows := make([]models.SignInJWTProvider, len(providers))
	for i, p := range providers {
		rows[i] = models.SignInJWTProvider{
			Label:      p.Label,
			Header:     p.Header,
			Issuer:     p.Issuer,
			Audience:   p.Audience,
			JWKSURL:    p.JWKSURL,
			EmailClaim: p.EmailClaim,
		}
	}
	if err := s.repo.UpdateJWT(after.JWTEnabled, rows, mustEndForcedSessions(before, &after)); err != nil {
		return nil, fmt.Errorf("save the JWT providers: %w", err)
	}
	return &JWTSettings{Enabled: after.JWTEnabled, Providers: providers}, nil
}

// TestJWT checks a provider, saved or not, against the JWT in h. It saves
// nothing. Errors name the fields as in UpdateJWT, without the entry.
func (s *SignInSettingsService) TestJWT(ctx context.Context, h http.Header, p JWTProviderInput) (*proxyjwt.ProbeResult, error) {
	p, err := validateJWTProvider(p, "", 1)
	if err != nil {
		return nil, err
	}
	result := s.prober.Probe(ctx, h, proxyjwt.Provider{
		Label:      p.Label,
		Header:     p.Header,
		Issuer:     p.Issuer,
		Audience:   p.Audience,
		JWKSURL:    p.JWKSURL,
		EmailClaim: p.EmailClaim,
	})
	return &result, nil
}

// readSignInSettings reads the row that OIDC, the policy and the JWT switch
// share. Migration 000017 inserts it, so a missing one is an error too.
func readSignInSettings(repo repository.SSOConfigRepositoryInterface) (*models.SSOConfig, error) {
	cfg, err := repo.Get()
	if err != nil {
		return nil, fmt.Errorf("read the sign-in settings: %w", err)
	}
	return cfg, nil
}

func policyView(cfg *models.SSOConfig, hasPasswordOwner bool) *SignInPolicyView {
	return &SignInPolicyView{
		// The columns can be NULL, and the lists are never null in JSON.
		AllowedDomains:   append([]string{}, cfg.AllowedDomains...),
		AllowedEmails:    append([]string{}, cfg.AllowedEmails...),
		AutoRegister:     cfg.AutoRegister,
		ForceSSO:         cfg.ForceSSO,
		HasPasswordOwner: hasPasswordOwner,
	}
}

// trimmedEntries returns the entries without surrounding space, and without
// those that are blank. It is never nil.
func trimmedEntries(list []string) []string {
	kept := []string{}
	for _, entry := range list {
		if entry = strings.TrimSpace(entry); entry != "" {
			kept = append(kept, entry)
		}
	}
	return kept
}

// validateJWTProviders returns the providers as they will be stored.
func validateJWTProviders(in JWTSettings) ([]JWTProviderInput, error) {
	if in.Enabled && len(in.Providers) == 0 {
		return nil, invalidSetting("providers must have at least 1 entry when JWT sign-in is on")
	}
	if len(in.Providers) > maxJWTProviders {
		return nil, invalidSetting("providers can have at most %d entries", maxJWTProviders)
	}

	providers := make([]JWTProviderInput, len(in.Providers))
	usedBy := map[string]int{} // by issuer
	for i, p := range in.Providers {
		p, err := validateJWTProvider(p, fmt.Sprintf("providers[%d].", i), i+1)
		if err != nil {
			return nil, err
		}
		if first, used := usedBy[p.Issuer]; used {
			return nil, invalidSetting("providers[%d].issuer is already used by providers[%d]", i, first)
		}
		usedBy[p.Issuer] = i
		providers[i] = p
	}
	return providers, nil
}

// validateJWTProvider returns the provider with its values trimmed and its
// defaults filled in. prefix goes before the field names in errors, and number
// into the default label. The lengths are those of the columns in migration
// 000055.
func validateJWTProvider(p JWTProviderInput, prefix string, number int) (JWTProviderInput, error) {
	for _, field := range []struct {
		name      string
		value     *string
		byDefault string // empty: the field is required
		maxLength int
	}{
		{"label", &p.Label, fmt.Sprintf("JWT %d", number), 64},
		{"header", &p.Header, "", 255},
		{"issuer", &p.Issuer, "", 500},
		{"audience", &p.Audience, "", 500},
		{"jwksUrl", &p.JWKSURL, "", 500},
		{"emailClaim", &p.EmailClaim, "email", 255},
	} {
		value := strings.TrimSpace(*field.value)
		if value == "" {
			value = field.byDefault
		}
		if value == "" {
			return p, invalidSetting("%s%s is required", prefix, field.name)
		}
		if err := checkLength(prefix+field.name, value, field.maxLength); err != nil {
			return p, err
		}
		// The values are written to logs.
		if strings.ContainsFunc(value, proxyjwt.IsInvisible) {
			return p, invalidSetting("%s%s must not have control or invisible characters", prefix, field.name)
		}
		*field.value = value
	}

	if problem := headerProblem(p.Header); problem != "" {
		return p, invalidSetting("%sheader %s", prefix, problem)
	}
	if problem := jwksURLProblem(p.JWKSURL); problem != "" {
		return p, invalidSetting("%sjwksUrl %s", prefix, problem)
	}
	return p, nil
}

// checkLength counts characters, as Postgres does.
func checkLength(field, value string, most int) error {
	if utf8.RuneCountInString(value) > most {
		return invalidSetting("%s can have at most %d characters", field, most)
	}
	return nil
}

// headerProblem says what is wrong with a header name, or returns "".
// FastGateway's own credentials are in Authorization and Cookie.
func headerProblem(name string) string {
	if strings.ContainsFunc(name, func(r rune) bool { return !isTokenChar(r) }) {
		return "is not a valid header name"
	}
	if strings.EqualFold(name, "Authorization") || strings.EqualFold(name, "Cookie") {
		return "can't be Authorization or Cookie"
	}
	return ""
}

// isTokenChar reports whether r may be in a header name (RFC 9110, token).
func isTokenChar(r rune) bool {
	return 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9' ||
		strings.ContainsRune("!#$%&'*+-.^_`|~", r)
}

// jwksURLProblem says what is wrong with a JWKS URL, or returns "". It never
// repeats the URL, which could hold a password.
func jwksURLProblem(raw string) string {
	u, err := url.Parse(raw)
	switch {
	case err != nil || u.Scheme != "https" || u.Hostname() == "":
		return "must be an https URL with a host"
	case u.User != nil:
		return "must not have a user name or password"
	case strings.Contains(raw, "#"):
		return "must not have a fragment"
	}
	return ""
}
