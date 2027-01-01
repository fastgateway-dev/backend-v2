# Domain entry point: bring your own certificate and DNS

**Date:** 2027-01-01
**Status:** Design approved in brainstorming and grilling
**Repos:** backend-v2 (endpoint), frontend-v2 (display), fastgateway-site (docs)

## Goal

Let another system own a domain's certificate and DNS record while
FastGateway owns the Gateway and routes. The other system drives FastGateway
through the API:

1. It issues the certificate into a Kubernetes TLS Secret it names.
2. It creates the domain through the API, passing that Secret.
3. It reads the domain's load-balancer address from FastGateway.
4. It creates the DNS record pointing at that address.

## What already works (backend-v2 `main`, `76328b6`)

- **DNS is opt-in.** `CreateDomainInput.DNS` is optional and off by default.
  Without it FastGateway never creates or changes a DNS record.
- **The certificate is only a Secret name.** `tlsSecretName` accepts any
  Secret. FastGateway does not check who created it, and a missing Secret is
  only a warning on the create form; the domain is still created.
- **A Secret name is required only when a bound listener terminates TLS**
  (`domainNeedsTLSSecret`). HTTP-only and TLS-passthrough domains need none.
- **Secrets outside `fastgateway-system`** must be in a namespace registered
  on the project. Registering the namespace creates the ReferenceGrant that
  lets the Gateway read the Secret.
- **Renewal needs no FastGateway call** when the other system updates the same
  Secret in place; the Gateway picks the new certificate up by itself.
- **API tokens** already give other systems programmatic access.

## The gap

No API returns a domain's load-balancer address:

- `GET …/domains/:domainId`, `…/yamls` and `…/topology` have no Gateway
  address. Topology addresses are backend addresses.
- `DomainDNSRecord.resolvedTarget` exists only when FastGateway manages DNS.
- `GET …/streams/:streamId/entrypoint` and
  `GET …/domain-templates/:domainTemplateId/entrypoint` read a Gateway's live
  `status.addresses`, but only for streams and templates. A domain on a
  dedicated template gets its own Gateway and load balancer, and nothing
  returns that address.

## Section 1: The endpoint

**Route:** `GET /projects/:projectId/domains/:domainId/entrypoint`

- Read-only. Any project member who can read the domain can call it,
  including with an API token.
- Registered next to `GET …/domains/:domainId`.

**What it reads:** the domain's own Gateway (`domain.K8sGatewayName` in
`domain.Namespace`), live from the project's cluster. Both template types work
the same way: a domain on a merged template still has its own Gateway object,
and its `status.addresses` shows the shared load balancer. It reuses the
stream entry point's Gateway lookup and the `resolveGatewayAddress` /
`recordTypeForAddress` helpers from the DNS code.

**Response when ready:**

```json
{
  "hostname": "api.example.com",
  "ready": true,
  "addresses": [
    { "value": "203.0.113.10", "type": "ip", "recordType": "A" }
  ],
  "mode": "dedicated",
  "status": "active",
  "statusMessage": ""
}
```

- `addresses`: every usable entry of `status.addresses`, in status order, not
  only the first. A dual-stack load balancer gives both an `A` and an `AAAA`.
  Entries with an empty value are skipped, and so are entries whose Gateway
  API `type` is set to anything other than `IPAddress` or `Hostname` (for
  example `NamedAddress`), since DNS cannot point at them.
- `type`: `ip` or `hostname`.
- `recordType`: `A` for IPv4, `AAAA` for IPv6, `CNAME` for a hostname, from
  the same rule the built-in DNS uses (`recordTypeForAddress` in auto mode).
- `mode`: `dedicated` or `shared` (`entrypointMode(template)`), so the caller
  knows whether other domains share the address.
- `status` / `statusMessage`: the domain row's `status` (`pending`, `active`,
  `error`) and message. `ready` depends on addresses alone: a domain whose
  latest update failed still has a working address.

**Not ready:** `200` with `"ready": false` and `"addresses": []`. This covers
a Gateway that does not exist yet and a load balancer with no address yet. The
caller polls until `ready` is true.

**Errors:**

- `404`: unknown domain, or a domain in another project.
- `502`: cluster unreachable, or a Gateway read that fails with anything other
  than NotFound. Never `ready: false`, so the caller can tell "not ready" from
  "could not check", and knows to retry.
- `500`: anything else (a bug or a database failure).
- No cache: every call reads the Gateway live.

**Out of scope:**

- Certificate status (the other system created the Secret and knows).
- Ports (a domain's listeners come from its template).

## Section 2: OpenAPI, frontend and docs

**OpenAPI (backend-v2)**

- Add the endpoint to `docs/openapi/paths/domains.yaml` with a new
  `DomainEntrypoint` schema, including the `ready: false` case.
- Regenerate `cmd/server/openapi.yaml` with `make openapi`;
  `make openapi-check` must pass.

**Frontend (frontend-v2)**

- The domain detail page's "DNS record" section shows a "Point your DNS here"
  box when FastGateway is not managing DNS for the domain. It lists each
  address with its record type, for example `203.0.113.10 (A)`, with a copy
  button.
- No address yet: "Waiting for the load balancer address".
- Cluster unreachable: says so.
- FastGateway-managed DNS: unchanged, since the record already shows its
  target.
- One extra API call in the page's existing load, plus a tested helper that
  decides what to show.

**Site docs (fastgateway-site)**

- New page under `docs/tasks/`: "Bring your own certificate and DNS". It walks
  through the flow in the Goal: the TLS Secret (`kubernetes.io/tls` with
  `tls.crt`, `tls.key`), registering its namespace when it is outside
  `fastgateway-system`, creating the domain with an API token and
  `tlsSecretName` / `tlsSecretNamespace` without `dns`, polling the entry
  point until `ready`, and creating the record with the returned `recordType`.
  It notes that renewing in the same Secret needs no FastGateway call.
- Polling: every 5 seconds for up to 10 minutes; stop early when `status` is
  `error` while `ready` is still false. No webhook or long-poll.
- The bot user: a system admin creates a dedicated user; a project admin
  makes it admin of only the projects the other system manages; someone signs
  in as it once and creates a token with a 90-day expiry, rotated before it
  expires, stored in the other system's secret store. Scoped tokens are a
  possible later feature.
- One linking line each in `concepts/certificates.md` and
  `concepts/dns-management.md`.

## Section 3: Testing, release, order of work

**Backend tests**

- Add `resolveGatewayAddresses` (all addresses) and rebuild
  `resolveGatewayAddress` (first only) on top of it. Both skip non-`IPAddress`
  / non-`Hostname` entries; this also changes built-in DNS and the stream and
  template entry points, each with a test. Existing tests pass unchanged.
- Service table tests:

| Input | Expected |
|---|---|
| Gateway not found | `ready: false`, no addresses |
| Gateway without `status.addresses` | `ready: false` |
| IPv4 | `A` |
| IPv6 | `AAAA` |
| Hostname | `CNAME` |
| IPv4 and IPv6 together | both, in status order |
| Entries with an empty value | skipped |
| Merged template | `mode: shared` |
| Cluster read error | an error, not `ready: false` |
| `NamedAddress` entry | skipped |
| Domain `status: error` with an address | `ready: true`, status reported |

- Handler tests: `200` shape, `404` for a domain in another project, the
  error status when the cluster cannot be read.
- e2e on the kind setup: create a domain through the API, poll the entry point
  until `ready`, and check an IP with `recordType: A` that matches the
  Gateway's `status.addresses`. A second case on a merged template checks
  `mode: shared`. Runs on every compatibility-matrix arm.
- `fastgateway-backend-verify`: build, all tests, e2e build, mocks check,
  `openapi-check`.

**Frontend tests**

- Unit tests for the display helper: ready with addresses, waiting, cluster
  error, hidden when FastGateway manages the record.
- `fastgateway-frontend-verify`. No page-level tests.

**Release:** no migration, no chart value, no change to existing responses.
Ships in the next minor release; the notes get one line linking the new docs
page.

**Order of work**

1. backend-v2 PR: endpoint, OpenAPI, unit and e2e tests.
2. frontend-v2 PR: the "Point your DNS here" box (needs the endpoint).
3. Site docs, committed at release time.

Each PR waits for the owner's merge.

## Known gap, out of scope

Built-in DNS (`DNSRecordService`) reads the Gateway through the control-plane
client: the backend's own cluster, in its single fixed namespace, not the
project's cluster at `domain.Namespace`. It only gets an address when the
project's cluster is the one FastGateway runs in and the domain is in that
namespace. The new endpoint reads the right cluster and namespace. Fixing
built-in DNS is a separate PR after this one, reusing the new helper.

## Decisions log (grilling, 2027-01-01)

1. The other system uses a dedicated bot user's API token; no scoped tokens.
2. The response adds `status` and `statusMessage`.
3. Cluster read failures return `502`; other failures `500`.
4. `NamedAddress` and other non-IP/hostname entries are skipped in both
   helpers.
5. Documented polling only (5 s, up to 10 min); no webhook.
6. No cache.
7. Built-in DNS's wrong-cluster lookup is out of scope, fixed separately.
8. `ready` depends on addresses alone; `status` is reported beside it.
9. The docs recommend a 90-day expiring bot token.
10. The skip also applies to stream and template entry points, with a test.
11. The built-in DNS fix starts after this work lands.
