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
- **Auto-register**. When it is on, a person with no account gets one, with the
  role `user`. They see nothing until they join a team. When it is off, create
  accounts before people sign in.
- **Force SSO** is optional. It stops password sign-in for everyone it covers,
  except owners. It does nothing until OIDC or JWT sign-in is on. When it starts,
  it ends the current sessions of the people it covers.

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
| `unreachable` | No connection to the JWKS URL. | Check the address, DNS, firewall and certificate, from the backend's side. A fetch stops after 5 seconds. Redirects must stay on HTTPS. |
| `bad_status` | The server did not answer `200`. | Check the path of the URL. |
| `bad_format` | The answer is not a key list, or is larger than 1 MiB. | Check that the URL ends with the JWKS path, not a login page. |
| `no_keys` | The list has no public signing key. | Check that you use the proxy's JWT keys. |

## 4. Turn it on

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

- Keys that FastGateway already has keep working.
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
| "Can't check your sign-in" | Keys or the database are unavailable. | Run **Test** for the key error. Check the server log. |

The server log names the failed check only when a request has a provider's
header. A request without one is not logged, and nothing is logged while JWT
sign-in is off. **Test** shows `no_header` for a request without the header. A
wrong header name is the usual cause.
