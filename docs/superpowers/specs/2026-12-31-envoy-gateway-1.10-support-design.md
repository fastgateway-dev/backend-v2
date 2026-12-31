# Envoy Gateway 1.10 support

Date: 2026-12-31
Status: approved design, not yet implemented
Target release: FastGateway v0.7.0 (backend-v2, frontend-v2), helm chart 1.6.0

## Goal

Support Envoy Gateway (EG) 1.10, fix what EG 1.10 breaks or deprecates, and ship four features that EG 1.10 makes possible.

In scope:

1. Add the tested pair EG 1.10.1 + Gateway API 1.6.1, and drop EG 1.6.
2. Fix four items that EG 1.10 breaks or deprecates.
3. New features: health check options, a Retry-After toggle, CORS origin regexes, and client IP rules on TCP and UDP stream routes.
4. Release notes and docs.

Out of scope:

- **Gateway API 1.7.** No EG release uses it yet. EG 1.10.1 and 1.9.5 both pin `sigs.k8s.io/gateway-api v1.6.1`. Gateway API 1.7 support waits for EG 1.11.
- **Re-applying resources nobody redeploys,** so that old field names leave the cluster. This belongs to the EG 1.11 work, when the old names are removed.
- **Pulling the route page sections into shared components.** The create and edit pages each hold about 25 pieces of state for these sections, so extracting them is its own refactor.
- **Other EG 1.10 features,** such as gRPC-JSON transcoding, HTTP/3 to backends and the OIDC logout redirect. Each can be a later feature.
- **Bumping tested patches on older lines,** for example 1.9.1 to 1.9.5. Support is checked per minor version, so the bump changes nothing.

## Background

Upstream compatibility, from the Envoy Gateway compatibility matrix:

| EG | Gateway API | Kubernetes | End of life |
|---|---|---|---|
| 1.10 | 1.6.1 | 1.34–1.37 | 2027-05-05 |
| 1.9 | 1.6.1 | 1.33–1.36 | |
| 1.8 | 1.5.1 | 1.32–1.35 | 2026-11 |
| 1.7 | 1.4.1 | 1.32–1.35 | 2026-08 |
| 1.6 | 1.4.1 | 1.30–1.33 | 2026-05 |

FastGateway treats a pair as supported when its major.minor matches a tested pair (`ClassifyVersionPair` in `internal/services/compatibility.go`). A pair that isn't listed shows "untested" in the project version bar. Nothing is blocked.

Kubernetes 1.35 falls inside the range of every EG version from 1.7 to 1.10. EG 1.6 needs 1.33 or older, so keeping it would need a second CI cluster.

## 1. Version support and CI

### Supported pairs

In `internal/services/compatibility.go`:

- Add `{EnvoyGateway: "1.10.1", GatewayAPI: "1.6.1"}` at the head of `SupportedVersionPairs`.
- Remove `{EnvoyGateway: "1.6.2", GatewayAPI: "1.4.1"}`.
- Keep the 1.7, 1.8 and 1.9 pairs.

Clusters still on EG 1.6 show "untested" after the upgrade.

### CI

| Workflow | Change |
|---|---|
| `main.yml`, `e2e.yml` (push and PR smoke test) | Default pair becomes EG 1.10.1 + Gateway API 1.6.1 |
| `e2e-compatibility.yml` (manual matrix) | Drop the 1.6.6 arms and add a 1.10.1 + 1.6.1 arm. The matrix becomes 1.7.5, 1.8.4, 1.9.1 and 1.10.1. Both matrix lists in the file change. |
| `e2e.yml`, `e2e-compatibility.yml`, `e2e-certificate.yml` | Move kind from v0.29.0 to v0.33.0. Create the cluster with `--image kindest/node:v1.35.8@sha256:07b2536e30b803ed61d1677a79df6115f798ce64c80f9e22f6ed45afd09323c0`. The kind v0.33 default node is Kubernetes 1.37, which EG 1.7–1.9 don't support. |

Commit `0f626ed` ("ci: bump e2e to Envoy Gateway 1.9.1 / Gateway API 1.6.1") is the pattern to follow.

### Go module

`sigs.k8s.io/gateway-api` stays at v1.6.1, the version EG 1.10 itself uses. There is no Go or client-go bump.

### Tests and docs that list versions

- `e2e/harness/version_test.go`, `internal/capabilities/capabilities_test.go`, `capability_service_test.go` and `compatibility_test.go` get the new list.
- `fastgateway-site/fastgateway.dev/docs/getting-started/compatibility-matrix.md` gets rows for v0.7.0: EG 1.7.5, 1.8.4, 1.9.1 and 1.10.1. Rows for older FastGateway releases keep EG 1.6.
- The helm chart README gets a line naming the supported EG versions.

## 2. Must-fix items

### 2.1 Optional mTLS with SAN or certificate-hash matchers

On EG 1.10, a ClientTrafficPolicy with `clientValidation.optional: true` and SAN or certificate-hash matchers requires a client certificate anyway. "Optional" was never true in that combination.

- **API.** The domain settings update returns 400 when `mtls.optional` is true and `subjectAltNames` or `certificateHashes` are set. This applies on every EG version.
- **Saved domains.** Migration `000054` sets `mtls.optional` to false in `client_traffic_policies.config` for every row where it is true and `sanWhitelist` or `hashWhitelist` is non-empty. The down migration does nothing, because the original values can't be recovered. The UI then shows what Envoy enforces.
- **Backstop.** The domainplan ClientTrafficPolicy builder also renders `optional: false` for that combination and logs a warning, in case a row escapes the migration.
- **UI.** The domain settings page disables the "optional" checkbox while matchers are set, with help text explaining why.
- **Field choice.** Keep `optional`. The newer `mode` field doesn't exist in the EG 1.7 CRDs.

### 2.2 Deprecated field names

EG 1.10 warns on three fields that EG 1.11 removes. Their replacements already exist in the EG 1.7 CRDs, so the builders switch on every version:

| Now | Becomes | Builder |
|---|---|---|
| `targetRef: {…}` | `targetRefs: [{…}]` | SecurityPolicy, ClientTrafficPolicy, BackendTrafficPolicy (`internal/kubernetes/*.go`) |
| `enableProxyProtocol: true` | `proxyProtocol: {}` | ClientTrafficPolicy |
| consistent hash `header: {name}` | `headers: [{name}]` | BackendTrafficPolicy, for routes and domains |

Policy applies use Get then Update, which replaces the whole spec. The old field disappears when a resource is next deployed. Resources nobody redeploys keep the old field, which on EG 1.10 only causes a warning.

Code that reads these fields back from the cluster, if any, must accept both names.

### 2.3 OIDC issuer must be https

EG 1.10 rejects an OIDC issuer that isn't `https`.

- When the cluster runs EG 1.10 or later (`eg110StrictValidation`, see 3.1), route validation requires the issuer to match EG's own CRD pattern, `^https://[^/?#@]+(/[^?#]*)?$`. That rules out `http`, a query, a fragment and `user@`.
- Older clusters keep accepting `http` issuers. Teams running an in-cluster IdP such as Keycloak at `http://…svc` can still save routes there.
- Routes already saved with an `http` issuer fail to deploy once the cluster moves to EG 1.10. The release notes say so.

### 2.4 Lua strict validation

EG 1.10 validates Lua in a strict sandbox. Scripts that use `getfenv`, `setfenv`, `newproxy` or `module` are rejected.

- When `eg110StrictValidation` is on, route and domain validation reject inline scripts that reference those globals. The error names the global.
- The check matches whole identifiers outside comments and strings, so a variable named `module_name` passes.
- Older clusters keep accepting these scripts.
- Not checked:
  - **`io` and `os` access.** It fails only if the script runs that code during EG's validation, which text matching can't predict. The release notes explain it.
  - **Scripts from a ConfigMap or Secret** (`ValueRef`). They can't be read before deploy.

## 3. Version gating and the HTTP-side features

### 3.1 Capabilities

Add four entries to the registry in `internal/capabilities/capabilities.go`:

| Capability | Condition | Exposed | When version unknown |
|---|---|---|---|
| `healthCheckOptions` | EG ≥ 1.10 | yes | false |
| `rateLimitRetryAfterToggle` | EG ≥ 1.10 | yes | false |
| `corsOriginRegex` | EG ≥ 1.10 | yes | false |
| `udpClientIPRules` | EG ≥ 1.10 | yes | false |
| `eg110StrictValidation` | EG ≥ 1.10 | no | false |

- **Unknown version means off.** Existing capabilities default to true. These default to false, because an older EG API server would quietly drop the field and the user would think it was set. For `eg110StrictValidation`, off means the stricter OIDC and Lua checks don't run. If the cluster really runs EG 1.10, EG rejects those values itself.
- **Four named capabilities** rather than one, so the frontend checks read clearly and one feature can move to a different version later.
- **Exposed.** `GET /projects/:id/capabilities` (`internal/handlers/project_handler.go`) returns each feature capability as a boolean next to `rateLimitAvailable` and `streamAvailable`: `healthCheckOptionsAvailable`, `retryAfterToggleAvailable`, `corsOriginRegexAvailable`, `udpClientIPRulesAvailable`. It also returns `envoyGatewayVersionKnown`, so the frontend can tell "too old" from "unknown".
- **Enforced at submit, for new or changed values only.** Route create and update, domain settings update and stream route create and update return 400 when a gated value is new or changed and its capability is false.
  - "Changed" is measured against the stored row: the route's stored policies and config, or the domain's stored settings.
  - A create has nothing stored, so any gated value is rejected.
  - An unchanged gated value passes, so an unrelated edit on a downgraded or undetected cluster still saves.
  - Rollback resubmits an old version as a normal update, so it follows the same rule with no exception.
  - The message names the field and says it needs Envoy Gateway 1.10 or later.
- **Frontend.** `ProjectCapabilities` (`types/index.ts`) gains the booleans. While a capability is off, its fields are shown greyed out with a note, not hidden:
  - "Needs Envoy Gateway 1.10" when the cluster is older.
  - "Couldn't detect the Envoy Gateway version" when the version is unknown, pointing to the version bar.
- **Detail views.** Route detail pages, the stream route detail view and the approval diff show the new values, so a reviewer can see an IP deny list before approving.
- **AI prompts.** The import and chat prompts describe the new fields with an "Envoy Gateway 1.10 or later only" note. They stay fixed text, and the normal check rejects the fields on older clusters.

### 3.2 Health check options

For HTTP and gRPC routes, on the route BackendTrafficPolicy.

Model (`internal/models/backend_traffic_policy.go`):

- `ActiveHealthCheckConfig.DisableConnectionReuse *bool`, rendered as `healthCheck.active.disableConnectionReuse`.
- `HTTPActiveHealthCheckConfig.Protocol *string`, one of `Auto`, `HTTP1`, `HTTP2`. Rendered as `healthCheck.active.http.protocol`.
- `GRPCActiveHealthCheckConfig.Hostname *string`, rendered as `healthCheck.active.grpc.hostname`.

Validation:

- `protocol` only when the type is HTTP. `hostname` only when the type is gRPC.
- `hostname` must be a valid DNS name of at most 253 characters.
- All three are gated by `healthCheckOptions`.

The builder (`internal/kubernetes/backendtrafficpolicy.go`) writes each field only when it is set, so existing output doesn't change.

Frontend: three inputs in the route health check section, on both the create and edit pages. They are a "Connection reuse" checkbox, a "Protocol" select under HTTP, and a "Hostname" input under gRPC.

L4 routes are left out. Their health check form is TCP-only, and none of these options apply there.

### 3.3 Retry-After toggle

EG 1.10 adds a `Retry-After` header to rate-limited 429 responses.

- `DomainSettingsConfig` gains `headers.disableRetryAfterHeader *bool`, gated by `rateLimitRetryAfterToggle`.
- The ClientTrafficPolicy builder adds `disableRetryAfterHeader: true` to `spec.headers`, the map that also holds `xForwardedClientCert`. It writes the field only when it is true.
- The domainplan builder only creates that headers block today when mTLS is on, for XFCC. Retry-After must set it on its own, and must merge with XFCC when both are set.
- UI: a new "Headers" sub-section in the domain settings "Client Settings" accordion, with one checkbox. The help text says it only affects routes that use rate limiting.

### 3.4 CORS origin regexes

- `CORSConfig` (`internal/models/security_policy.go`) gains `AllowOriginRegexes []string`, rendered as `cors.allowOriginRegexes`.
- Validation for each entry:
  - 1 to 1024 characters
  - compiles with Go `regexp`, the same RE2 syntax Envoy uses
  - doesn't use `\C`
  - doesn't match the literal string `*`, which EG rejects
- Gated by `corsOriginRegex`.
- Both SecurityPolicy build paths, general mode and client mode, include the field.
- UI: an "Allowed origin regexes" input under Allowed Origins, on both route pages.

### 3.5 Other updates

- Regenerate `cmd/server/openapi.yaml` and the API docs for the new fields.
- The AI import prompt schema gets the health check and CORS fields.

## 4. Client IP rules on stream routes

### Model

`RouteConfig` gains:

```go
ClientIPRules *L4ClientIPRules `json:"clientIPRules,omitempty"`

type L4ClientIPRules struct {
    Allow []string `json:"allow,omitempty"` // CIDRs
    Deny  []string `json:"deny,omitempty"`  // CIDRs
}
```

Route config is stored as JSONB, so no migration is needed. HTTP and gRPC routes reject the field. They already have IP allowlists through client attachments.

### Resource

Each L4 route with rules gets one SecurityPolicy that targets its TCPRoute or UDPRoute. It uses the same naming and `fastgateway.dev/route-id` and `app.kubernetes.io/managed-by` labels as HTTP route SecurityPolicies.

```yaml
spec:
  targetRefs:
    - group: gateway.networking.k8s.io
      kind: TCPRoute          # or UDPRoute
      name: <route k8s name>
  authorization:
    defaultAction: Deny      # Allow when the allow list is empty
    rules:
      - action: Deny
        principal:
          clientCIDRs: [<deny list>]
      - action: Allow
        principal:
          clientCIDRs: [<allow list>]
```

- The deny rule comes first. Rules are matched in order, so the deny list can carve exceptions out of the allow list.
- A rule whose list is empty is left out.
- A deny-only config uses `defaultAction: Allow` and blocks only the denied ranges.

### Deploy path

In `deployL4` (`internal/services/route_deploy_service.go`), after the TCPRoute or UDPRoute and next to the BackendTrafficPolicy:

- **Rules set:** create or update the SecurityPolicy.
- **Rules removed on update:** delete the SecurityPolicy. NotFound counts as success.
- **Route delete:** delete the SecurityPolicy along with the BackendTrafficPolicy. A failure other than NotFound returns `ErrClusterCleanup` and keeps the row, so the delete can be retried. This follows the fail-closed rule from `d09fd8d`.
- **Apply failures** return an error, the same as the BackendTrafficPolicy today.

The L4 route YAML preview includes the SecurityPolicy.

### Validation

- Each entry is a valid IPv4 or IPv6 CIDR (`netip.ParsePrefix`). A bare IP becomes `/32` or `/128`. The stored value is the normalized form.
- At most 100 entries per list, with no duplicates.
- An entry can't appear in both lists.

### Version gating

- **TCP:** no extra check. Streams themselves need EG 1.8 (`CapStreams`), and the SecurityPolicy CRD accepts TCPRoute as a target from EG 1.7.
- **UDP:** gated by `udpClientIPRules`. Without it, submit returns 400 and the frontend hides the section for UDP.

### Frontend

- `components/streams/L4RouteForm.tsx` gets a "Client IP rules" section with "Allowed CIDRs" and "Denied CIDRs" inputs.
- `lib/utils/l4route.ts`: `L4PolicyForm` gains the two lists. `buildCreateInput` and `buildUpdateInput` send them, and `policyCapabilities(protocol)` decides whether the section shows for UDP.

### Limitation for the docs

Envoy checks the IP of the direct peer. If a cloud load balancer in front of the Gateway rewrites source IPs, every connection looks like it comes from the load balancer. The docs say to use `externalTrafficPolicy: Local` or proxy protocol.

## 5. Testing

### Backend unit tests

- **Builders.** Golden files cover:
  - `targetRefs`, `proxyProtocol` and consistent-hash `headers`
  - the health check options
  - `disableRetryAfterHeader`, merged with `xForwardedClientCert`
  - `allowOriginRegexes` in general and client mode
  - the L4 SecurityPolicy in deny-only, allow-only and both cases, for TCP and UDP
- **Validation.** Table tests cover:
  - optional mTLS with SAN and with certificate hashes
  - `http`, unparseable and host-less OIDC issuers
  - each Lua global, plus identifiers that only contain one (`module_name`) and globals inside comments
  - CIDR parsing, normalization, duplicates, an entry in both lists, and the 100-entry limit
  - regex length, `\C`, invalid syntax and a pattern that matches `*`
  - `protocol` and `hostname` sent with the wrong health check type
- **Capabilities.** The EG 1.9, 1.10 and unknown cases for each new capability. A 400 test for each gated field with its capability off.
- **Deploy path.** With the mock applier: the L4 SecurityPolicy created, updated, deleted when rules are removed, deleted with the route, and a failed delete that keeps the row.
- **Gate.** `fastgateway-backend-verify`: build, tests, e2e build, and the mocks and OpenAPI regenerate-and-check.

### E2E on kind (Kubernetes 1.35.8)

- Health check options, the Retry-After toggle and CORS regex each get a case that skips below EG 1.10, using `ENVOY_GATEWAY_VERSION`.
- **IP rule cases.** Behind cloud-provider-kind, the source IP Envoy sees can't be predicted, so the cases never need it:
  1. Denying `0.0.0.0/0` refuses the connection.
  2. Allowing only `192.0.2.0/24`, a documentation range nothing uses, refuses it.
  3. Allowing `0.0.0.0/0` lets it through.
- TCP runs these on every arm that runs the stream suite (EG 1.8 and later). UDP runs them on the EG 1.10 arm only.
- cloud-provider-kind stays at 0.11.1 unless CI shows it needs a bump.
- The full compatibility matrix (EG 1.7.5, 1.8.4, 1.9.1, 1.10.1) runs once before release.

### Frontend

- Type, API and form changes on both route pages, the domain settings page and `L4RouteForm`.
- Unit tests for the payload builders: `buildHealthCheck`, `buildCORS`, `buildSettingsInput` and `l4route.ts`.
- Gate: `fastgateway-frontend-verify`.

## 6. Release notes (v0.7.0, chart 1.6.0)

A minor release, because it ships new features.

**Supported versions.** EG 1.7–1.10 with Gateway API 1.4–1.6. EG 1.6 now shows "untested".

**When you upgrade the cluster to EG 1.10:**

- Rate-limited 429 responses include `Retry-After`. The new domain setting turns it off.
- HTTP health checks follow the backend's protocol, so gRPC and h2c backends get HTTP/2 health checks. Set the health check protocol to HTTP1 for the old behavior.
- Health check durations of `0s` are rejected.
- OIDC users sign in once more, because EG 1.10 changes how the session cookie is encrypted.
- Lua scripts using `getfenv`, `setfenv`, `newproxy` or `module` are rejected. Scripts that touch `io` or `os` fail if that code runs while EG validates them.
- After a JWT change, connections opened before it can briefly get 403s.
- Routes saved with an `http` OIDC issuer fail to deploy, and FastGateway rejects new ones.

**Changes on every EG version:**

- Optional mTLS combined with SAN or certificate-hash matchers is rejected. A database migration turns existing domains with that combination to "required", which is how Envoy already treated them.
- Policies use `targetRefs`, `proxyProtocol` and consistent-hash `headers`. Existing resources switch when they are next deployed.

**New features (EG 1.10 or later, except TCP IP rules):**

- Health check options: connection reuse, HTTP protocol and gRPC hostname.
- A domain setting to turn off the `Retry-After` header.
- CORS origin regexes.
- Client IP allow and deny lists on stream routes. TCP works wherever streams do (EG 1.8 and later), and UDP needs EG 1.10.

**Docs:** the site compatibility matrix, a page for each feature, and the load-balancer note for L4 IP rules.

## 7. Order of work

1. Backend, on `feat/envoy-gateway-1.10` off `main` (`d09fd8d`), in its own worktree:
   1. Version pairs, CI and version tests
   2. The four must-fix items
   3. Capabilities and the capabilities endpoint
   4. Health check options, Retry-After toggle and CORS regex
   5. L4 client IP rules
   6. OpenAPI and docs
   The backend lands as one GitHub PR with one commit per step, so CI runs the EG 1.10.1 smoke test before it reaches `main`.
2. Frontend, on its own branch and its own GitHub PR, once the backend API is fixed.
3. Run the full compatibility matrix, then release the backend, frontend and helm chart, and update the site matrix. The helm chart and site docs are committed at release time, as in earlier releases. The chart doesn't bundle Envoy Gateway, so it only gets version bumps and a README line.

## Decisions log

Settled in review on 2026-12-31:

| # | Decision |
|---|---|
| 1 | Health check `protocol` stays unset by default and follows upstream. |
| 2 | Saved optional-mTLS-plus-matchers domains are fixed by a one-way migration, with a render-time backstop. |
| 3 | The https OIDC issuer rule applies only on EG ≥ 1.10, using EG's exact pattern. |
| 4 | Gated fields are greyed out with a note, not hidden. |
| 5 | Only new or changed gated values are rejected; unchanged ones pass. |
| 6 | Four named feature capabilities, plus one hidden `eg110StrictValidation`. |
| 7 | Backend and frontend each land as a GitHub PR. |
| 8 | The mTLS migration's down migration does nothing. |
| 9 | "Unchanged" is measured against the stored row; a create rejects any gated value. |
| 10 | Two notes: "Needs Envoy Gateway 1.10" and "Couldn't detect the Envoy Gateway version". |
| 11 | The hidden strict-validation capability is off when the version is unknown. |
| 12 | IP rule e2e uses deny-all, allow-unused-range and allow-all cases. |
| 13 | cloud-provider-kind stays at 0.11.1 unless CI needs a bump. |
| 14 | Helm chart and site docs are committed at release time. |
| 15 | Rollback follows the normal gating rule. |
| 16 | Detail pages and the approval diff show the new values. |
| 17 | AI prompts stay fixed, with an "EG 1.10 or later only" note. |
