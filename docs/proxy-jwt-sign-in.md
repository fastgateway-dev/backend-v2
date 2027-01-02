# Sign in through an access proxy

An access proxy such as Teleport checks who you are before a request reaches
FastGateway. It adds a signed token (a JWT) to each request. FastGateway can
check that token and sign the person in, with no second login.

Only an owner can set this up. The page is **Sign-in** (`/sso`).

Do the steps in this order:

1. [Restrict the network](#1-restrict-the-network)
2. [Configure](#2-configure)
3. [Test](#3-test)
4. [Turn it on](#4-turn-it-on)

If you upgrade from an older release, first read
[What changes when you upgrade](#what-changes-when-you-upgrade) and
[Roll back](#roll-back).

## 1. Restrict the network

Make sure FastGateway can be reached **only through the proxy**. Do this for
both the frontend and the backend.

A Teleport JWT lasts as long as the Teleport login, which can be many hours.
Someone who copies one can use it until it expires, if they can reach
FastGateway directly. Password and OIDC sign-in also still work on a direct
connection.

### Keep a way in that skips the proxy

If the proxy is down, nobody can reach FastGateway through it. Not even the
password form. So keep one restricted way to the **frontend** that skips the
proxy, for cluster admins only. With the Helm chart, that can be a port-forward:

```bash
kubectl port-forward svc/fastgateway-frontend 3001:3001 -n <namespace>
```

Then open `http://localhost:3001` and sign in with a password.

- `fastgateway-frontend` is the service name when the Helm release is named
  `fastgateway`. With another name it differs. Check with
  `kubectl get svc -n <namespace>`. `3001` is the chart's default port.
- Limit who may port-forward in that namespace to cluster admins.
- Password sign-in works over plain `http://localhost`. No setting is needed.
- OIDC does not help here. Use the password of the
  [owner kept for this](#keep-a-way-in).

Try this before you rely on the proxy.

The backend must be able to reach the proxy's JWKS URL over HTTPS. It must
trust that server's certificate.

## 2. Configure

### Keep a way in

Keep at least one **owner with a local password**. Never sign that owner in with
OIDC: one OIDC sign-in turns off password sign-in for the account.

You need this owner when the proxy or a setting is wrong. When the proxy is
down, reach the password form by the
[way that skips the proxy](#keep-a-way-in-that-skips-the-proxy), and check now
that this owner's password works there. Owners are exempt from
Force SSO. The page warns you when no active owner can use a password.

### Decide who may sign in

In **Who may sign in**, set these and save:

- **Allowed domains** and **allowed emails**. When both are set, a person must
  match both. When both are empty, everyone the proxy lets through may sign in.
  Write a domain as `example.com`, not `@example.com` or `*.example.com`. It does
  not include subdomains: add each one. An allowed email is one plain address.
- **Auto-register**. When it is on, a person with no account gets one, with the
  role `user`. They see nothing until they join a team. When it is off, create
  accounts before people sign in.
- **Force SSO** is optional. It stops password sign-in for the people it covers:
  everyone in the allowed domains, or everyone when there are no allowed domains.
  Owners are never covered. Allowed emails make no difference here. It does
  nothing until OIDC or JWT sign-in is on. When it starts, it ends the current
  sessions of the people it covers.

These rules are shared with OIDC.

FastGateway finds the account by email. **A token with an owner's email signs in
as that owner.** So use an email claim that people cannot change themselves in
the proxy.

### Add the proxy

In **JWT from a proxy**, choose **Add provider**. For Teleport:

| Field | Value |
| --- | --- |
| Label | A name for the list and the logs, such as `Teleport` |
| Header | `Teleport-Jwt-Assertion` |
| Issuer | The Teleport cluster name, such as `teleport.example.com` |
| Audience | The app's internal address: the `uri` in the Teleport app config |
| JWKS URL | `https://teleport.example.com/.well-known/jwks.json` |
| Email claim | `username`, when Teleport usernames are email addresses |

About these fields:

- **Issuer** is compared exactly. It does not have to be a URL.
- **Audience:** Teleport's documentation does not say which address the token
  holds. Enter the app's internal address, not its public one. Then compare it
  with the audience that **Test** shows.
- **Email claim** is `email` when you leave it empty. Teleport puts the username
  in `username`. If your usernames are not email addresses, this cannot work.
- **Header** cannot be `Authorization` or `Cookie`.

Keep the proxy's JWT in its own header. **Do not configure the proxy to put it in
the `Authorization` header.** That would overwrite FastGateway's own token, and
the app would stop working.

You can add up to 10 providers. Each needs a different issuer.

## 3. Test

Open FastGateway **through the proxy**, then choose **Test** on the provider.
Test checks the token on your own request. It saves nothing, so you can test
before you save.

The result has:

- the number of usable keys at the JWKS URL, and an error if they could not be
  fetched;
- the first check that failed, or `ok`;
- the issuer and audience in your token, when it could be read.

Only the first failure is named. After you fix it, test again.

| Check | What it means | What to fix |
| --- | --- | --- |
| `ok` | The token passes. | Nothing. Test does not check who may sign in or whether you have an account. |
| `no_header` | Your request had no such header. | Open FastGateway through the proxy. Check the header name. Check that nothing between the proxy and FastGateway removes the header. |
| `repeated_header` | The header came twice, or its value has a comma. | Make sure only one thing adds the header. |
| `malformed` | The value is not a signed JWT, or uses a signing method that is not accepted (such as HMAC or `none`). | Check that the header holds the proxy's JWT, signed with RSA, ECDSA or EdDSA. |
| `issuer` | The token is from another issuer. | Compare the issuer shown with the **Issuer** field. They must match exactly. |
| `expired` | The token is too old. | Sign in to the proxy again. Check the server clocks. |
| `invalid` | The token is not valid yet, or a claim has the wrong type. | Check the server clocks. |
| `keys_unavailable` | The keys could not be fetched. | See the key errors below. |
| `signature` | No key at the JWKS URL matches the token. | Check that the **JWKS URL** belongs to the same proxy as the token. |
| `audience` | The token is for another app. | Compare the audience shown with the **Audience** field. |
| `email_claim` | The claim is missing, or is not a plain email address. | Set **Email claim** to the claim that holds the email. With Teleport, check that the username is an email address. |

Key errors:

| Error | What it means | What to fix |
| --- | --- | --- |
| `unreachable` | No connection to the JWKS URL. | The [server log](#why-the-keys-could-not-be-fetched) says why. Check the address, DNS, firewall and certificate, from the backend's side. A fetch stops after 5 seconds. Redirects must stay on HTTPS. |
| `bad_status` | The server did not answer `200`. | Check the path of the URL. |
| `bad_format` | The answer is not a key list, or is larger than 1 MiB. | Check that the URL ends with the JWKS path, not a login page. |
| `no_keys` | The list has no public signing key. | Check that you use the proxy's JWT keys. |

## 4. Turn it on

**After an upgrade, wait until every backend replica runs the new release.** An
older replica does not know JWT sign-in, and the load balancer can send any
request to it. It would:

- let people in by password although Force SSO covers them, when OIDC is off;
- turn a JWT session into an ordinary one when the person changes their password,
  and that session is no longer checked against the proxy;
- sign people with a JWT session out when it gets their refresh.

Turn on JWT sign-in in **JWT from a proxy** and save.

If you set **Force SSO** and OIDC is off, this save starts it. It signs out the
people it covers and stops their password sign-in. Owners are not affected.

Then open FastGateway through the proxy in a private window. You should be signed
in with no login page. Keep your owner session open until this works.

## How it behaves

**A session already exists.** It stays, even if the proxy names someone else. A
JWT session ends at its next refresh when the proxy names another person, and
the new person is then signed in.

**Sign out.** The browser stays signed out, and shows the login page with the
password form. Use **Sign in again** to return through the proxy. This is also
how an owner uses a password behind the proxy.

**Access is removed.** FastGateway checks the JWT again each time it refreshes a
session that started with a JWT. Such a session ends at its next refresh, within
one access-token lifetime (15 minutes by default), when:

- the request has no valid JWT any more;
- the email is no longer allowed;
- the provider is removed or JWT sign-in is turned off.

Password and OIDC sessions stay. They are not checked against the proxy.

**API tokens are not checked against the proxy.** They keep working after a
person loses access there. When someone leaves, **deactivate the account**. This
stops their sessions and their API tokens. Deleting the account is not enough
with auto-register on, because the person can get a new one.

**Keys can't be fetched.** Nobody is let in without a check, and no session is
ended because of it.

- Keys that FastGateway already has keep working, but only until the backend
  restarts. They are only in memory. After a restart, nobody can sign in through
  the proxy until the keys can be fetched again.
- FastGateway fetches keys again when they are an hour old. If that fails, it
  keeps the old ones, also a key that the proxy has withdrawn. The server log
  then shows a [failed fetch](#why-the-keys-could-not-be-fetched), so watch for it.
- When it needs a key it does not have, people see "Can't check your sign-in"
  with **Try again**. This can also happen for up to 30 seconds after the proxy
  changes its key.
- The login page keeps the password form, so the owner with a local password can
  still sign in.

## When sign-in fails

| What you see | Why | Where to look |
| --- | --- | --- |
| The login page | No usable JWT, or JWT sign-in is off. | Check that JWT sign-in is on. Run **Test**. |
| The login page with a reason | The JWT is valid, but the person may not sign in. | Check **Who may sign in**, auto-register and the account. |
| "Can't check your sign-in" | Keys or the database are unavailable. | Check the server log for the cause. Run **Test** for the key error. |

The server log names the failed check only when a request has a provider's
header. A request without one is not logged, and nothing is logged while JWT
sign-in is off. **Test** shows `no_header` for a request without the header. A
wrong header name is the usual cause.

### Why the keys could not be fetched

Each failed fetch writes one line to the server log, also when people can still
sign in with the keys that FastGateway has:

```text
Failed to fetch the signing keys from "teleport.example.com": certificate: x509: certificate has expired or is not yet valid: ...
```

It names the host of the JWKS URL and the cause:

| The cause starts with | What failed |
| --- | --- |
| `DNS:` | The host name was not found. |
| `connection:` | The connection was refused, or closed too early. |
| `certificate:` | The backend does not trust the server's certificate, or it has expired. |
| `TLS:` | The port does not use HTTPS. |
| `timeout:` | There was no complete answer within 5 seconds. |
| `redirect:` | The server sent FastGateway to a plain HTTP address, or redirected too often. |
| `the server answered` | The status was not `200`. |
| `the server did not give` | The answer was not HTTP, or its redirect could not be read. |
| `the response` or `the list` | The answer is too large, is not a key list, or has no usable key. |

There is at most one line for each JWKS URL in 30 seconds, and **Test** counts
too. So a request or a test within 30 seconds of a failure can add no line: look
a little further back. The line never has a user name, path or query from the URL,
or the content of the answer.

## What changes when you upgrade

These changes come with the upgrade, also when you never turn on JWT sign-in.

- **OIDC refuses an unverified email.** When the identity provider sends
  `email_verified` as false, the person can't sign in with OIDC. This also
  applies to owners and to accounts that used OIDC before. A provider that does
  not send the claim is not affected. Check this before you upgrade, and keep an
  [owner with a local password](#keep-a-way-in).
- **Force SSO that is already active ends no sessions.** Password sessions from
  before the upgrade stay until they end, and they can keep renewing themselves.
  To end them now, turn Force SSO off and save, then turn it on and save.
- **SQL in the server log has no values.** It shows `$1$`, `$2$` and so on.

Scripts that call the API may need a change:

| Endpoint | What changed |
| --- | --- |
| `GET /settings/sso` | No longer returns `allowedDomains`, `allowedEmails`, `autoRegister` and `forceSSO`. They are at `/settings/sign-in/policy`. |
| `PUT /settings/sso` | Answers 400 when the body has one of those four fields. `enabled` now works; it was ignored, and a save always turned OIDC on. Without `clientSecret`, the stored one is kept, but a new `issuerUrl` needs it again. |
| `PUT /settings/sign-in/policy` | New. Needs all four fields. It refuses an entry that is not a domain or not one plain email address. An older release may have saved such entries: they are still shown, and you must correct them at the next save. |
| `PUT /auth/password` | Continues only the session whose `fg_refresh` cookie is on the request. Without that cookie, the password changes and the answer is 204 with no token: sign in again. |
| `POST /auth/refresh` | Answers 503 and keeps the cookie when the session could not be checked. Try again; the session may still be valid. |

These endpoints now answer 500, or 503 where the table says so, when the database
fails. Before, that was a 400, 401 or 403.

### During the rolling update

The first 0.8.0 backend pod changes the database (migrations `000055` to
`000057`). From then on,
**an older pod that restarts can't start any more.** Older pods that keep running
are fine. So let the update finish, and do not pause it halfway.

## Roll back

These steps go from 0.8.0 back to 0.7.0. An older release does not start on the
changed database. Its log says `no migration found for version 57`. Putting the
old image back is not enough.

This **deletes the JWT providers** and the JWT switch, and each project's log
settings and metrics label filters. Write them down first, if you want them back
later.

1. **Stop every backend pod of the new release.** One that starts again would
   change the database again.
2. **Back up the database.** Going down deletes data, and going up again does not
   bring it back.
3. In a checkout of the **new** release, set the `DATABASE_*` variables that the
   backend uses, and take the three migrations down. This needs Go, and a
   connection to the database:

   ```bash
   export DATABASE_HOST=... DATABASE_PORT=5432 DATABASE_NAME=... \
     DATABASE_USER=... DATABASE_PASSWORD=... DATABASE_SSLMODE=...
   make db-migrate-down   # 000057, log settings
   make db-migrate-down   # 000056, metrics label filters
   make db-migrate-down   # 000055, JWT providers
   ```

   - Each run goes down **exactly one** migration. Release 0.8.0 adds three, and
     0.7.0 ends at `000054`, so run it **three times** and no more. Check with
     `SELECT version, dirty FROM schema_migrations;`: it must say `54` and `f`.
     For an older release, see [Go back further](#go-back-further).
   - A checkout of the older release can't do this. It does not have the files.
   - A `.env` file in the checkout wins over the variables in your shell.
   - The default for `DATABASE_SSLMODE` is `disable`.
4. Start the older release, backend and frontend.

What people notice:

- **People who signed in through the proxy are signed out** within one
  access-token lifetime, and must sign in another way: with OIDC, if it is on, or
  with a password. An account that was created by a JWT sign-in has no password,
  so an owner must set one.
- **Force SSO works only while OIDC is on.** When OIDC is off, it has no effect
  in the older release, and everyone with a password can sign in with it. The
  setting itself stays. If that is not what you want, restrict the network before
  you start the older release.
- Accounts, teams, the sign-in policy and the OIDC settings stay.

### Go back further

For anything older than 0.7.0, **restore a backup that
was made while that release was running**, although this loses every change made
since. Do not go down step by step. Each further step deletes what that migration
added, and some can't rebuild what was there before:

| Going down | What happens |
| --- | --- |
| `000054` | Nothing is undone. Domains whose optional mTLS setting was turned off stay that way. |
| `000053` | Deletes `users.token_version`, the number that ends sessions at logout or after a password change. |
| `000052` | Deletes `streams.ports`, the ports that each stream claims. |
| `000051` | Deletes the listeners of domain templates and domains. Templates get their old TLS mode and ports back only as far as the listeners show them. Domains get the defaults: TLS only, terminate, ports 80 and 443. |
| `000050` | Stops with an error when a rejected L4 route has the same stream, protocol and port as another route. |
| `000049` | Stops with an error while any route belongs to a stream. |

Release 0.6.1 ends at `000052`, so going back to it also undoes `000054` and
`000053`. Release 0.5.0 ends at `000051`, so it loses `streams.ports` as well.
