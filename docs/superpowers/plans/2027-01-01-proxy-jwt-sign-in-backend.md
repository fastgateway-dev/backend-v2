# Sign-in with a proxy JWT (backend) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Let FastGateway sign people in with the JWT an access proxy such as Teleport adds to each request, and recheck it on every refresh.

**Architecture:** A new package, `internal/proxyjwt`, verifies tokens and knows nothing about users or the database. `ProxyJWTAuthenticator` in `internal/services` joins it to the stored settings and the allowlist; `AuthService` uses that for refreshes and `ProxyJWTService` for sign-in. Account lookup and creation move out of `SSOService` into `SignInAccounts`, which OIDC and JWT share.

**Tech Stack:** Go, gin, gorm (Postgres), golang-migrate, `go-oidc` v3.17.0, `go-jose` v4.1.4 (becomes a direct dependency), mockery v3.

**Spec:** `docs/superpowers/specs/2027-01-01-proxy-jwt-sign-in-design.md`. The frontend plan is `2027-01-01-proxy-jwt-sign-in-frontend.md`.

**Pull requests:**

| PR | Branch, from `main` | Tasks |
| --- | --- | --- |
| A | `fix/oidc-email-verified` | 2 |
| B | `feat/proxy-jwt-sign-in` (exists, holds the spec) | 3–10 |
| C | `feat/system-audit-log`, after B | 11 |

Task 1 has no code. It gates release 0.7.0.

## Global Constraints

- Algorithms: RS256/384/512, PS256/384/512, ES256/384/512, EdDSA. Never HMAC or `none`.
- JWKS fetch: https only, redirects too; 5-second timeout; at most 1 MiB; an unknown key ID causes at most one fetch per 30 seconds per URL.
- Providers: 1 to 10 when JWT is on; `issuer` used once; `Authorization` and `Cookie` refused as headers; `emailClaim` defaults to `email`, `label` to `JWT N`.
- Domains and emails combine with AND. Owners are always exempt from Force SSO.
- Status: no usable JWT 401, refused by policy or account 403, keys or database unavailable 503.
- Never log, audit or return a token or the client secret.
- Every new constructor panics on a missing dependency, like `NewAuthService`. No nil guards (`TestNoWiringNilGuardsRemain`).
- Examples and docs use `example.com` names only.
- Each commit ends with `Co-Authored-By: Claude Opus 5.6 <noreply@anthropic.com>`. Push, open PRs and merge only when the owner asks.
- Each branch passes `fastgateway-backend-verify` before it is done. Changed interfaces need `make mocks`; changed `docs/openapi/` needs `make openapi`.
- Repository tests need Postgres and are skipped without `INTEGRATION_DB_URL`. Run them against your own container, never another one that is running:

```bash
docker run -d --name fg-proxyjwt-pg -p 127.0.0.1:55432:5432 -e POSTGRES_USER=fastgateway -e POSTGRES_PASSWORD=fastgateway -e POSTGRES_DB=fastgateway postgres:17
```

Migrate it with `cmd/migrate`, then set `INTEGRATION_DB_URL=postgres://fastgateway:fastgateway@localhost:55432/fastgateway?sslmode=disable`. Remove it at the end.

## Review Focus

1. **The database fails for a moment during a refresh.** Today a failed user lookup answers 401 and clears the cookie. Expect 503 and the cookie kept, for every kind of session. Task 7.
2. **Two tabs open at once for a brand-new person.** Both try to create the account and one hits the unique index. Expect both signed in to one account. Task 6.
3. **A policy save that leaves out `allowedDomains`.** Expect 400. Reading it as empty would let everyone in. Task 9.
4. **The proxy sends `Ana@Example.com`, while the account or team invite says `ana@example.com`.** Expect the same account, the invite applied, and the next refresh to work. Tasks 5, 6 and 7.
5. **Many forged tokens with random key IDs while the JWKS host hangs.** Expect one fetch, and tokens signed by cached keys to pass without waiting for it. Task 3.

---

### Task 1: Browser check of the sign-in already on main

**Files:** none. Record the results in the PR or release notes.

- [ ] **Step 1: Start the stack** from `origin/main` of both repos: your own Postgres, migrations and seed, the backend on 8081, and the frontend with `npm ci && npx next build && npx next start` and `BACKEND_URL=http://localhost:8081`.
- [ ] **Step 2: Check in a browser** with the seeded test user:
  - Password login opens `/projects`. `localStorage` has no token, and `fg_refresh` is HttpOnly with path `/api/v1/auth`.
  - A reload stays signed in.
  - A password change keeps this browser signed in and signs out a second one.
  - Sign Out goes to `/login`, and a reload stays there.
- [ ] **Step 3: Check OIDC** only if a local identity provider can be used with the https base URL it needs. Otherwise report it as not tested.
- [ ] **Step 4: Report** each result to the owner. A failure blocks 0.7.0 and gets its own fix.

### Task 2: Refuse unverified OIDC emails (PR A)

**Files:**
- Modify: `internal/services/sso_service.go` (`HandleCallback`)
- Create: `internal/services/sso_email_verified_test.go`

**Interfaces:**
- Produces: `func emailExplicitlyUnverified(claim any) bool`

- [ ] **Step 1: Write failing tests.**
  - `TestEmailExplicitlyUnverified`: `false`, `"false"` and `"False"` give true; `true`, `"true"`, `nil` and `0` give false.
  - `TestHandleCallback_EmailVerified`, against an `httptest` identity provider that serves discovery, `/token` and `/jwks` and signs a real RS256 ID token: `false` gives the error `the identity provider has not verified this email address` with no user lookup; `true` and a missing claim return tokens.
- [ ] **Step 2: Run** `go test ./internal/services/ -run 'EmailExplicitlyUnverified|HandleCallback_EmailVerified' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement.** Add `EmailVerified any` with tag `json:"email_verified"` to the claims struct. Check it right after the empty-email check.
- [ ] **Step 4: Run** Step 2 again, then the full gate. Expected: PASS.
- [ ] **Step 5: Commit:** `fix(sso): refuse an OIDC sign-in whose email is not verified`

### Task 3: JWKS key set

**Files:**
- Create: `internal/proxyjwt/keyset.go`, `internal/proxyjwt/keyset_test.go`, `internal/proxyjwt/testserver_test.go`
- Modify: `go.mod`

**Interfaces:**
- Produces:

```go
var ErrKeysUnavailable = errors.New("signing keys are unavailable")

type keySet struct{ /* url, client, now func() time.Time, keys, lastAttempt, lastErr */ }
func newKeySet(url string, client *http.Client, now func() time.Time) *keySet
func (k *keySet) VerifySignature(ctx context.Context, raw string) ([]byte, error) // oidc.KeySet
func newHTTPClient() *http.Client                     // timeout and https-only redirects
func fetchKeys(ctx context.Context, client *http.Client, url string) ([]jose.JSONWebKey, error) // *fetchError
type fetchError struct{ Kind string; Err error }      // Kind: unreachable, bad_status, bad_format, no_keys
```

- [ ] **Step 1: Write the test server helper:** an `httptest.NewTLSServer` that serves a key list the test can change, counts requests, can fail or hang, and signs tokens with RS256, ES256, EdDSA or HS256.
- [ ] **Step 2: Write failing tests,** with a fake clock:
  - A token signed by a served key passes, with and without a `kid`.
  - After a rotation, the new key passes once 30 seconds have gone by since the last fetch.
  - 50 tokens with random `kid`s, sent concurrently within 30 seconds, cause exactly one fetch.
  - While a fetch hangs, a token signed by a cached key passes without waiting.
  - Server down: a cached key passes; an unknown key gives `ErrKeysUnavailable`; no second fetch inside 30 seconds.
  - Server up, unknown key: an error that is not `ErrKeysUnavailable`.
  - A known `kid` with a wrong signature fails without a fetch.
  - A cancelled request does not fail the fetch for others.
  - `fetchKeys`: a 500 gives `bad_status`; HTML and a 2 MiB body give `bad_format`; an empty list, or only symmetric or `use: enc` keys, gives `no_keys`; a redirect to `http://` gives `unreachable`.
- [ ] **Step 3: Run** `go test ./internal/proxyjwt/ -race -count=1`. Expected: FAIL to compile.
- [ ] **Step 4: Implement.** Order in `VerifySignature`: try the cached keys; if a key with the token's `kid` exists, its result is final. Otherwise take the fetch lock, try the cache again, fetch if the last attempt is 30 seconds old or more, and try once more. Cached reads use a separate lock from the fetch. Fetch with `context.WithoutCancel` plus the timeout. Keep only keys that are valid and public.
- [ ] **Step 5: Run** Step 3 again. Expected: PASS.
- [ ] **Step 6: Commit:** `feat(proxyjwt): JWKS key set with bounded refetches`

### Task 4: Token verifier

**Files:**
- Create: `internal/proxyjwt/verifier.go`, `internal/proxyjwt/verifier_test.go`

**Interfaces:**
- Consumes: Task 3.
- Produces:

```go
type Provider struct{ Label, Header, Issuer, Audience, JWKSURL, EmailClaim string }
type Identity struct{ Email, Provider string } // Provider is the label

var ErrNoValidToken = errors.New("no valid proxy token")

type Verifier struct{ /* client, now, key sets by URL */ }
func NewVerifier() *Verifier
func (v *Verifier) Verify(ctx context.Context, h http.Header, ps []Provider) (*Identity, error)

type ProbeResult struct {
	Keys      int      `json:"keys"`
	KeysError string   `json:"keysError,omitempty"` // a fetchError Kind
	Check     string   `json:"check"`
	Issuer    string   `json:"issuer,omitempty"`    // as received
	Audience  []string `json:"audience,omitempty"`  // as received
}
func (v *Verifier) Probe(ctx context.Context, h http.Header, p Provider) ProbeResult
```

`Check` is one of `ok`, `no_header`, `repeated_header`, `malformed`, `issuer`, `keys_unavailable`, `signature`, `expired`, `audience`, `email_claim`, `invalid`.

- [ ] **Step 1: Write failing tests.**
  - `TestVerify` passes for RS256, ES256 and EdDSA, for an `aud` that is a string or a list, and for a custom claim `username`.
  - `TestVerify` gives `ErrNoValidToken` for: no header; two header values; a comma in the value; wrong issuer, audience or key; expired; `nbf` an hour ahead; HS256 signed with the public key's bytes; `alg: none`; and the email claims `admin`, `Ana <ana@example.com>`, `"a@b"@example.com`, a number, and missing.
  - `TestVerify_Providers`: separate headers; a shared header; provider 2's token in provider 1's header is refused; provider 1's keys down and provider 2 valid passes; provider 1's keys down with its own token gives `ErrKeysUnavailable`.
  - `TestVerify_ErrorNamesCheckNotToken`: the error text has the label and check name, and not the token.
  - `TestProbe`: one case per `Check` value, and one per `KeysError` kind. Probing twice fetches twice. It leaves `Verify`'s cached keys alone.
- [ ] **Step 2: Run** `go test ./internal/proxyjwt/ -race -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement** with `oidc.NewVerifier`, the algorithm list and `SkipClientIDCheck: true`; compare the audience yourself so a mismatch has its own check name. `go-oidc` turns key set errors into text, so wrap the key set per call to remember the original error. An email is accepted when `mail.ParseAddress` returns it unchanged and it has exactly one `@`. Join the reasons into the `ErrNoValidToken` error.
- [ ] **Step 4: Run** Step 2 again. Expected: PASS.
- [ ] **Step 5: Commit:** `feat(proxyjwt): verify a proxy's JWT against a list of providers`

### Task 5: Storage

**Files:**
- Create: `migrations/000055_sign_in_jwt_providers.up.sql` and `.down.sql` (next free number if taken), `internal/models/sign_in.go`, `internal/repository/sign_in_repository_test.go`
- Modify: `internal/models/sso_config.go`, `internal/repository/interfaces.go`, `sso_config_repository.go`, `user_repository.go`, `team_email_invite_repository.go`, `internal/services/sso_service.go`; regenerate mocks

**Interfaces:**
- Produces:

```go
type SignInJWTProvider struct { Position int; Label, Header, Issuer, Audience, JWKSURL, EmailClaim string }
type SignInPolicy struct { AllowedDomains, AllowedEmails pq.StringArray; AutoRegister, ForceSSO bool }
// SSOConfig gains JWTEnabled bool

// SSOConfigRepositoryInterface: Get stays, Update is removed
UpdateOIDC(cfg *models.SSOConfig, endForced bool) error
UpdatePolicy(p models.SignInPolicy, endForced bool) error
ListJWTProviders() ([]models.SignInJWTProvider, error) // by position
UpdateJWT(enabled bool, ps []models.SignInJWTProvider, endForced bool) error

// UserRepositoryInterface
FindByEmailFold(email string) ([]models.User, error)
CountPasswordOwners() (int, error)
```

- [ ] **Step 1: Write the migration** from the spec's SQL. Down drops the column and the table.
- [ ] **Step 2: Write failing Postgres tests.**
  - Each of the three updates changes only its own columns: save with one, then another, and compare the whole row.
  - `UpdateJWT` replaces the list, numbers it from 1, and keeps the old list when a duplicate issuer makes it fail.
  - `endForced: true` raises `token_version` for non-owners in the allowed domains, ignoring case; for all non-owners when no domain is set; never for owners. `false` raises none. A failed save raises none.
  - `FindByEmailFold("ANA@example.com")` finds `ana@example.com`, and both rows when two differ only by case.
  - `CountPasswordOwners` counts only active owners with a password whose `auth_provider` is not `oidc`.
  - Invite `GetByEmail` and `DeleteByEmail` ignore case.
- [ ] **Step 3: Run** `go test ./internal/repository/ -count=1` with `INTEGRATION_DB_URL`. Expected: FAIL.
- [ ] **Step 4: Implement.** Each update runs in one transaction that writes its named columns and `updated_at`. With `endForced`, it then reads the domains inside the transaction and bumps the versions in one SQL statement. Move `SSOService.UpdateConfig` and `DisableSSO` to `UpdateOIDC`. To keep this commit working, `UpdateConfig` also calls `UpdatePolicy` until Task 9. Pass `endForced: false` everywhere until then.
- [ ] **Step 5: Run** Step 3, `make mocks`, then `go test ./... -count=1`. Migrate down and up once. Expected: PASS.
- [ ] **Step 6: Commit:** `feat(sign-in): store JWT providers and save each section on its own`

### Task 6: Shared policy and accounts

**Files:**
- Create: `internal/services/sign_in_accounts.go`, `internal/services/sign_in_accounts_test.go`
- Modify: `internal/services/sso_service.go`, `cmd/server/main.go`

**Interfaces:**
- Consumes: Task 5 repositories.
- Produces:

```go
type SignInDeniedError struct{ Reason string } // Error() returns Reason

func checkSignInPolicy(cfg *models.SSOConfig, email string) error
func forceSSOActive(cfg *models.SSOConfig) bool
func mustEndForcedSessions(before, after *models.SSOConfig) bool

type SignInAccounts struct{ /* users, teams, invites */ }
func NewSignInAccounts(users repository.UserRepositoryInterface, teams repository.TeamRepositoryInterface, invites repository.TeamEmailInviteRepositoryInterface) *SignInAccounts
func (a *SignInAccounts) Find(email string) (*models.User, error) // nil, nil when there is none
func (a *SignInAccounts) Register(email, authProvider string, subject *string) (user *models.User, created bool, err error)
```

Denied reasons, word for word: `email domain "<d>" is not allowed`, `email "<e>" is not in the allowed list`, `account not found and auto-registration is disabled`, `user account is disabled`, `several accounts use this email address; ask an owner to fix them`.

- [ ] **Step 1: Write failing tests.**
  - Policy: nothing set; domain only; email only; both set with one matching (denied) and both matching; case ignored.
  - `Find`: an exact match wins over a match by case; one match by case is returned; two without an exact one are denied; a database error is returned as an error, not as "none".
  - `Register`: role `user`, no password, the given `auth_provider`, invites applied and deleted. When `Create` fails and the account now exists, it returns that account with `created == false`.
  - `forceSSOActive`: needs `ForceSSO` and either method on. An owner is still exempt in `ShouldForceSSO`.
  - `mustEndForcedSessions`: true when it becomes active by any of the three saves, and when domains change while active; false when nothing changes, when domains differ only in order or case, and when it becomes inactive.
  - OIDC sign-in for `Ana@example.com` links the existing `ana@example.com`. A database error during the lookup creates no account.
- [ ] **Step 2: Run** `go test ./internal/services/ -run 'SignIn|ForceSSO|ForcedSessions|HandleCallback' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement,** and make `SSOService` use all of it: `HandleCallback` uses `checkSignInPolicy`, and `findOrCreateUser` uses `Find` and `Register` after its lookup by subject. `SSOServiceDeps` gains `Accounts *SignInAccounts` and loses `TeamRepo` and `EmailInviteRepo`.
- [ ] **Step 4: Run** Step 2, then `go test ./... -count=1`. Expected: PASS.
- [ ] **Step 5: Commit:** `refactor(sign-in): one policy and account lookup for OIDC and JWT`

### Task 7: JWT sessions in AuthService

**Files:**
- Create: `internal/services/proxy_jwt_authenticator.go`, `internal/services/proxy_jwt_authenticator_test.go`, `internal/services/auth_proxy_session_test.go`
- Modify: `internal/services/auth_service.go`, `internal/handlers/auth_handler.go`, `internal/handlers/service_interfaces.go`, `cmd/server/main.go`; regenerate mocks

**Interfaces:**
- Consumes: `proxyjwt.Verifier.Verify`, `checkSignInPolicy`, `ListJWTProviders`.
- Produces:

```go
type ProxyTokenVerifier interface {
	Verify(ctx context.Context, h http.Header, ps []proxyjwt.Provider) (*proxyjwt.Identity, error)
}
type ProxyJWTAuthenticator struct{ /* repo, verifier */ }
func NewProxyJWTAuthenticator(repo repository.SSOConfigRepositoryInterface, v ProxyTokenVerifier) *ProxyJWTAuthenticator
func (a *ProxyJWTAuthenticator) Identify(ctx context.Context, h http.Header) (*proxyjwt.Identity, *models.SSOConfig, error)
func (a *ProxyJWTAuthenticator) CheckSession(ctx context.Context, h http.Header, email string) error

// AuthService
var ErrSessionCheckUnavailable = errors.New("can't check your sign-in right now, try again")
type ProxySessionChecker interface { CheckSession(ctx context.Context, h http.Header, email string) error }
// AuthServiceDeps gains ProxySessions ProxySessionChecker
RefreshToken(ctx context.Context, refreshToken string, h http.Header) (*LoginResponse, error)
IssueProxyJWTTokens(user *models.User) (*LoginResponse, error)
ChangePassword(userID uuid.UUID, current, next, refreshToken string) (*LoginResponse, error)
```

- [ ] **Step 1: Write failing tests.**
  - `Identify`: JWT off gives `proxyjwt.ErrNoValidToken` without calling the verifier; an email outside the policy gives `*SignInDeniedError`; a repository error is returned and is neither of those.
  - `CheckSession`: the same email in another case passes; a different email fails.
  - Refresh of a `refresh-jwt` token: one case per row of the spec's refresh table. The new token's `typ` is `refresh-jwt`.
  - A `refresh` token never calls the checker, and its new token is `refresh`.
  - A `refresh-jwt` token is refused by `ValidateToken`.
  - A user lookup that fails with anything but `gorm.ErrRecordNotFound` gives `ErrSessionCheckUnavailable`, for both types.
  - `ChangePassword`: the new token keeps the cookie's type. With no cookie, an expired one or another user's, `RefreshToken` is empty.
  - Handlers: `ErrSessionCheckUnavailable` gives 503 and no `Set-Cookie`; any other refresh error gives 401 and a cleared cookie; a password change with an empty `RefreshToken` sets no cookie.
- [ ] **Step 2: Run** `go test ./internal/services/ ./internal/handlers/ -run 'Proxy|Refresh|ChangePassword|Identify|CheckSession' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement.** Add `tokenTypeRefreshProxy = "refresh-jwt"`. `parseToken` takes the accepted types and returns the one it found. In `RefreshToken`, map `proxyjwt.ErrNoValidToken`, `*SignInDeniedError` and an email mismatch to a plain error, and everything else to `ErrSessionCheckUnavailable`. `ChangePassword` reads the cookie's type before it bumps the version. In `main.go`, build the verifier and authenticator before `AuthService`.
- [ ] **Step 4: Run** Step 2, `make mocks`, then `go test ./... -count=1`. Expected: PASS.
- [ ] **Step 5: Commit:** `feat(auth): recheck the proxy JWT when a JWT session refreshes`

### Task 8: Sign in with the proxy JWT, and audit sign-ins

**Files:**
- Create: `internal/services/proxy_jwt_service.go` and test, `internal/handlers/sign_in_handler.go` and test, `internal/handlers/sign_in_audit.go` and test
- Modify: `internal/handlers/auth_handler.go`, `sso_handler.go`, `service_interfaces.go`, `internal/services/sso_service.go`, `cmd/server/main.go`, `docs/openapi/` (auth and sso); regenerate mocks and the OpenAPI file

**Interfaces:**
- Consumes: Tasks 6 and 7.
- Produces:

```go
type ProxySignIn struct { Login *LoginResponse; Provider string; Created bool }
func NewProxyJWTService(auth *ProxyJWTAuthenticator, accounts *SignInAccounts, tokens ProxyTokenIssuer) *ProxyJWTService
func (s *ProxyJWTService) SignIn(ctx context.Context, h http.Header) (*ProxySignIn, error)
type ProxyTokenIssuer interface { IssueProxyJWTTokens(user *models.User) (*LoginResponse, error) }

// handlers
type signInEvent struct { User *models.User; Method, Provider string; Created bool } // Method: password, oidc, jwt
func auditSignIn(c *gin.Context, audit AuditServiceInterface, e signInEvent)
func (h *SignInHandler) ProxyJWT(c *gin.Context) // POST /auth/proxy-jwt

// SSOPublicConfig gains ProxyJWTEnabled bool `json:"proxyJwtEnabled"`
// SSOCallbackResult gains User *models.User and ProviderName string, both `json:"-"`
// NewAuthHandler and NewSSOHandler gain auditService
```

- [ ] **Step 1: Write failing tests.**
  - `SignIn`: one case per row of the spec's accounts table. An existing account is never written to. A new one has `auth_provider == "jwt"`. The refresh token is `refresh-jwt`.
  - `ProxyJWT`: 200 with the `LoginResponse` body and an `fg_refresh` cookie; 401, 403 with the reason in `error`, and 503, none with a cookie; any other error gives 503.
  - Audit: one `sign_in` / `user` entry with details `method` and `provider` for each of the three methods, plus a `create` / `user` entry when `Created`. A refresh and a refused sign-in write none. An audit error does not change the response.
  - Public config: `proxyJwtEnabled` follows the stored value and is false with no row.
- [ ] **Step 2: Run** `go test ./internal/services/ ./internal/handlers/ -run 'SignIn|ProxyJWT|Audit|PublicConfig|Login|Callback' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement** and route `POST /auth/proxy-jwt` with the public auth routes. Log a refused sign-in with its reason only when a configured header was present, so plain visits do not fill the log.
- [ ] **Step 4: Run** Step 2, `make mocks && make openapi`, then `go test ./... -count=1`. Expected: PASS.
- [ ] **Step 5: Commit:** `feat(sign-in): sign in with a proxy JWT and audit every sign-in`

### Task 9: Settings endpoints

**Files:**
- Create: `internal/services/sign_in_settings_service.go` and test
- Modify: `internal/handlers/sign_in_handler.go`, `sso_handler.go`, `internal/services/sso_service.go`, `internal/models/sso_config.go`, `cmd/server/main.go`, `docs/openapi/`; regenerate mocks and the OpenAPI file

**Interfaces:**
- Consumes: Tasks 4, 5 and 6.
- Produces:

```go
type SignInPolicyInput struct { AllowedDomains, AllowedEmails *[]string; AutoRegister, ForceSSO *bool }
type SignInPolicyView struct { AllowedDomains, AllowedEmails []string; AutoRegister, ForceSSO, HasPasswordOwner bool }
type JWTProviderInput struct { Label, Header, Issuer, Audience, JWKSURL, EmailClaim string } // json jwksUrl
type JWTSettings struct { Enabled bool; Providers []JWTProviderInput }

GetPolicy() (*SignInPolicyView, error)
UpdatePolicy(in SignInPolicyInput) (*SignInPolicyView, error)
GetJWT() (*JWTSettings, error)
UpdateJWT(in JWTSettings) (*JWTSettings, error)
TestJWT(ctx context.Context, h http.Header, p JWTProviderInput) (*proxyjwt.ProbeResult, error)
```

JSON names are camelCase, with `forceSSO` as today. Lists are `[]`, never `null`.

- [ ] **Step 1: Write failing tests.**
  - Policy: each missing field gives 400 `<field> is required`, and nothing is saved. Empty lists are accepted.
  - JWT, with errors that count from 0 like `providers[2].issuer is required`: one case per rule in the spec's table, plus `authorization` in lower case, a header with a space, `http://` and a URL without a host, 11 providers, none while enabled (error) and none while disabled (fine). Values are trimmed and defaults filled in.
  - Each of the three saves passes `mustEndForcedSessions(before, after)` as `endForced`.
  - `PUT /settings/sso`: a body with `allowedDomains`, `allowedEmails`, `autoRegister` or `forceSSO` gives 400 `<field> has moved to PUT /settings/sign-in/policy`. A blank secret keeps the stored one, and is an error when none is stored. `enabled: false` saves as off; a missing `enabled` means on, as today.
  - `GET /settings/sso` has no policy field and no `jwtEnabled`.
  - `TestJWT` validates its one provider, then returns the probe result with status 200. The response never holds the token.
  - Non-owners get 403 on all of them. Each save writes one `update` entry (`sign_in_policy`, `sign_in_jwt`, `sso`), and no entry has the secret.
- [ ] **Step 2: Run** `go test ./internal/services/ ./internal/handlers/ -run 'SignIn|JWTSettings|TestJWT|SSO' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement** and add the routes under `/settings/sign-in` with `RequireRole("owner")`. Remove the policy fields from `SSOConfigInput`, hide them from `SSOConfig`'s JSON, and drop the temporary `UpdatePolicy` call from Task 5.
- [ ] **Step 4: Run** Step 2, `make mocks && make openapi`, then the full gate. Expected: PASS.
- [ ] **Step 5: Commit:** `feat(sign-in): settings for the sign-in policy and JWT providers`

### Task 10: Test proxy and setup guide

**Files:**
- Create: `e2e/servers/auth-proxy/` (`main.go`, `main_test.go`, `go.mod`, `README.md`), `docs/proxy-jwt-sign-in.md`
- Modify: `README.md` (link to the guide)

**Interfaces:**
- Produces: a program with flags `-listen 127.0.0.1:8090`, `-jwks-listen :8443`, `-upstream http://localhost:3000`, `-header Teleport-Jwt-Assertion`, `-issuer example-cluster`, `-audience http://localhost:3000`, `-ca-out <file>`. `POST /__proxy/identity?username=<email>` on the proxy changes the person; an empty value stops sending the header. `POST /__proxy/rotate` changes the key.

- [ ] **Step 1: Write a failing test:** a request through the proxy reaches the upstream with a JWT that `https://…/.well-known/jwks.json` verifies, whose `username` is the current person. A header sent by the client is replaced. With no person, there is no header.
- [ ] **Step 2: Run** `go test ./...` in that folder. Expected: FAIL.
- [ ] **Step 3: Implement** with the standard library and `golang-jwt/jwt/v5`. Make a throwaway CA at start, with `localhost` and `host.docker.internal` in the certificate. The README says it is for tests only. It also says to run the backend in a Linux container with `SSL_CERT_FILE` set to the CA, because Go on macOS ignores that variable.
- [ ] **Step 4: Write the guide** from the spec's setup notes: the Teleport table, the network restriction first, the break-glass owner, and what each **Test** result means.
- [ ] **Step 5: Run** Step 2 and the full gate. Expected: PASS.
- [ ] **Step 6: Commit:** `test(e2e): add an auth proxy; docs: proxy JWT sign-in guide`

The browser run with this proxy is Task 4 of the frontend plan. PR B is ready to merge only after it passes.

### Task 11: System audit log (PR C)

**Files:**
- Modify: `internal/repository/audit*_repository.go`, `interfaces.go`, `internal/services/audit_service.go`, `internal/handlers/audit_handler.go`, `service_interfaces.go`, `cmd/server/main.go`, `docs/openapi/`; add tests next to each

**Interfaces:**
- Produces: `ListSystem(page, limit int, resourceType, action string, userID *uuid.UUID)`, `ExportSystem(resourceType, action string, userID *uuid.UUID)` and `CleanupSystemOlderThan(days int)`, with the return types of the project versions. Routes `GET /settings/audit`, `GET /settings/audit/export`, `DELETE /settings/audit/cleanup`, owner only, with the same parameters and bodies as the project routes.

- [ ] **Step 1: Write failing tests:** the list and export return only rows whose `project_id` is null; clean-up deletes only such rows older than `days`, and no project row; the filters work; non-owners get 403.
- [ ] **Step 2: Run** `go test ./internal/repository/ ./internal/services/ ./internal/handlers/ -run Audit -count=1` with `INTEGRATION_DB_URL`. Expected: FAIL.
- [ ] **Step 3: Implement,** sharing one query builder with the project versions.
- [ ] **Step 4: Run** Step 2, `make mocks && make openapi`, and the full gate. Expected: PASS.
- [ ] **Step 5: Commit:** `feat(audit): owner-only system audit log`
