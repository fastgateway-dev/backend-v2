# Sign-in with a JWT from a proxy

## Why

Some teams run FastGateway behind an access proxy such as Teleport. The proxy has already authenticated the person and adds a signed JWT to every request (`Teleport-Jwt-Assertion`). FastGateway ignores it, so people sign in a second time with a password or OIDC.

FastGateway should check that JWT against the proxy's JWKS, take the email from it, and sign the person in.

## Goals

- An owner can set up 1 to 10 JWT providers on the sign-in settings page.
- A person who arrives with a valid JWT is signed in with no login page.
- Losing access in the proxy ends the FastGateway session within one access-token lifetime (15 minutes by default).
- OIDC, JWT and password sign-in can all be on at once. The same email is the same account.
- Existing OIDC and password setups keep working with no change, except that OIDC refuses an email the provider calls unverified.

## Non-goals

- Several OIDC providers.
- Setting providers from Helm values or environment variables.
- A separate allowlist per sign-in method or per provider.
- Mapping proxy roles or groups to FastGateway roles or teams.
- Proxy JWTs for programs that call the API. They keep using API tokens.
- Ending API tokens when someone loses access in the proxy. Deactivating the account does that already.
- The other OIDC gaps: no nonce, `state` not tied to the browser, and `state` held in one replica's memory. They get their own PR.

## Anti-goals

- A token from one provider must never pass another provider's checks.
- A failure to fetch keys or reach the database must never let anyone in, and must never end a valid session.
- A rollback to an older release must not let a JWT session skip the proxy check.

## Decisions

| Question | Choice | Not chosen |
| --- | --- | --- |
| How the JWT relates to the session | Exchange it for FastGateway tokens, and check it again on every refresh | Check it on every request; check it only once |
| Number of providers | A list of 1 to 10 | Exactly one |
| OIDC and JWT | Both can be on together | One mode at a time |
| Sign-in | Automatic | A button on the login page |
| Who may sign in | One policy for OIDC and JWT | One policy per method |
| A session already exists for someone else | The session wins | The proxy's identity wins |
| Turning Force SSO on | Ends the sessions of everyone it covers, once | Affects new sign-ins only |
| Where it is set up | The current SSO page, renamed **Sign-in** | Also Helm values |
| Allowed domains and emails | Both must match when both are set, as today | Either one, as in pergent.sh |

## Request flow

The browser reaches the backend only through the frontend's `/api/v1` proxy, which forwards all request headers. The proxy's JWT header therefore arrives with no extra work.

### First visit

1. The page has no access token. It calls `POST /auth/refresh`. A valid session of any kind wins, even when the proxy names someone else, so an owner can use a password behind the proxy. With no session, it returns 401.
2. If the public sign-in config says JWT is on and the browser has no "signed out" flag (see **Logout**), the page calls `POST /auth/proxy-jwt`. This endpoint is public and takes no body.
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
- **`refresh-jwt`**: after today's checks (signature, token version, active user), the request must also carry a valid proxy JWT whose email is the account's email, ignoring case, and that email must still pass the allowlist. Any configured provider will do, not only the one that started the session. The new refresh token is `refresh-jwt` again.

| Case | Result |
| --- | --- |
| No valid JWT, JWT sign-in turned off, a different email, or an email no longer allowed | 401, cookie cleared |
| Keys unavailable, or the database can't be read | 503, cookie kept |

Removing a provider needs no session clean-up: its people fail at their next refresh.

If the person in the proxy changes, the old session ends at its next refresh and the page signs the new person in.

OIDC sessions check the allowlist at sign-in only, as today. To cut anyone off at once, deactivate the account.

### Password change

`PUT /auth/password` ends every session of the user. Only the session that made the change can carry on, with new tokens of the same type. The type comes from the refresh cookie, which the browser also sends here.

The checks run in this order: the current password, the rules for the new one, then the session. The password changes only after all of them pass.

| Refresh cookie | Result |
| --- | --- |
| The user's own, valid, type `refresh` | Password changed, new `refresh` tokens |
| The user's own, valid, type `refresh-jwt`, and the proxy JWT passes the same check as on a refresh | Password changed, new `refresh-jwt` tokens |
| The same, but the proxy JWT is refused | 401, cookie cleared, password unchanged |
| The same, but the keys are unavailable or the sign-in settings can't be read | 503, cookie kept, password unchanged |
| None, or one that is invalid, expired, revoked or another user's | Password changed, 204 with no token and no cookie |

The proxy check can take seconds, and an owner may reset the password, revoke the sessions or deactivate the account in that time. The owner's change must win. So one SQL statement saves the new password and ends the sessions, and only while the account is active and its password, token version and email are still those that were checked. Otherwise the answer is 401, the cookie is cleared, and the page says "your account changed while the password was being changed; sign in again".

A database failure outside the proxy check gives 500, keeps the cookie and leaves the password unchanged. It does not count as an invalid cookie. The response has a fixed text, and the cause goes to the log.

Without the proxy check, someone who lost access in the proxy could keep a session alive by changing their password again and again. An access token in the last case would allow the same, because a JWT session could leave out its cookie.

### Logout

Logout works as today and revokes all of the user's sessions. The browser also stores a "signed out" flag in `localStorage`; it holds no token. While the flag is set, the app does not sign in by itself, in any tab. The login page says "You're signed out" and shows **Sign in again** above the password form.

**Sign in again** clears the flag, and so does any successful sign-in. Other browsers behind the proxy sign themselves back in, because the proxy still vouches for the person.

## Checking a token

`go-oidc` is already a dependency and checks the issuer, audience and expiry. On top of it:

- **Algorithms:** RS256/384/512, PS256/384/512, ES256/384/512 and EdDSA. The list must be set, because `go-oidc` accepts only RS256 by default. HMAC and `none` are never accepted.
- **Email claim:** must be a string that is a plain email address with one `@`.
- **Repeated header:** invalid for that provider. Node may join repeated headers with a comma, so a value with a comma is invalid too.
- **Keys:** our own key set, because `go-oidc`'s refetches on every unknown key and would let anyone make a public endpoint call the proxy without limit.
  - Keys are cached per JWKS URL, in each replica.
  - An unknown key ID causes at most one fetch every 30 seconds per URL. Concurrent requests share it.
  - A fetch times out after 5 seconds, reads at most 1 MiB, and follows redirects only to https.
  - A failed fetch keeps the cached keys. A token signed by a cached key still passes during an outage. The keys are only in memory, so a restart loses them.
  - A failed fetch is logged once where it happens, also one in the background: the host of the JWKS URL and the cause, at most one line per URL in 30 seconds. The line has no user name, path or query of the URL, and nothing from the content of the answer.
  - Keys older than an hour are fetched again in the background when they are used, so a key withdrawn from the proxy stops working. A failed fetch keeps the old keys.
  - An unknown key is "invalid" only after a successful fetch that did not list it. When the fetch failed, or the 30-second limit does not allow one yet, the result is "keys unavailable".

## Sign-in policy and accounts

The policy (allowed domains, allowed emails, auto-register, Force SSO) is the one OIDC uses today. The check moves to one function that both methods call. An empty allowlist lets in everyone the proxy or identity provider lets through.

OIDC and JWT share the lookup, so the same person never gets two accounts. The account is matched by email. An exact match wins, then a match that ignores case. If several accounts differ only by case, sign-in is refused and logged.

| Account | Result |
| --- | --- |
| Found | Signed in. With JWT, nothing on the account changes. OIDC still links the account, as today. |
| None, auto-register on | A new `user` with `auth_provider = 'jwt'` and no password. Pending team invites for the email are applied, ignoring case. |
| None, auto-register off | 403 |
| Deactivated | 403 |

An email that matches an owner signs in as that owner. The email claim must therefore be one people cannot edit in the proxy. The page and the docs say so.

An empty allowlist with auto-register on gives an account to everyone the proxy lets through. New accounts see nothing until they join a team. A deleted user can come back the same way as a new account; deactivate people to keep them out.

### Force SSO

Force SSO counts as on when it is set and OIDC or JWT is on. It blocks new password sign-ins, but a password session could otherwise renew itself forever. So when Force SSO becomes active, or its allowed domains change while it is active, the save also ends every session of the users it covers. This happens in the same transaction, which locks the settings before it compares them from before and after the save. Two owners can save different sections at the same moment, and only the two together may turn Force SSO on. JWT users are signed back in by the proxy, and OIDC users sign in once.

Owners stay exempt. The sign-in page warns when no active owner can use a password, because a wrong setting or a proxy outage would then lock every owner out. An owner can use a password when the account is active, has a password, and is not linked to OIDC: signing in with OIDC once turns password sign-in off for that account, as today.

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

`users.auth_provider` gains the value `jwt`; it has no constraint to change. The policy stays in its `sso_config` columns, so no data moves. A save replaces the whole provider list in one transaction.

`SSOConfigRepository.Update` writes the whole row. With three sections saved separately, one save could undo another, so each save writes only its own columns. A save never writes back a value from an earlier read: a blank client secret leaves its column alone, and turning OIDC off writes only the switch.

Each save gets the rule that decides whether sessions end as a function of the row before and after. It runs inside the transaction, on the locked row.

## API

| Endpoint | Access | Purpose |
| --- | --- | --- |
| `POST /auth/proxy-jwt` | Public | Exchange a proxy JWT for a session |
| `GET /auth/sso/config` | Public | Gains `proxyJwtEnabled` |
| `GET`, `PUT /settings/sso` | Owner | OIDC fields only |
| `GET`, `PUT /settings/sign-in/policy` | Owner | The sign-in policy |
| `GET`, `PUT /settings/sign-in/jwt` | Owner | `enabled` and `providers` |
| `POST /settings/sign-in/jwt/test` | Owner | Check one provider, saved or not (see **Test**) |
| `GET /settings/audit`, `GET /settings/audit/export`, `DELETE /settings/audit/cleanup` | Owner | The system audit log |

- `PUT /settings/sso` answers 400 when it gets a policy field. Ignoring it would let a caller believe an allowlist was saved.
- `PUT /settings/sign-in/policy` needs all four fields. A missing allowlist gives 400, because reading it as empty would let everyone in. Blank entries are dropped, but a list with only blank entries gives 400 for the same reason. An empty list means everyone. An entry with control or invisible characters also gives 400: it looks right but matches nobody, so Force SSO would not cover that domain. For the same reason, an allowed domain must be a domain name (not `@example.com` or `*.example.com`) and an allowed email one plain address. The error names the entry: `allowedDomains[2] ...`. Entries saved before this rule stay readable.
- Domains match ignoring the case of ASCII letters only, as emails do. The SQL that ends sessions follows the same rule.
- `PUT /settings/sso` keeps the stored client secret when none is sent, but only for the same issuer. With a new `issuerUrl`, a blank secret gives 400, decided on the locked row. Otherwise an owner's session would be enough to have the secret sent to another server.
- `PUT /settings/sign-in/jwt` needs `enabled` and `providers`. `null` counts as missing. Reading a missing field as false or empty would turn JWT sign-in off or remove every provider.
- JWT does not need the HTTPS base URL that OIDC needs.
- `GET /settings/sign-in/policy` also says whether any active owner can use a password.

Two existing faults in `PUT /settings/sso` are fixed on the way, because the form depends on them. A blank client secret is refused although the form says it keeps the current one. The `enabled` field is ignored, so saving with **Enable SSO** unticked turns SSO on.

### Test

The test fetches the JWKS URL afresh and reports the number of usable keys, or the kind of failure, never the response body. It then checks the JWT on the owner's own request against the same provider and names the first check that failed, with the issuer and audience it received. It never returns the token. The server log gets the same reason when a real sign-in fails.

### Audit log

| Event | Recorded |
| --- | --- |
| A successful sign-in by password, OIDC or JWT | Yes, with the method and provider name |
| An account created at sign-in | Yes |
| A save of the policy, OIDC or JWT settings | Yes, without the client secret |
| A refresh | No, it would flood the log |
| A refused sign-in | Server log only |

A failed audit write does not stop a sign-in. These entries have no project, and today the audit log can be read only inside a project. A small owner-only **System audit log** page, with the same filters, export and clean-up, follows in its own PR. It also shows the entries of deleted projects, which lose their project.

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
- The page warns when no active owner can use a password, and when JWT is on with an empty allowlist.
- The refresh call tells "signed out" (401) from "unavailable" (502, 503, network error). Today any failure counts as signed out. Unavailable shows **Try again** and keeps the session. This helps password and OIDC sessions too.
- The automatic exchange runs only when a page loads and the refresh returns 401. A session that ends in the middle of work goes to the login page, which then signs in. A failed request is never repeated as a different person.
- The login page always keeps the password form, also when the proxy's keys are unavailable. Otherwise nobody could use the break-glass password.

## Tests

| Area | Cases |
| --- | --- |
| Token | Wrong issuer, audience, key or algorithm; expired; HMAC; `none`; repeated header; comma in the header; non-email claim; ES256 accepted |
| Providers | Two with separate headers; two sharing one header; provider 2's token in provider 1's header is refused |
| Keys | Rotation picked up; one fetch per 30 seconds under forged key IDs; outage with a cached key passes; outage with an unknown key gives 503 |
| Accounts | Every row of the accounts table; email differing by case; ambiguous case; invites applied; AND of domains and emails |
| OIDC | `email_verified` true, false, `"false"`, missing |
| Refresh | JWT valid, missing, other email, same email in another case, other provider, provider removed, JWT turned off, email no longer allowed, keys unavailable, database down; `refresh` tokens unaffected |
| Token types | `refresh-jwt` refused as an access token; password change keeps the type, asks the proxy for a `refresh-jwt` session, and returns no token without a valid cookie |
| Settings | Every validation rule; policy field on `/settings/sso` gives 400; one section's save leaves the others alone; non-owner gets 403 |
| Force SSO | On with only JWT enabled; owners exempt; sessions ended when it becomes active or its domains change, and not on other saves |
| Audit | One entry per sign-in method; none on refresh; no secret in any entry |
| Frontend | Automatic sign-in; signed-out flag set and cleared; 401, 403 and 503; provider form |

Backend tests use a local HTTPS key server that signs real tokens.

CI has no browser tests. The repo gets a small test proxy in `e2e/servers/auth-proxy` that signs JWTs, serves their keys and forwards to the frontend. With it, run the full stack by hand: sign in, reload, log out, sign in again, switch person, lose the header and wait for a refresh. Then try it behind a real Teleport. Check `aud` there, because Teleport's docs do not say which address it holds.

## Rollout

1. Check the cookie sign-in already on main in a real browser. Release 0.7.0 does not wait for this design.
2. The OIDC `email_verified` fix, as its own PR.
3. The backend, then the frontend, for 0.8.0. Release them together, since the policy moves to a new endpoint. JWT sign-in is off until an owner turns it on.
4. The system audit log page, as its own PR in each repo.

**Rollback:** an older release does not know the `refresh-jwt` type and refuses it, so people who came in by JWT are signed out. Nobody skips the proxy check.

The older release does not start on the new database: every start runs the migrations, and it has no file for version 55. So the new release must be stopped and migration 55 taken down first, which deletes the providers. An older pod that restarts during a rolling update can't start either, once a new pod has migrated. The older release applies Force SSO only while OIDC is on. The steps are in [the guide](../../proxy-jwt-sign-in.md#roll-back).

## Setup notes for the docs

For Teleport:

| Field | Value |
| --- | --- |
| Header | `Teleport-Jwt-Assertion` |
| Issuer | The Teleport cluster name |
| Audience | The app's internal `uri` in the Teleport config, not its public address |
| JWKS URL | `https://<proxy>/.well-known/jwks.json` |
| Email claim | `username`, when Teleport usernames are emails |

- **Restrict the network so FastGateway is reached only through the proxy.** A Teleport JWT lasts as long as the Teleport login, about 30 hours in Teleport's own example. A copied one works until then for anyone who can reach FastGateway directly. Password and OIDC sign-in also still work there.
- Keep the JWT in its own header. Teleport can also put it in `Authorization`, which would overwrite FastGateway's own token.
- Keep at least one owner with a local password, and do not sign that owner in with OIDC.
- When someone leaves, deactivate the account. Their API tokens do not depend on the proxy.
