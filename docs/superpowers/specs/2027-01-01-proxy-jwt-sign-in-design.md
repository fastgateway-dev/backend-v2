# Sign-in with a JWT from a proxy

## Why

Some teams run FastGateway behind an access proxy such as Teleport. The proxy has already authenticated the person and adds a signed JWT to every request (`Teleport-Jwt-Assertion`). FastGateway ignores it, so people sign in a second time with a password or OIDC.

FastGateway should check that JWT against the proxy's JWKS, take the email from it, and sign the person in.

## Goals

- An owner can set up 1 to 10 JWT providers on the sign-in settings page.
- A person who arrives with a valid JWT is signed in with no login page.
- Losing access in the proxy ends the FastGateway session within one access-token lifetime (15 minutes by default).
- OIDC, JWT and password sign-in can all be on at once. The same email is the same account.
- Existing OIDC and password setups keep working with no change.

## Non-goals

- Several OIDC providers.
- Setting providers from Helm values or environment variables.
- A separate allowlist per sign-in method or per provider.
- Mapping proxy roles or groups to FastGateway roles or teams.
- Proxy JWTs for programs that call the API. They keep using API tokens.
- The other OIDC gaps: no nonce, `state` not tied to the browser, and `state` held in one replica's memory.

## Anti-goals

- A token from one provider must never pass another provider's checks.
- A failure to fetch keys must never let anyone in, and must never end a valid session.
- A rollback to an older release must not let a JWT session skip the proxy check.

## Decisions

| Question | Choice | Not chosen |
| --- | --- | --- |
| How the JWT relates to the session | Exchange it for FastGateway tokens, and check it again on every refresh | Check it on every request; check it only once |
| Number of providers | A list of 1 to 10 | Exactly one |
| OIDC and JWT | Both can be on together | One mode at a time |
| Sign-in | Automatic | A button on the login page |
| Who may sign in | One policy for OIDC and JWT | One policy per method |
| Where it is set up | The current SSO page, renamed **Sign-in** | Also Helm values |
| Allowed domains and emails | Both must match when both are set, as today | Either one, as in pergent.sh |

## Request flow

The browser reaches the backend only through the frontend's `/api/v1` proxy, which forwards all request headers. The proxy's JWT header therefore arrives with no extra work.

### First visit

1. The page has no access token. It calls `POST /auth/refresh`, which returns 401 because there is no cookie.
2. If the public sign-in config says JWT is on, the page calls `POST /auth/proxy-jwt`. This endpoint is public and takes no body.
3. The backend finds a valid token (see **Choosing the provider**), applies the sign-in policy, and finds or creates the account.
4. It returns an access token and sets the `fg_refresh` cookie, as password login does. The refresh token's type is `refresh-jwt`.
5. The page opens the app.

### Choosing the provider

Go through the providers in the order they were added:

1. Skip a provider whose header is absent.
2. Read the token's `iss` without checking it. Skip the provider when `iss` is not its issuer. This is how two providers can share a header.
3. Check the token fully against that provider.

The first token that passes wins. If none passes, and a provider whose issuer matched could not get its keys, the result is "keys unavailable" (503). Otherwise it is "no valid token" (401).

### Refresh

`POST /auth/refresh` looks at the refresh token's type:

- **`refresh`** (password and OIDC): as today.
- **`refresh-jwt`**: after today's checks (signature, token version, active user), the request must also carry a valid proxy JWT whose email is the account's email. Any configured provider will do, not only the one that started the session. The new refresh token is `refresh-jwt` again.

| Case | Result |
| --- | --- |
| No valid JWT, JWT sign-in turned off, or a different email | 401, cookie cleared |
| Keys unavailable | 503, cookie kept |

Removing a provider needs no session clean-up: its people fail at their next refresh.

The allowlist is checked at sign-in only, as with OIDC. To cut someone off at once, deactivate the account.

### Password change

Changing a password issues new tokens, and they must keep the session's type. The handler takes the type from the refresh cookie, which the browser sends to `/auth/password`. Without a valid cookie it returns only an access token and sets no cookie.

### Logout

Logout works as today and revokes all of the user's sessions. The app then goes to `/login?signed_out=1`, which does not sign in by itself and shows **Sign in again**. Without this, the header that is still there would sign the person straight back in.

## Checking a token

`go-oidc` is already a dependency and checks the issuer, audience and expiry. On top of it:

- **Algorithms:** RS256/384/512, PS256/384/512, ES256/384/512 and EdDSA. The list must be set, because `go-oidc` accepts only RS256 by default. HMAC and `none` are never accepted.
- **Email claim:** must be a string that parses as an email address.
- **Repeated header:** invalid for that provider. Node may join repeated headers with a comma, so a value with a comma is invalid too.
- **Keys:** our own key set, because `go-oidc`'s refetches on every unknown key and would let anyone make a public endpoint call the proxy without limit.
  - Keys are cached per JWKS URL, in each replica.
  - An unknown key ID causes at most one fetch every 30 seconds per URL. Concurrent requests share it.
  - A fetch times out after 5 seconds, reads at most 1 MiB, and follows redirects only to https.
  - A failed fetch keeps the cached keys. A token signed by a cached key still passes during an outage.
  - An unknown key gives "keys unavailable" when the last fetch failed, and "invalid" when it succeeded.

## Sign-in policy and accounts

The policy (allowed domains, allowed emails, auto-register, Force SSO) is the one OIDC uses today. The check moves to one function that both methods call. An empty allowlist lets in everyone the proxy or identity provider lets through.

The account is matched by email. An exact match wins, then a match that ignores case. If several accounts differ only by case, sign-in is refused and logged.

| Account | Result |
| --- | --- |
| Found | Signed in. Role, teams, password and `auth_provider` do not change. |
| None, auto-register on | A new `user` with `auth_provider = 'jwt'` and no password. Pending team invites for the email are applied. |
| None, auto-register off | 403 |
| Deactivated | 403 |

An email that matches an owner signs in as that owner. The email claim must therefore be one people cannot edit in the proxy. The page and the docs say so.

**Force SSO** counts as on when OIDC is on or JWT is on. Owners stay exempt, so an owner with a password can get in when the proxy is down.

### OIDC `email_verified`

OIDC links accounts by email and does not check `email_verified`. An identity provider that allows unverified emails would let one person take over another's account. OIDC sign-in now refuses a token whose `email_verified` is `false`, as a boolean or as a string. A missing claim is still accepted, because some providers never send it.

## Storage

Migration `000055_sign_in_jwt_providers` (or the next free number):

```sql
CREATE TABLE sign_in_jwt_providers (
    position    INTEGER PRIMARY KEY CHECK (position BETWEEN 1 AND 10),
    label       VARCHAR(64)  NOT NULL,
    header      VARCHAR(255) NOT NULL,
    issuer      VARCHAR(500) NOT NULL UNIQUE,
    audience    VARCHAR(500) NOT NULL,
    jwks_url    VARCHAR(500) NOT NULL,
    email_claim VARCHAR(255) NOT NULL DEFAULT 'email'
);

ALTER TABLE sso_config ADD COLUMN jwt_enabled BOOLEAN NOT NULL DEFAULT false;
```

The policy stays in its `sso_config` columns, so no data moves. A save replaces the whole provider list in one transaction.

`SSOConfigRepository.Update` writes the whole row. With three sections saved separately, one save could undo another, so each save writes only its own columns.

## API

| Endpoint | Access | Purpose |
| --- | --- | --- |
| `POST /auth/proxy-jwt` | Public | Exchange a proxy JWT for a session |
| `GET /auth/sso/config` | Public | Gains `proxyJwtEnabled` |
| `GET`, `PUT /settings/sso` | Owner | OIDC fields only |
| `GET`, `PUT /settings/sign-in/policy` | Owner | The sign-in policy |
| `GET`, `PUT /settings/sign-in/jwt` | Owner | `enabled` and `providers` |
| `POST /settings/sign-in/jwt/test` | Owner | Fetch one JWKS URL and report the number of usable keys |

- `PUT /settings/sso` answers 400 when it gets a policy field. Ignoring it would let a caller believe an allowlist was saved.
- JWT does not need the HTTPS base URL that OIDC needs.
- All of these saves are written to the audit log.
- The test reports only the kind of failure, never the response body.

Provider rules, with errors that name the entry (`providers[2].issuer ...`):

| Field | Rule |
| --- | --- |
| List | 1 to 10 when JWT is on; may be empty when it is off |
| `label` | Up to 64 characters; `JWT N` when empty |
| `header` | A valid header name; not `Authorization` or `Cookie` |
| `issuer` | Required, compared exactly, used once. It need not be a URL: in Teleport it is the cluster name. |
| `audience` | Required |
| `jwksUrl` | Required, https |
| `emailClaim` | `email` when empty |

Sign-in errors:

| Case | Status | The page shows |
| --- | --- | --- |
| No usable JWT | 401 | The login page |
| Valid JWT, refused by policy or account | 403 | The login page with the reason |
| Keys unavailable | 503 | "Can't check your sign-in" with **Try again** |

## Frontend

- The sidebar entry and page title become **Sign-in**. The URL stays `/sso`.
- Three sections, each with its own **Save**: **Who may sign in**, **OIDC**, **JWT from a proxy**.
- The provider list has **Add provider**, **Edit**, **Remove** and **Test**. Changes stay in the form until **Save**.
- `refreshAccessToken` tells "signed out" (401) from "unavailable" (502, 503, network error). Today any failure counts as signed out. Unavailable shows **Try again** and keeps the session. This helps password and OIDC sessions too.
- The automatic exchange runs when a refresh returns 401, except on `/login?signed_out=1`.

## Tests

| Area | Cases |
| --- | --- |
| Token | Wrong issuer, audience, key or algorithm; expired; HMAC; `none`; repeated header; comma in the header; non-email claim; ES256 accepted |
| Providers | Two with separate headers; two sharing one header; provider 2's token in provider 1's header is refused |
| Keys | Rotation picked up; one fetch per 30 seconds under forged key IDs; outage with a cached key passes; outage with an unknown key gives 503 |
| Accounts | Every row of the accounts table; email differing by case; ambiguous case; invites applied; AND of domains and emails |
| OIDC | `email_verified` true, false, `"false"`, missing |
| Refresh | JWT valid, missing, other email, other provider, provider removed, JWT turned off, keys unavailable; `refresh` tokens unaffected |
| Token types | `refresh-jwt` refused as an access token; password change keeps the type |
| Settings | Every validation rule; policy field on `/settings/sso` gives 400; one section's save leaves the others alone; non-owner gets 403 |
| Force SSO | On with only JWT enabled; owners exempt |
| Frontend | Automatic sign-in; signed-out page; 401, 403 and 503; provider form |

Backend tests use a local HTTPS key server that signs real tokens.

CI has no browser tests. Before release, run the full stack by hand behind a small proxy that adds the header: sign in, reload, log out, sign in again, lose the header and wait for a refresh. Then try it behind a real Teleport.

## Rollout

1. The OIDC `email_verified` fix, as its own PR.
2. The backend, then the frontend. Release them together, since the policy moves to a new endpoint.
3. JWT sign-in is off until an owner turns it on.

**Rollback:** an older release does not know the `refresh-jwt` type and refuses it, so people who came in by JWT are signed out. Nobody skips the proxy check. The new table and column are ignored.

## Setup notes for the docs

For Teleport:

| Field | Value |
| --- | --- |
| Header | `Teleport-Jwt-Assertion` |
| Issuer | The Teleport cluster name |
| Audience | The app's internal `uri` in the Teleport config, not its public address |
| JWKS URL | `https://<proxy>/.well-known/jwks.json` |
| Email claim | `username`, when Teleport usernames are emails |

- If FastGateway can also be reached without the proxy, password and OIDC sign-in still work there. Restrict the network if the proxy must be the only way in.
- Keep at least one owner with a local password.
