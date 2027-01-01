# auth-proxy

A small stand-in for an access proxy such as Teleport, used to try FastGateway's
[proxy JWT sign-in](../../../docs/proxy-jwt-sign-in.md).

**It is for tests only.** It checks nobody. Anyone who reaches it can choose who
they are. Never use it with real data, and never put it on a shared network.

It forwards every request to an upstream (the frontend) and adds a signed JWT
like Teleport's. It serves the matching public key over HTTPS.

## Run it

```bash
cd e2e/servers/auth-proxy
go run . -ca-out /tmp/auth-proxy-ca.pem
```

| Flag | Default | Meaning |
| --- | --- | --- |
| `-listen` | `127.0.0.1:8090` | The proxy. Open this in the browser. |
| `-jwks-listen` | `:8443` | HTTPS, serves only `/.well-known/jwks.json`. |
| `-upstream` | `http://localhost:3000` | Where requests go. |
| `-header` | `Teleport-Jwt-Assertion` | The header that gets the JWT. |
| `-issuer` | `example-cluster` | The `iss` claim. |
| `-audience` | `http://localhost:3000` | The `aud` claim. |
| `-ttl` | `1h` | How long a JWT is valid. |
| `-ca-out` | none | File for the CA certificate. The private key is never written. |

The JWKS listener is on all interfaces so that a container can reach it. It
serves only public keys.

Each start makes a new CA and a new signing key. Restart the backend after you
restart the proxy, so that it trusts the new CA.

## Change the person and the key

The proxy starts with no person, so it sends no header.

```bash
# Sign requests as this person. Write a "+" in the name as %2B.
curl -X POST 'http://127.0.0.1:8090/__proxy/identity?username=ana@example.com'

# Stop sending the header.
curl -X POST 'http://127.0.0.1:8090/__proxy/identity?username='

# Use a new signing key. The JWKS then holds only the new key.
curl -X POST http://127.0.0.1:8090/__proxy/rotate
```

Any value is accepted as the username, so you can also test one that is not an
email.

The backend fetches keys at most once in 30 seconds for an unknown key. Right
after a rotation it can answer "can't check your sign-in" for that long.

## Run the backend against it

Run the backend in a **Linux container** with `SSL_CERT_FILE` set to the CA file.
Go on macOS ignores that variable, so a backend that runs directly on macOS does
not trust the proxy's certificate.

Give the container these options, next to its usual settings:

```bash
-v /tmp/auth-proxy-ca.pem:/etc/auth-proxy-ca.pem:ro
-e SSL_CERT_FILE=/etc/auth-proxy-ca.pem
--add-host=host.docker.internal:host-gateway   # needed on Linux hosts
```

The certificate is valid for `localhost` and `host.docker.internal`.

Then set up JWT sign-in in FastGateway:

| Field | Value |
| --- | --- |
| Header | `Teleport-Jwt-Assertion` |
| Issuer | `example-cluster` |
| Audience | `http://localhost:3000` |
| JWKS URL | `https://host.docker.internal:8443/.well-known/jwks.json` |
| Email claim | `username` |

Open `http://127.0.0.1:8090` to come in through the proxy.

## Run its tests

This folder is its own Go module, so `go test ./...` at the repository root does
not include it. Run:

```bash
cd e2e/servers/auth-proxy
go test -race ./...
```
