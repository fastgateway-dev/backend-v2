package services

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"unicode"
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

// JWTSettingsInput are all the settings of JWT sign-in. A nil field was not
// sent, and is refused: reading it as false or empty would turn JWT sign-in off
// or remove every provider.
type JWTSettingsInput struct {
	Enabled   *bool               `json:"enabled"`
	Providers *[]JWTProviderInput `json:"providers"`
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
	return policyView(models.SignInPolicy{
		AllowedDomains: cfg.AllowedDomains,
		AllowedEmails:  cfg.AllowedEmails,
		AutoRegister:   cfg.AutoRegister,
		ForceSSO:       cfg.ForceSSO,
	}, hasPasswordOwner), nil
}

// UpdatePolicy saves the sign-in policy and returns it as saved. Entries of the
// lists are trimmed, and blank ones are dropped. An empty list allows everyone;
// one with only blank entries is refused, and so is an entry that can match
// nobody. Errors name the entry, counted from 0: "allowedDomains[2] must be...".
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

	domains, err := allowlist("allowedDomains", *in.AllowedDomains, domainProblem)
	if err != nil {
		return nil, err
	}
	emails, err := allowlist("allowedEmails", *in.AllowedEmails, emailProblem)
	if err != nil {
		return nil, err
	}

	// This comes before the save, because afterwards it could only fail a
	// request whose policy is already in force.
	hasPasswordOwner, err := s.hasPasswordOwner()
	if err != nil {
		return nil, err
	}

	policy := models.SignInPolicy{
		AllowedDomains: domains,
		AllowedEmails:  emails,
		AutoRegister:   *in.AutoRegister,
		ForceSSO:       *in.ForceSSO,
	}
	if err := s.repo.UpdatePolicy(policy, mustEndForcedSessions); err != nil {
		return nil, fmt.Errorf("save the sign-in policy: %w", err)
	}
	return policyView(policy, hasPasswordOwner), nil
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
func (s *SignInSettingsService) UpdateJWT(in JWTSettingsInput) (*JWTSettings, error) {
	if in.Enabled == nil {
		return nil, invalidSetting("enabled is required")
	}
	if in.Providers == nil {
		return nil, invalidSetting("providers is required")
	}
	providers, err := validateJWTProviders(*in.Enabled, *in.Providers)
	if err != nil {
		return nil, err
	}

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
	if err := s.repo.UpdateJWT(*in.Enabled, rows, mustEndForcedSessions); err != nil {
		return nil, fmt.Errorf("save the JWT providers: %w", err)
	}
	return &JWTSettings{Enabled: *in.Enabled, Providers: providers}, nil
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

func policyView(p models.SignInPolicy, hasPasswordOwner bool) *SignInPolicyView {
	return &SignInPolicyView{
		// The columns can be NULL, and the lists are never null in JSON.
		AllowedDomains:   append([]string{}, p.AllowedDomains...),
		AllowedEmails:    append([]string{}, p.AllowedEmails...),
		AutoRegister:     p.AutoRegister,
		ForceSSO:         p.ForceSSO,
		HasPasswordOwner: hasPasswordOwner,
	}
}

// allowlist returns the entries without surrounding space, and without those
// that are blank. It is never nil. A list with only blank entries is refused:
// dropping them all would let everyone in. So is an entry with a hidden
// character, or one that problem has words for: it matches nobody, and Force SSO
// would then not cover the domain.
func allowlist(field string, list []string, problem func(entry string) string) ([]string, error) {
	kept := []string{}
	for i, entry := range list {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		name := fmt.Sprintf("%s[%d]", field, i)
		if err := checkVisible(name, entry); err != nil {
			return nil, err
		}
		if problem := problem(entry); problem != "" {
			return nil, invalidSetting("%s %s", name, problem)
		}
		kept = append(kept, entry)
	}
	if len(kept) == 0 && len(list) > 0 {
		return nil, invalidSetting("%s must not contain only blank entries", field)
	}
	return kept, nil
}

// domainProblem says what is wrong with an allowed domain, or returns "". The
// domain of an email must equal the entry, so "*.example.com" would match no
// subdomain.
func domainProblem(entry string) string {
	for label := range strings.SplitSeq(entry, ".") {
		if label == "" || strings.ContainsFunc(label, func(r rune) bool { return !isDomainChar(r) }) {
			return "must be a domain such as example.com"
		}
	}
	return ""
}

// isDomainChar reports whether r may be in a part of a domain name. Letters of
// every language are allowed, because an email can have them. So are the five
// punctuation marks that internationalised names may have (RFC 5892, CONTEXTO),
// such as the middle dot in "col·legi.cat".
func isDomainChar(r rune) bool {
	return r == '-' || r == '_' || unicode.IsLetter(r) || unicode.IsMark(r) || unicode.IsDigit(r) ||
		strings.ContainsRune("\u00b7\u0375\u05f3\u05f4\u30fb", r)
}

// emailProblem says what is wrong with an allowed email, or returns "". An
// address may have a *, but as an entry it is a pattern, which matches nobody.
func emailProblem(entry string) string {
	if !proxyjwt.IsPlainEmail(entry) || strings.Contains(entry, "*") || domainProblem(emailDomain(entry)) != "" {
		return "must be one plain email address"
	}
	return ""
}

// validateJWTProviders returns the providers as they will be stored.
func validateJWTProviders(enabled bool, list []JWTProviderInput) ([]JWTProviderInput, error) {
	if enabled && len(list) == 0 {
		return nil, invalidSetting("providers must have at least 1 entry when JWT sign-in is on")
	}
	if len(list) > maxJWTProviders {
		return nil, invalidSetting("providers can have at most %d entries", maxJWTProviders)
	}

	providers := make([]JWTProviderInput, len(list))
	usedBy := map[string]int{} // by issuer
	for i, p := range list {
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
		if err := checkText(prefix+field.name, value, field.maxLength); err != nil {
			return p, err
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

// checkText refuses a value that is too long for its column, or that
// checkVisible refuses. It counts characters, as Postgres does.
func checkText(field, value string, most int) error {
	if utf8.RuneCountInString(value) > most {
		return invalidSetting("%s can have at most %d characters", field, most)
	}
	return checkVisible(field, value)
}

// checkVisible refuses a value with characters nobody can see. Postgres can't
// store a NUL, and the values are written to logs.
func checkVisible(field, value string) error {
	if strings.ContainsFunc(value, proxyjwt.IsInvisible) {
		return invalidSetting("%s must not have control or invisible characters", field)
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
