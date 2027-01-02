# Dynamic Modules Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Attach an Envoy dynamic module (`.so` from a URL) to a route or domain, with automatic registration on the gateway template and an admin stop button.

**Architecture:** The module is a new part of the existing extension policy config, so storage, approvals, versions and previews carry it. A `DynamicModules` service owns registration: it records what is deployed in its own table, writes the template's `EnvoyProxy`, and wraps every deploy of a module in a per-template lock. A separate package checks files without running them.

**Tech Stack:** Go 1.27, gin, GORM, Postgres, client-go dynamic client; Next.js, React, Jest.

**Spec:** `docs/superpowers/specs/2027-01-02-dynamic-modules-design.md`

## Global Constraints

- Envoy Gateway 1.8 or later; capability `dynamicModules`, off when the version is unknown.
- At most 16 different files per template. File limit 33,554,432 bytes. File check: 20 s in total, 2 at a time.
- URL: `http` or `https`, has a host, no user info, at most 4096 characters. SHA-256: 64 hex characters, stored lowercase. Filter name: at most 253 characters. Config: valid JSON.
- Registered name: `fg-` + first 32 hex characters of SHA-256(`<sha256>\n<url>`). Entry: `type: Remote`, `doNotClose: true`.
- Annotation for a stopped module: `fastgateway.dev/stopped-dynamic-module`.
- Templates, routes and domains without a module render byte for byte as today.
- The backend never loads or runs a module, and never returns any part of a response it downloaded.
- Stop never rebuilds a policy from the database.
- Envoy Gateway features only. No local Kubernetes cluster; plain Docker is fine.
- Backend gate: `go build ./...`, `go vet -tags e2e ./...`, `go test ./... -count=1`, `make mocks-check`, `make openapi-check`, `gofmt -l`. Frontend gate: `npx tsc --noEmit`, eslint, `npx jest --silent --maxWorkers=4`, `npx next build`.
- Branches: `feat/dynamic-modules` in both repos. No push, PR or merge without the user's word.

## Review Focus

1. **Stop while an update waits for approval:** only the module leaves the live policy; nothing of the update goes live. (Task 6)
2. **A policy delete that fails in the cluster:** the registration must stay, or the live policy breaks. The domain path ignores this error today. (Task 5)
3. **The URL check as a way into the backend's network:** a host name that resolves to a loopback or link-local address is refused at connect time. (Task 2)
4. **A policy whose only extension is the module:** not treated as empty on save, deploy, rollback and version history. (Task 1)
5. **Many deploys waiting on one template:** they don't use up the connection pool. (Task 3)

---

### Task 1: Config, validation and rendering

**Files:**
- Create: `internal/models/dynamic_module.go`, `internal/models/dynamic_module_test.go`
- Modify: `internal/models/envoy_extension_policy.go`, `internal/routeplan/input.go`, `internal/routeplan/envoyextensionpolicy_config.go`, `internal/routeplan/envoyextensionpolicy.go`, `internal/domainplan/envoyextensionpolicy.go`, `internal/kubernetes/envoyextensionpolicy.go`, `internal/kubernetes/envoyproxy.go`, `internal/templateplan/envoyproxy.go`, `internal/services/route_version_service.go`, and every place that copies `Lua`/`Wasm`/`ExtProc` field by field (`git grep -n "ExtProc:" internal`)
- Test: golden fixtures in `internal/routeplan`, `internal/domainplan`, `internal/templateplan`

**Interfaces (produces):**
```go
// models
type DynamicModuleExtensionConfig struct {
    URL        string  `json:"url"`
    SHA256     string  `json:"sha256"`
    FilterName string  `json:"filterName,omitempty"`
    Config     *string `json:"config,omitempty"`
}
func (m *DynamicModuleExtensionConfig) Validate() error        // also lowercases SHA256
func (m *DynamicModuleExtensionConfig) RegisteredName() string
type RegisteredModule struct{ Name, URL, SHA256 string }
// EnvoyExtensionPolicyConfig and routeplan.EnvoyExtensionPolicyInput gain:
DynamicModule *DynamicModuleExtensionConfig `json:"dynamicModule,omitempty"`

// kubernetes
type DynamicModulePolicyConfig struct { Name, FilterName string; Config *string; Stopped bool }
const StoppedDynamicModuleAnnotation = "fastgateway.dev/stopped-dynamic-module"
// EnvoyExtensionPolicyK8sConfig gains DynamicModule *DynamicModulePolicyConfig `json:"DynamicModule,omitempty"`
// EnvoyProxyConfig gains DynamicModules []models.RegisteredModule

// templateplan
func BuildEnvoyProxyConfig(dt *models.DomainTemplate, modules []models.RegisteredModule) *kubernetes.EnvoyProxyConfig
```
`routeplan.BuildEnvoyExtensionPolicyK8sConfig` and `domainplan.BuildEnvoyExtensionPolicyConfig` gain a last argument `moduleStopped bool`. Callers pass `false` until Task 5.

- [ ] **Step 1: Write failing tests**
  - `TestDynamicModule_Validate`: table with a valid URL and the error for each rule above; `SHA256: strings.Repeat("A", 64)` passes and becomes lowercase.
  - `TestDynamicModule_RegisteredName`: equals `fg-` + 32 hex; same for equal input; differs when only the URL differs.
  - `TestEnvoyExtensionPolicyConfig_ModuleOnlyIsNotEmpty`: `IsEmpty()` false, `HasContent()` true on both the model and the input.
  - `TestMapExtensionPolicyToInput_KeepsEverything`: a config with all four kinds set maps back to equal values. This also covers ext-proc, which rollback drops today.
  - Golden `eep-dynamic-module.yaml`: `spec.dynamicModule: [{name, filterName, config: <object>}]`. Golden `eep-dynamic-module-stopped.yaml`: no `spec.dynamicModule`; the annotation holds the same entry as compact JSON; the policy is still built.
  - Golden `envoyproxy-dynamic-modules.yaml`: `spec.dynamicModules: [{name, source: {type: Remote, remote: {url, sha256}}, doNotClose: true}]`, sorted by name.
- [ ] **Step 2: Run** `go test ./internal/models ./internal/routeplan ./internal/domainplan ./internal/templateplan ./internal/services -run 'DynamicModule|ModuleOnly|MapExtension|Golden|Fixtures'`. Expected: FAIL, undefined names.
- [ ] **Step 3: Implement.** One helper in `internal/kubernetes` turns the config into the entry map, used for both spec and annotation.
- [ ] **Step 4: Run** the same command, then `go test ./... -count=1`. Expected: PASS, no existing golden changed.
- [ ] **Step 5: Check** the three new goldens against the published definitions for 1.8.4, 1.9.1 and 1.10.1 with `jsonschema` (files in the session scratch folder `dynmod/crd-*.yaml`). Expected: all accepted.
- [ ] **Step 6: Commit** `feat(extensions): render dynamic modules` and, as its own commit before it, `fix(routes): keep ext-proc when rolling back a route`.

---

### Task 2: File check

**Files:**
- Create: `internal/modulecheck/modulecheck.go`, `internal/modulecheck/modulecheck_test.go`

**Interfaces (produces):**
```go
type Result struct {
    SizeBytes int64  `json:"sizeBytes,omitempty"`
    Arch      string `json:"arch,omitempty"`    // "amd64", "arm64", or the ELF machine name
    Warning   string `json:"warning,omitempty"` // set when the file could not be fetched
}
var ErrRejected = errors.New("dynamic module file rejected")
func New() *Checker
func (c *Checker) Check(ctx context.Context, url, sha256 string) (Result, error)
```
An error always wraps `ErrRejected` and is safe to show. A file that can't be fetched returns a `Warning` and no error.

- [ ] **Step 1: Write failing tests** with `httptest`. Build small ELF files in the test with a byte writer (header, `.dynsym`, `.dynstr`, section table); `Checker` has an unexported `allowLoopback` for tests.
  - accepted for amd64 and arm64, with the size and CPU type
  - wrong checksum: error contains the actual checksum
  - 33,554,433 bytes, with and without `Content-Length`: "larger than 32 MiB"; 33,554,432 bytes is not refused for its size
  - 302: error says Envoy needs a direct link and that GitHub release links redirect
  - not ELF, 32-bit, not a shared library (`ET_EXEC`), no `envoy_dynamic_module_on_program_init`: each its own message
  - 404, refused connection, timeout: `Warning`, no error; the response body never appears in the text
  - `TestCheck_RefusesLocalAddresses`: `127.0.0.1`, `[::1]`, `169.254.169.254`, `[fe80::1]`, `0.0.0.0`, `[::ffff:127.0.0.1]`, and a host name that resolves to one of them; `10.0.0.5` gets past this check
  - a third check at the same time waits, and gives up when its context ends
- [ ] **Step 2: Run** `go test ./internal/modulecheck`. Expected: FAIL.
- [ ] **Step 3: Implement.** Own `http.Transport` without a proxy; `net.Dialer.Control` refuses by the address actually connected to; `CheckRedirect` returns `http.ErrUseLastResponse`; `io.LimitReader` at the limit plus one; `debug/elf` with a `recover`, because the file is untrusted. Add `FuzzCheckELF`.
- [ ] **Step 4: Run** `go test ./internal/modulecheck -race` and `go test ./internal/modulecheck -fuzz FuzzCheckELF -fuzztime 20s`. Expected: PASS. Then check the real modules from the Docker test (`v1.so`, `plain.so`, `over.so`, `otherarch.so`): accepted, refused, refused, accepted as amd64.
- [ ] **Step 5: Commit** `feat(extensions): check dynamic module files before saving`

---

### Task 3: Tables, repository and lock

**Files:**
- Create: `migrations/000058_add_dynamic_modules.up.sql` and `.down.sql` (take the next free number), `internal/repository/dynamic_module_repository.go` and `_test.go`
- Modify: `internal/models/dynamic_module.go`, `internal/repository/interfaces.go`, generated mocks

**Interfaces (produces):**
```go
type ModuleOwner struct { RouteID, DomainID *uuid.UUID } // exactly one set
type DynamicModuleUse struct { ID, DomainTemplateID uuid.UUID; RouteID, DomainID *uuid.UUID; Name, URL, SHA256 string; Registered bool; CreatedAt time.Time }
type StoppedDynamicModule struct { DomainTemplateID uuid.UUID; SHA256 string; StoppedBy *uuid.UUID; StoppedAt time.Time }

type DynamicModuleRepositoryInterface interface {
    WithTemplateLock(ctx context.Context, templateID uuid.UUID, fn func() error) error
    AddUse(use *models.DynamicModuleUse) error // does nothing if owner+name exists, except updating Registered
    DeleteUses(templateID uuid.UUID, owner models.ModuleOwner, exceptName string) (int64, error)
    HasUses(templateID uuid.UUID, owner models.ModuleOwner) (bool, error)
    ListUses(templateID uuid.UUID) ([]models.DynamicModuleUse, error)
    ListRegistered(templateID uuid.UUID) ([]models.RegisteredModule, error) // distinct, by name
    SetRegistered(templateID uuid.UUID, sha256 string, registered bool) error
    IsStopped(templateID uuid.UUID, sha256 string) (bool, error)
    Stop(s *models.StoppedDynamicModule) error
    Allow(templateID uuid.UUID, sha256 string) error
    ListStopped(templateID uuid.UUID) ([]models.StoppedDynamicModule, error)
}
var ErrTemplateBusy = errors.New("another change to this gateway template is still running; try again in a moment")
```
Tables as in the spec. `CHECK ((route_id IS NULL) <> (domain_id IS NULL))`; two partial unique indexes, one per owner kind.

- [ ] **Step 1: Write failing Postgres tests** (`requirePostgres`): each method; the same file from two owners appears once in `ListRegistered`; a template delete removes the rows; a route delete doesn't; `WithTemplateLock` runs two callers one after the other, and lets different templates run together; with `SetMaxOpenConns(3)` and 10 waiting callers the running one still finishes; `ErrTemplateBusy` after the wait (unexported field for the duration); the lock is released when `fn` panics.
- [ ] **Step 2: Run** against a temporary `postgres:16-alpine` container. Expected: FAIL.
- [ ] **Step 3: Implement.** The lock takes a dedicated `*sql.Conn`, tries `pg_try_advisory_lock(hashtextextended('fastgateway-template:' || id, 0))`, returns the connection to the pool between tries (200 ms), and unlocks with a context of its own.
- [ ] **Step 4: Run** the tests, migrate up, down and up again, `make mocks && make mocks-check`. Expected: PASS.
- [ ] **Step 5: Commit** `feat(extensions): store which dynamic modules are deployed`

---

### Task 4: Registration service

**Files:**
- Create: `internal/services/dynamic_modules.go` and `_test.go`
- Modify: `internal/services/domain_template_service.go`, `internal/services/domain_template_manifests.go`, `cmd/server/main.go`

**Interfaces:**
- Consumes: Tasks 1 to 3, `GatewayClassApplier.UpdateEnvoyProxy`.
- Produces:
```go
type DynamicModules struct { /* repo, dtRepo, k8s, k8sPolicies, checker, capabilities */ }

// Deploy runs apply with the owner's module registered. apply gets whether the
// file is stopped. Without a module now or before, it only calls apply(false).
func (s *DynamicModules) Deploy(ctx context.Context, templateID uuid.UUID, owner models.ModuleOwner,
    module *models.DynamicModuleExtensionConfig, apply func(stopped bool) error) error
func (s *DynamicModules) Registered(templateID uuid.UUID) ([]models.RegisteredModule, error)
var ErrTooManyModules = errors.New("This gateway template already uses 16 different modules, the most Envoy Gateway allows.")
```
Removal is `Deploy` with a nil module. A domain without a template can't have a module.

- [ ] **Step 1: Write failing tests** that record the order of calls:
  - new module: add use, write `EnvoyProxy`, apply; no second write
  - new version: list has both, apply, old row removed, list has only the new one
  - removal: apply, then the shorter list; a file another owner uses stays
  - registration fails: apply isn't called. Apply fails: no row is removed, error returned. Final write fails: nil error, logged
  - stopped file: not in the list, `apply(true)`, row kept with `Registered: false`
  - 17th file: `ErrTooManyModules`, nothing written
  - no module and no earlier use: no lock, no `EnvoyProxy` write
  - saving a template keeps its modules, in both previews and the manifests page too
- [ ] **Step 2: Run** `go test ./internal/services -run 'DynamicModules|DomainTemplate'`. Expected: FAIL.
- [ ] **Step 3: Implement.** Template `Update` takes the lock around reading the list and writing the `EnvoyProxy`. New dependencies are required constructor arguments, not optional setters with nil checks (`TestNoWiringNilGuardsRemain`).
- [ ] **Step 4: Run** the same command, then the full suite. Expected: PASS.
- [ ] **Step 5: Commit** `feat(templates): register dynamic modules on the gateway template`

---

### Task 5: Saving and deploying on routes and domains

**Files:**
- Modify: `internal/capabilities/capabilities.go`, `internal/handlers/project_handler.go`, `internal/services/eg110_gates.go`, `route_write_service.go`, `route_write_approval.go`, `route_deploy_service.go`, `route_deploy_policies.go`, `route_deploy_clients.go`, `route_yaml.go`, `route_query_service.go`, `domain_settings.go`, `domain_deploy.go`, `domain_service.go`, `domain_yaml.go`, their handlers, `docs/openapi/`
- Test: next to each

**Interfaces:**
- Consumes: `DynamicModules.Deploy`, `modulecheck.Result`.
- Produces:
```go
// Validate checks the version, stopped state, limit and file. previous is the
// stored module; an unchanged URL and checksum skips the download.
func (s *DynamicModules) Validate(ctx context.Context, projectID uuid.UUID, templateID *uuid.UUID, owner *models.ModuleOwner,
    module, previous *models.DynamicModuleExtensionConfig) (*modulecheck.Result, error)
var ErrModuleStopped = errors.New("an admin stopped this module on this gateway template")
```
  - JSON: `dynamicModuleCheck` (a `Result`) in the route create and update previews and the domain settings preview; `dynamicModulesAvailable` in capabilities; `dynamicModuleStopped` next to the extension policy when reading a route or domain settings; `routesSkippingDynamicModule: [{id, name}]` in domain settings when the domain has a module.

- [ ] **Step 1: Write failing tests**
  - Save: old or unknown Envoy Gateway version → 400 "requires Envoy Gateway 1.8 or later"; removing a module passes on any version; rejected file, stopped file and 17th file → 400 with the message; an unreachable URL saves and the preview has the warning; an unchanged module isn't downloaded; L4 routes refuse the field.
  - `TestUpdateAwaitingApproval_LeavesModulesAlone`: no use rows and no `EnvoyProxy` write until the deploy.
  - Deploy: a route with two API key clients gets the module on all three policies, inside one `Deploy` call; the registration is released only if cleaning up old client routes worked; deleting a route releases it after its policies are gone.
  - Domain: `TestDomainExtensions_FailedDeleteKeepsRegistration`: a failed policy delete is returned as an error and nothing is released; deleting a domain releases its module.
  - Rollback to a version with another module goes through approval and validation.
  - `routesSkippingDynamicModule` lists routes with their own extension or WAF policy, and no others.
- [ ] **Step 2: Run** `go test ./internal/services ./internal/handlers ./internal/capabilities`. Expected: FAIL.
- [ ] **Step 3: Implement.** In `Deploy`, wrap the span from per-client routes to `deployTrafficAndExtensionPolicies`. `gatedValue` gains an optional `Needs error`, default `ErrNeedsEnvoyGateway110`.
- [ ] **Step 4: Run** the full backend gate, with `make openapi`. Expected: PASS.
- [ ] **Step 5: Commit** `feat(extensions): dynamic modules on routes and domains`

---

### Task 6: Stop and allow again

**Files:**
- Modify: `internal/services/dynamic_modules.go`, `internal/services/k8s_roles.go`, `internal/cluster/policy.go`, `internal/handlers/domain_template_handler.go`, `cmd/server/main.go`, `docs/openapi/`, mocks
- Test: `internal/services/dynamic_modules_stop_test.go`, `internal/cluster/policy_test.go`, handler test

**Interfaces (produces):**
```go
// cluster: moves the named entry between spec and annotation on every policy of
// one gateway. Returns the policies that failed.
func (s *Client) SetDynamicModuleStopped(ctx context.Context, projectID uuid.UUID, namespace, gatewayID, moduleName string, stopped bool) (failed []string, err error)

func (s *DynamicModules) List(templateID uuid.UUID) ([]TemplateModule, error)
func (s *DynamicModules) Stop(ctx context.Context, templateID uuid.UUID, sha256 string, by uuid.UUID) error
func (s *DynamicModules) Allow(ctx context.Context, templateID uuid.UUID, sha256 string) error
type TemplateModule struct { URL, SHA256 string; Stopped bool; StoppedBy string; StoppedAt *time.Time; Routes, Domains []ModuleUser }
type ModuleUser struct { ID, DomainID uuid.UUID; Name string }
type PoliciesFailedError struct { Policies []string }
```
Routes: `GET /projects/:projectId/domain-templates/:domainTemplateId/dynamic-modules` (template read access); `POST .../dynamic-modules/:sha256/stop` and `/allow` (template write access: owners and project admins). `PoliciesFailedError` is a 502 that lists the policies. Audit actions `stop` and `allow`, resource `dynamicmodule`, with URL, checksum and template.

- [ ] **Step 1: Write failing tests**
  - Cluster, with the dynamic fake client: the entry moves to the annotation and back unchanged; Lua, WASM and the WAF stay; policies of other gateways and other files aren't touched; repeating it changes nothing; a write conflict is retried.
  - `TestStop_DuringPendingUpdate`: the stored policy has a new Lua script and module; after Stop the live policy has the old Lua script and no module.
  - Order: stop row, live policies, then registration. One policy fails: registration stays, `PoliciesFailedError`, and a second Stop finishes.
  - Allow: registration first, then the policies.
  - After Stop, deploying a pending change or a rollback with the same file writes the annotation, not the spec.
  - The same file under two URLs is stopped under both.
  - Access: a domain manager can list but not stop (403); a template of another project is 404. Extend the router test that covers all template routes.
- [ ] **Step 2: Run** `go test ./internal/services ./internal/cluster ./internal/handlers ./cmd/server`. Expected: FAIL.
- [ ] **Step 3: Implement.** Find policies by the labels `BuildEnvoyExtensionPolicy` already sets, in the namespaces of the domains that use the file.
- [ ] **Step 4: Run** the full backend gate. Expected: PASS.
- [ ] **Step 5: Commit** `feat(templates): stop a dynamic module everywhere at once`

---

### Task 7: e2e

**Files:**
- Create: `e2e/servers/module-host/` (Dockerfile, `module.c`), `e2e/deps/module-host.yaml`, `e2e/harness/dynamicmodule.go`, `e2e/suites/httproute/dynamic_module_test.go`, `e2e/suites/domain/dynamic_module_test.go`
- Modify: `.github/workflows/e2e.yml` and `e2e-compatibility.yml` (build and load it the way `wasm-host` is)

`module.c` is the C module from the Docker test: it sets the response header `x-fg-module` to its version. The image builds `v1.so` and `v2.so` for the runner's CPU, against Envoy's `abi.h` at tag v1.38.4, downloaded at image build time and checked against a fixed checksum.

- [ ] **Step 1: Write the tests.** They skip when the cluster lacks the capability.
  - Route: header `v1`; update to `v2`; Stop → no header and still 200; Allow → `v2`; remove → no header and an empty `spec.dynamicModules`.
  - Domain: a plain route has the header; a route with its own Lua script doesn't.
  - The gateway pod names and restart counts are the same before and after registering.
  - A wrong checksum is refused on save.
- [ ] **Step 2: Run** `go vet -tags e2e ./...`, build the image, and load both files in Envoy in Docker. Expected: no errors, both headers appear. The tests themselves first run in CI.
- [ ] **Step 3: Commit** `test(e2e): dynamic modules on a route and a domain`

---

### Task 8: Frontend form and pages

**Repo:** `frontend-v2`, new worktree from `origin/main`.

**Files:**
- Create: `src/components/DynamicModuleForm.tsx` and test
- Modify: `src/types/index.ts`, `src/lib/utils/eg110-gates.ts` and test, the route create, edit and detail pages, the domain settings and detail pages, the approval detail page, their tests

**Interfaces (produces):**
```ts
interface DynamicModuleExtensionConfig { url: string; sha256: string; filterName?: string; config?: string }
interface DynamicModuleCheck { sizeBytes?: number; arch?: string; warning?: string }
function DynamicModuleForm(props: { value?: DynamicModuleExtensionConfig; onChange(v?: DynamicModuleExtensionConfig): void;
  gate: FeatureGate; stopped?: boolean; scope: 'route' | 'domain' }): JSX.Element
```
`eg110-gates.ts`: feature `dynamicModules`, field `dynamicModulesAvailable`, note "Needs Envoy Gateway 1.8 or later."

- [ ] **Step 1: Write failing tests**
  - Form: toggle, all four fields, invalid JSON shown, disabled with the note on an old version, a saved module can still be removed there, "Stopped by an admin" badge.
  - Notes, always visible when enabled: runs inside Envoy and a crash affects every route on the gateway; requests pass through if it can't be downloaded, so not for sign-in checks or a firewall; keep the file online; no links with a token; one CPU type. `scope: 'domain'` adds: goes live when you save, without approval, and doesn't run on routes with their own extensions or WAF.
  - Create and edit pages send `extensionPolicy.dynamicModule`, also when it is the only extension; editing keeps it.
  - Previews show size and CPU type, or the warning. A 400 shows its message.
  - Route and domain detail show the module; the domain page lists the routes that skip it; the approval page shows the module and the first two notes.
- [ ] **Step 2: Run** `npx jest --silent --maxWorkers=4`. Expected: FAIL.
- [ ] **Step 3: Implement**, following `WasmExtensionForm`.
- [ ] **Step 4: Run** the frontend gate. Expected: PASS.
- [ ] **Step 5: Commit** `feat(extensions): dynamic modules on routes and domains`

---

### Task 9: Frontend template page

**Files:**
- Create: `src/components/templates/DynamicModulesCard.tsx` and test
- Modify: `src/lib/api/domainTemplates.ts`, the template detail page

**Interfaces:** `listDynamicModules(projectId, templateId)`, `stopDynamicModule(projectId, templateId, sha256)`, `allowDynamicModule(...)`.

- [ ] **Step 1: Write failing tests:** lists modules with links to their routes and domains; hidden when there are none; Stop asks first and names how many routes and domains lose it; Allow again says it goes live at once; buttons only for owners and project admins; a 502 lists the policies and offers to try again; a screen reader hears the result.
- [ ] **Step 2: Run** the test. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** the frontend gate. Expected: PASS.
- [ ] **Step 5: Commit** `feat(templates): list and stop dynamic modules`

---

### Task 10: Check it together, docs and review

- [ ] **Step 1:** Run the real backend, Postgres and frontend with a stand-in Kubernetes API in Docker, and go through create, approve, deploy, new version, Stop, Allow again and remove in a browser, for a route and a domain.
- [ ] **Step 2:** Load the `EnvoyProxy` and policy this produces into Envoy 1.38, 1.39 and 1.40 as listener config, and confirm the header.
- [ ] **Step 3:** Write `docs/dynamic-modules.md`: building a module, hosting it, limits, stopping it, and going back to 0.8.0 (remove all modules first).
- [ ] **Step 4:** One independent review of both branches against the spec. Point it at deploy order, Stop, and the file check. Fix what it confirms.
- [ ] **Step 5:** Run both gates again and report. Ask before pushing.
