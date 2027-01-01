# Domain Entry Point (backend) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Add `GET /projects/:projectId/domains/:domainId/entrypoint`, which returns a domain's load-balancer addresses so another system can create its DNS record.

**Architecture:** A new read-only `DomainEntrypointService` reads the domain row, its template (for `mode`) and the domain's own Gateway from the project's cluster through the existing `GatewayStatusReader`. A new `DomainEntrypointHandler` serves it. The address helper in `gateway_address.go` gains an all-addresses variant that the first-address helper is rebuilt on.

**Tech Stack:** Go, gin, testify + mockery mocks, Kubernetes dynamic client (unstructured), OpenAPI sources under `docs/openapi/`.

**Spec:** `docs/superpowers/specs/2027-01-01-domain-entrypoint-design.md`

## Global Constraints

- Route: `GET /projects/:projectId/domains/:domainId/entrypoint`, registered in the `domains` group in `cmd/server/main.go` next to `domains.GET("/:domainId", …)`. Read access only (the group's `RequireProjectAccess`); no admin check.
- Response JSON keys, exactly: `hostname`, `ready`, `addresses` (array, never `null`), `mode`, `status`, `statusMessage` (omitempty). Each address: `value`, `type` (`ip` | `hostname`), `recordType` (`A` | `AAAA` | `CNAME`).
- `mode` is `shared` if and only if the template has `MergeGateways`; otherwise `dedicated` (reuse `entrypointMode`).
- `ready` is `len(addresses) > 0`, independent of `status`.
- Not ready (Gateway NotFound, no `status.addresses`, or empty `K8sGatewayName`): `200` with `ready: false`, `addresses: []`.
- Status codes: `404` unknown domain or domain of another project; `502` Gateway read failure other than NotFound; `500` anything else.
- Address entries are skipped when `value` is empty, or when `type` is present and not `IPAddress` or `Hostname`. This applies to both `resolveGatewayAddresses` and `resolveGatewayAddress`.
- No cache. No change to existing responses. No migration.
- Verify gate: `go build ./...`, `go test ./... -count=1`, `go build -tags e2e ./...`, `make mocks && make mocks-check`, `make openapi && make openapi-check`.
- Commits end with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`. Never push.

## Review Focus

1. A domain of another project must be `404`, never its addresses. (`GET …/domains/:domainId` today does not check the project; this endpoint must.)
2. A cluster read failure must never look like `ready: false`.
3. `addresses` must serialize as `[]`, not `null`, when not ready.
4. A domain that has no Gateway name yet must not call the cluster.
5. The first-address helper's existing callers (built-in DNS, stream and template entry points) keep their behavior for `IPAddress`/`Hostname` entries.

---

### Task 1: All-addresses helper with the type filter

**Files:**
- Modify: `internal/services/gateway_address.go`
- Test: `internal/services/gateway_address_test.go`, `internal/services/stream_view_test.go` (or the file holding the stream entry-point address tests)

**Interfaces:**
- Produces: `func resolveGatewayAddresses(obj *unstructured.Unstructured) []GatewayAddress` (status order, filtered, never nil). `resolveGatewayAddress(obj) (GatewayAddress, bool)` returns its first element.

- [ ] **Step 1: Write failing tests** in `gateway_address_test.go`, using the existing `gw(...)` builder (extend it to take several entries if it takes one):
  - `TestResolveGatewayAddresses_DualStack`: entries `{IPAddress, 203.0.113.5}`, `{IPAddress, 2001:db8::5}` → two addresses, both `Kind: "ip"`, in that order.
  - `TestResolveGatewayAddresses_SkipsNamedAndEmpty`: entries `{NamedAddress, my-lb}`, `{IPAddress, ""}`, `{Hostname, lb.example.net}` → exactly one, `lb.example.net`, `Kind: "hostname"`.
  - `TestResolveGatewayAddresses_UntypedEntryKept`: entry with no `type`, value `203.0.113.7` → one `ip` address.
  - `TestResolveGatewayAddresses_NoStatus`: no `status.addresses` → empty non-nil slice.
  - `TestResolveGatewayAddress_SkipsNamedAddress`: entries `{NamedAddress, my-lb}`, `{IPAddress, 203.0.113.5}` → `203.0.113.5`, ok.
  - In the stream entry-point tests: one test where the stream's Gateway status has only a `NamedAddress` entry → `Address == ""`.
- [ ] **Step 2: Run** `go test ./internal/services -run 'ResolveGatewayAddress|Entrypoint' -count=1`. Expected: the new tests fail (undefined function, or the NamedAddress value returned).
- [ ] **Step 3: Implement** `resolveGatewayAddresses` and rebuild `resolveGatewayAddress` on it. Kind inference stays `net.ParseIP(value) != nil` → `ip`, else `hostname`.
- [ ] **Step 4: Run** `go test ./internal/services -count=1`. Expected: PASS, including every existing DNS and stream test unchanged.
- [ ] **Step 5: Commit** `feat(services): read every Gateway address and skip named addresses`.

### Task 2: DomainEntrypointService

**Files:**
- Create: `internal/services/domain_entrypoint.go`
- Test: `internal/services/domain_entrypoint_test.go`

**Interfaces:**
- Consumes: `resolveGatewayAddresses` (Task 1); `recordTypeForAddress(addr, "")`; `entrypointMode(tmpl)`; `GatewayStatusReader`; `StreamTemplateReader`; `ErrDomainNotFound`.
- Produces:

```go
var ErrGatewayReadFailed = errors.New("failed to read the domain's Gateway from the cluster")

type DomainEntrypointAddress struct {
	Value      string `json:"value"`
	Type       string `json:"type"`       // "ip" | "hostname"
	RecordType string `json:"recordType"` // "A" | "AAAA" | "CNAME"
}

type DomainEntrypoint struct {
	Hostname      string                    `json:"hostname"`
	Ready         bool                      `json:"ready"`
	Addresses     []DomainEntrypointAddress `json:"addresses"`
	Mode          string                    `json:"mode"`
	Status        models.DomainStatus       `json:"status"`
	StatusMessage string                    `json:"statusMessage,omitempty"`
}

type DomainEntrypointDomainReader interface {
	GetByID(id uuid.UUID) (*models.Domain, error)
}

type DomainEntrypointServiceDeps struct {
	Domains   DomainEntrypointDomainReader
	Templates StreamTemplateReader
	Gateways  GatewayStatusReader
}

func NewDomainEntrypointService(deps DomainEntrypointServiceDeps) *DomainEntrypointService // panics on a nil dep, like NewStreamViewService
func (s *DomainEntrypointService) Entrypoint(ctx context.Context, projectID, domainID uuid.UUID) (*DomainEntrypoint, error)
```

Rules for `Entrypoint`:
- `gorm.ErrRecordNotFound` from `GetByID`, or `domain.ProjectID != projectID` → `ErrDomainNotFound`. Other repo errors are returned wrapped (→ 500).
- `DomainTemplateID == nil` → `mode: dedicated`; otherwise the template's `entrypointMode`. A template read error is returned wrapped (→ 500).
- `K8sGatewayName == ""` → not ready, no Gateway read.
- `GetGateway` NotFound (`k8serrors.IsNotFound`) → not ready. Any other error → `fmt.Errorf("%w: %v", ErrGatewayReadFailed, err)`.

- [ ] **Step 1: Write failing table tests** with `mocks` for the three deps (they exist after `make mocks`; generate them in this task). One case per row:

| Case | Expected |
|---|---|
| Domain not found (`gorm.ErrRecordNotFound`) | `ErrDomainNotFound` |
| Domain of another project | `ErrDomainNotFound`, `GetGateway` not called |
| Empty `K8sGatewayName` | `ready: false`, `addresses: []`, `GetGateway` not called |
| Gateway NotFound | `ready: false` |
| Gateway without `status.addresses` | `ready: false` |
| IPv4 | one address, `ip`, `A` |
| IPv6 | `ip`, `AAAA` |
| Hostname | `hostname`, `CNAME` |
| IPv4 + IPv6 | both, status order |
| `NamedAddress` only | `ready: false` |
| Merged template | `mode: shared` |
| Nil template ID | `mode: dedicated` |
| Domain `status: error`, message set, with an address | `ready: true`, `status: error`, message copied |
| `GetGateway` returns a non-NotFound error | `errors.Is(err, ErrGatewayReadFailed)` |

Also assert `hostname` is the domain's hostname, and that a not-ready result marshals `"addresses":[]`.
- [ ] **Step 2: Run** `go test ./internal/services -run DomainEntrypoint -count=1`. Expected: FAIL (undefined).
- [ ] **Step 3: Implement** in `domain_entrypoint.go`.
- [ ] **Step 4: Run** `make mocks && make mocks-check`, then `go test ./internal/services -count=1`. Expected: PASS, mocks clean.
- [ ] **Step 5: Commit** `feat(services): domain entry point service` with the regenerated `internal/mocks/*`.

### Task 3: Handler, route, wiring and OpenAPI

**Files:**
- Create: `internal/handlers/domain_entrypoint_handler.go`
- Modify: `internal/handlers/service_interfaces.go`, `cmd/server/main.go`, `docs/openapi/paths/domains.yaml`, `docs/openapi/schemas/domain.yaml`, `docs/openapi/openapi.yaml`, generated `cmd/server/openapi.yaml`
- Test: `internal/handlers/domain_entrypoint_handler_test.go`

**Interfaces:**
- Consumes: `services.DomainEntrypointService.Entrypoint`, `services.ErrDomainNotFound`, `services.ErrGatewayReadFailed`.
- Produces:
  - `type DomainEntrypointServiceInterface interface { Entrypoint(ctx context.Context, projectID, domainID uuid.UUID) (*services.DomainEntrypoint, error) }` in `service_interfaces.go`.
  - `func NewDomainEntrypointHandler(svc DomainEntrypointServiceInterface) *DomainEntrypointHandler` and `func (h *DomainEntrypointHandler) Get(c *gin.Context)`.
  - main.go: `domainEntrypointService := services.NewDomainEntrypointService(services.DomainEntrypointServiceDeps{Domains: domainRepo, Templates: domainTemplateRepo, Gateways: k8sService})`, a `DomainEntrypointHandler *handlers.DomainEntrypointHandler` field on the deps struct, and `domains.GET("/:domainId/entrypoint", deps.DomainEntrypointHandler.Get)`.

- [ ] **Step 1: Write failing handler tests** (package `handlers_test`, mock `mocks.MockDomainEntrypointService`, router mounted like `entrypointRouter` in `stream_entrypoint_handler_test.go`):
  - `Success`: `200`; body has `hostname`, `ready`, `addresses`, `mode`, `status`.
  - `NotReady`: service returns `Ready: false`, `Addresses: []` → `200`, body `"addresses":[]`.
  - `NotFound`: `ErrDomainNotFound` → `404`.
  - `ClusterReadFailed`: wrapped `ErrGatewayReadFailed` → `502`.
  - `OtherError`: plain error → `500`.
  - `InvalidIDs`: bad `projectId` and bad `domainId` → `400` each, service not called.
- [ ] **Step 2: Run** `go test ./internal/handlers -run DomainEntrypoint -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement** the handler, interface, wiring and route.
- [ ] **Step 4: OpenAPI.** Add `domains_{id}_entrypoint` to `paths/domains.yaml` (operationId `getDomainEntrypoint`, tag `Domains`, params `projectId` + `domainId`; responses `200` → `DomainEntrypoint`, `400` BadRequest, `404` "Domain not found (including domains of other projects)", `502` "The domain's Gateway could not be read from the cluster" with `common.yaml#/Error`). Add `DomainEntrypoint` and `DomainEntrypointAddress` to `schemas/domain.yaml` with the Global Constraints' keys and enums, and a description of the `ready: false` case. Register the path and schemas in `openapi.yaml`. Run `make openapi && make openapi-check`.
- [ ] **Step 5: Run** `make mocks && make mocks-check`, `go build ./...`, `go test ./... -count=1`. Expected: all clean and PASS (including `TestNoWiringNilGuardsRemain`).
- [ ] **Step 6: Commit** `feat(api): GET domain entry point`.

### Task 4: e2e

**Files:**
- Modify: `e2e/harness/api.go` (or a new `e2e/harness/domain_entrypoint.go`)
- Create: `e2e/suites/domain/entrypoint_test.go`

**Interfaces:**
- Produces: `func (a *API) GetDomainEntrypoint(ctx context.Context, projectID, domainID string) (services.DomainEntrypoint, error)`.

Ruling: the e2e env has one seeded domain on a dedicated template and no merged template, so e2e covers the dedicated case on `env.DomainID`; `mode: shared` and the not-ready path are covered by Task 2's unit tests.

- [ ] **Step 1: Write the test** `TestDomainEntrypoint_MatchesGatewayStatus`: poll `GetDomainEntrypoint` as the editor every 2 s for up to 2 min until `Ready`; read the domain (`GetDomainByName` or GET by ID) for `Namespace` and `K8sGatewayName`; read the Gateway with `env.Kube.GetUnstructured(ctx, kubernetes.GatewayGVR, ns, name)`; assert the first returned address equals the first `status.addresses[].value`, `Type == "ip"`, `RecordType == "A"`, `Mode == "dedicated"`, and `Hostname` equals the domain's hostname. A second test `TestDomainEntrypoint_UnknownDomainIs404` calls it with `uuid.New()` and expects a 404 error from the harness.
- [ ] **Step 2: Run** `go build -tags e2e ./...`. Expected: compiles. (The suite itself runs in CI on the kind setup.)
- [ ] **Step 3: Commit** `test(e2e): domain entry point matches the Gateway status`.

### Task 5: Final verification

- [ ] **Step 1:** Run the full Global Constraints verify gate and read every output.
- [ ] **Step 2:** Stop. Report results; do not push or open a PR without the owner's OK.
