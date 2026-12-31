# Envoy Gateway 1.10 support (backend) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Make backend-v2 support Envoy Gateway 1.10.1 + Gateway API 1.6.1, fix what EG 1.10 breaks or deprecates, and add four EG 1.10 features behind version capabilities.

**Architecture:** Version-derived capabilities in `internal/capabilities` gate every new field. A shared gate check in `internal/services` rejects a gated value only when it is new or changed against the stored row. Policy builders in `internal/kubernetes` emit the new fields, and the plan packages (`routeplan`, `domainplan`) map models to builder configs. L4 client IP rules add a SecurityPolicy to the existing L4 deploy path.

**Tech Stack:** Go, gin, gorm (Postgres), unstructured Kubernetes objects, golang-migrate SQL files, GitHub Actions with kind and cloud-provider-kind.

**Spec:** `docs/superpowers/specs/2026-12-31-envoy-gateway-1.10-support-design.md`

**Worktree:** `/Users/zufardhiyaulhaq/Documents/personal/github/backend-v2-eg110`, branch `feat/envoy-gateway-1.10`, based on `main` at `d09fd8d`.

## Global Constraints

- Tested pairs after this change: `1.10.1/1.6.1`, `1.9.1/1.6.1`, `1.8.4/1.5.1`, `1.7.0/1.4.1`. `1.6.2/1.4.1` is removed.
- `sigs.k8s.io/gateway-api` stays at v1.6.1. No Go or client-go bump.
- kind `v0.33.0` with `--image kindest/node:v1.35.8@sha256:07b2536e30b803ed61d1677a79df6115f798ce64c80f9e22f6ed45afd09323c0`. cloud-provider-kind stays `0.11.1`.
- Every new capability tests EG ≥ 1.10 and is false when the version is unknown.
- A gated value is rejected only when it is new or changed against the stored row. A create rejects any gated value.
- Gate error text: `<field> requires Envoy Gateway 1.10 or later`.
- OIDC issuer pattern on EG ≥ 1.10: `^https://[^/?#@]+(/[^?#]*)?$`.
- Lua globals rejected on EG ≥ 1.10: `getfenv`, `setfenv`, `newproxy`, `module`.
- CORS regex: 1–1024 characters, compiles with Go `regexp`, no `\C`, must not match `*`.
- Health check `http.protocol` is one of `Auto`, `HTTP1`, `HTTP2`. `grpc.hostname` is a DNS name of at most 253 characters.
- L4 IP rules: valid IPv4/IPv6 CIDR, bare IP normalized to `/32` or `/128`, at most 100 entries per list, no duplicates, no entry in both lists.
- Each commit ends with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`.
- The finished branch passes the `fastgateway-backend-verify` gate: `go build ./...`, `go test ./... -count=1`, `go build -tags e2e ./...`, `make mocks && make mocks-check`, `make openapi && make openapi-check`.

## Review Focus

1. **Domain with mTLS (XFCC) and Retry-After both set.** Expect one `headers` block holding both `xForwardedClientCert` and `disableRetryAfterHeader`. A Retry-After-only domain gets a headers block without XFCC. Tested in Task 8.
2. **Unrelated edit on a cluster whose version can't be detected,** for a route that already stores a gated value. Expect the update to pass, and to fail only if that value changes. Tested in Task 5 and Task 7.
3. **The same address written two ways,** such as `10.0.0.1` in allow and `10.0.0.1/32` in deny, or IPv6 in uppercase. Expect normalization first, so it's rejected as being in both lists. Tested in Task 10.
4. **Removing every IP rule from a deployed L4 route.** Expect the SecurityPolicy deleted. Expect a route delete whose SecurityPolicy is already gone (NotFound) to succeed. Tested in Task 11.
5. **Lua whose banned name appears only in a comment, in a string, as part of a longer name (`module_name`), or as a field (`t.module`).** Expect it accepted. Only a bare global reference is rejected. Tested in Task 6.

---

### Task 1: Version pairs and CI

**Files:**
- Modify: `internal/services/compatibility.go:13-18`
- Modify: `internal/services/compatibility_test.go`
- Modify: `internal/capabilities/capabilities_test.go`, `internal/services/capability_service_test.go`, `e2e/harness/version_test.go` (any fixture naming 1.6 or 1.9 as "latest")
- Modify: `.github/workflows/main.yml`, `.github/workflows/e2e.yml`, `.github/workflows/e2e-compatibility.yml`, `.github/workflows/e2e-certificate.yml`

**Interfaces:**
- Produces: `SupportedVersionPairs[0] == {EnvoyGateway: "1.10.1", GatewayAPI: "1.6.1"}`

- [ ] **Step 1: Write failing tests** in `compatibility_test.go`:
  - `TestClassifyVersionPair_EG110`: `ClassifyVersionPair("v1.10.1", "v1.6.1") == VersionStatusSupported`, and `("1.10.3", "1.6.2")` is also supported.
  - `TestClassifyVersionPair_EG16Dropped`: `ClassifyVersionPair("1.6.2", "1.4.1") == VersionStatusUntested`.
- [ ] **Step 2: Run** `go test ./internal/services/ -run TestClassifyVersionPair -count=1`. Expected: FAIL on both new tests.
- [ ] **Step 3: Edit `SupportedVersionPairs`.** Prepend `{"1.10.1","1.6.1"}` and delete `{"1.6.2","1.4.1"}`. Update other version fixtures that assumed 1.9 is the newest.
- [ ] **Step 4: Run** `go test ./internal/services/ ./internal/capabilities/ -count=1` and `go test -tags e2e ./e2e/harness/ -count=1`. Expected: PASS.
- [ ] **Step 5: Update the workflows,** following commit `0f626ed`:
  - **Default pair:** `main.yml` and `e2e.yml` default to EG `v1.10.1` / Gateway API `v1.6.1`.
  - **Compatibility matrix:** `e2e-compatibility.yml` drops both `1.6.6` arms and adds `1.10.1`/`1.6.1` in both matrix lists.
  - **kind:** every `KIND_VERSION` becomes `v0.33.0`, and every `kind create cluster` gets the `--image` flag from Global Constraints.
- [ ] **Step 6: Check the workflows.** Run `grep -rn "1\.6\.6\|v0\.29\.0" .github/workflows`. Expected: no output.
- [ ] **Step 7: Commit:** `ci: support Envoy Gateway 1.10.1, drop 1.6, kind v0.33 on Kubernetes 1.35.8`

### Task 2: Replace deprecated policy fields

**Files:**
- Modify: `internal/kubernetes/securitypolicy.go:17-23`, `internal/kubernetes/clienttrafficpolicy.go:13-19,41-44`, `internal/kubernetes/backendtrafficpolicy.go:13-19,101-128`
- Modify: `internal/kubernetes/builders_test.go` and any other test that reads `spec.targetRef`, `enableProxyProtocol` or consistent hash `header`
- Regenerate: golden files under `internal/routeplan/testdata`, `internal/domainplan/testdata`, `internal/kubernetes/testdata`

**Interfaces:**
- Produces: every policy spec has `targetRefs: []interface{}{map{"group","kind","name"}}` and no `targetRef`. A ClientTrafficPolicy with proxy protocol has `proxyProtocol: map[string]interface{}{}`. Consistent hash has `headers: []interface{}{map{"name": n}}`.

- [ ] **Step 1: Write failing builder tests** in `builders_test.go`:
  - `TestBuildPolicies_UseTargetRefs`: for each of `BuildSecurityPolicy`, `BuildClientTrafficPolicy` and `BuildBackendTrafficPolicy`, `spec["targetRef"]` is absent and `spec["targetRefs"]` is a one-element list with the config's group, kind and name.
  - `TestBuildClientTrafficPolicy_ProxyProtocol`: with `EnableProxyProtocol: true`, `spec["proxyProtocol"]` is an empty map and `spec["enableProxyProtocol"]` is absent.
  - `TestBuildBackendTrafficPolicy_ConsistentHashHeaders`: with a header hash on `X-User`, `consistentHash["headers"] == []interface{}{map[string]interface{}{"name": "X-User"}}` and `consistentHash["header"]` is absent.
- [ ] **Step 2: Run** `go test ./internal/kubernetes/ -run 'TargetRefs|ProxyProtocol|ConsistentHashHeaders' -count=1`. Expected: FAIL.
- [ ] **Step 3: Change the three builders.** Adjust existing assertions that read the old fields.
- [ ] **Step 4: Regenerate goldens.** Run `go test ./internal/routeplan/ ./internal/domainplan/ -run TestGolden -update-golden`, plus the kubernetes golden flag if `internal/kubernetes` has one. Read the diff with `git diff --stat -- '*testdata*'` and spot-check two files: only these three fields may change.
- [ ] **Step 5: Run** `go test ./internal/... -count=1`. Expected: PASS.
- [ ] **Step 6: Commit:** `fix: emit targetRefs, proxyProtocol and consistent-hash headers`

### Task 3: Optional mTLS with SAN or certificate-hash matchers

**Files:**
- Modify: `internal/models/domain_settings.go` (`DomainMTLSConfig.ValidateShape`, line ~458)
- Modify: `internal/domainplan/clienttrafficpolicy.go:92-111`
- Modify: `internal/services/domain_settings.go` (wrap validation errors), `internal/handlers/domain_handler.go:463-466`
- Create: `migrations/000054_mtls_optional_with_matchers.up.sql`, `migrations/000054_mtls_optional_with_matchers.down.sql`
- Create: `internal/repository/mtls_optional_migration_test.go`
- Test: `internal/models/domain_settings_test.go`, `internal/domainplan/domainplan_test.go`, `internal/handlers/domain_handler_test.go`

**Interfaces:**
- Produces: `services.ErrInvalidDomainSettings` (sentinel). `UpdateDomainSettings` wraps every input-validation error with it, and the handler maps it to 400. The handler currently returns 500 for all of these.

- [ ] **Step 1: Write failing tests.**
  - `TestDomainMTLSConfig_OptionalWithMatchersRejected`: `{Enabled: true, Optional: true, SANWhitelist: [{DNS, a.example}]}` and `{…, HashWhitelist: ["ab…"]}` both return errors containing `optional mTLS cannot be combined with SAN or certificate-hash matching`. `{Enabled: true, Optional: true}` with no matchers returns nil.
  - `TestBuildClientTrafficPolicy_OptionalWithMatchersRendersRequired` (domainplan): a stored config with `Optional: true` plus a SAN entry yields `ClientValidation.Optional == false`.
  - `TestUpdateDomainSettings_InvalidReturns400` (handler): the service returns `fmt.Errorf("%w: x", services.ErrInvalidDomainSettings)`, and the response is 400.
- [ ] **Step 2: Run** `go test ./internal/models/ ./internal/domainplan/ ./internal/handlers/ -run 'OptionalWithMatchers|InvalidReturns400' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement the rule.**
  - Add it in `ValidateShape`.
  - In domainplan, set `Optional: config.MTLS.Optional && len(SANWhitelist) == 0 && len(HashWhitelist) == 0`, and `log.Printf` a warning when that forces false.
  - Define `ErrInvalidDomainSettings`, wrap the validation errors in `UpdateDomainSettings` (lines 53-140), and map it to 400 with `errors.Is` in the handler.
- [ ] **Step 4: Write the migration.**
  - **Up:** `UPDATE client_traffic_policies SET config = jsonb_set(config, '{mtls,optional}', 'false') WHERE (config->'mtls'->>'optional')::boolean IS TRUE AND (jsonb_array_length(COALESCE(config->'mtls'->'sanWhitelist','[]')) > 0 OR jsonb_array_length(COALESCE(config->'mtls'->'hashWhitelist','[]')) > 0);`
  - **Down:** a comment saying it is intentionally a no-op, plus `SELECT 1;`.
- [ ] **Step 5: Write the migration integration test.** `TestMigration000054_ClearsOptionalWithMatchers` uses `requirePostgres` and `seedProject`. It inserts three `client_traffic_policies` rows: optional with SAN, optional with hash, and optional without matchers. It executes the up file read with `os.ReadFile("../../migrations/000054_mtls_optional_with_matchers.up.sql")`. It asserts the first two read `optional=false` and the third stays `true`.
- [ ] **Step 6: Run the tests.**
  - Run `go test ./internal/models/ ./internal/domainplan/ ./internal/handlers/ -count=1`. Expected: PASS.
  - If a local Postgres is up, also run `INTEGRATION_DB_URL=… go test ./internal/repository/ -run TestMigration000054 -count=1`. Expected: PASS. Otherwise, record that it was skipped.
- [ ] **Step 7: Commit:** `fix: reject optional mTLS with matchers and migrate saved domains`

### Task 4: EG 1.10 capabilities and the capabilities endpoint

**Files:**
- Modify: `internal/capabilities/capabilities.go`
- Modify: `internal/services/capability_service.go`
- Modify: `internal/handlers/project_handler.go:328-346` (and the interface the handler uses for `h.capabilities`)
- Test: `internal/capabilities/capabilities_test.go`, `internal/services/capability_service_test.go`, `internal/handlers/project_handler_test.go`
- Regenerate: `internal/mocks` (`make mocks`)

**Interfaces:**
- Produces:
  - Constants in `capabilities`: `CapHealthCheckOptions = "healthCheckOptions"`, `CapRetryAfterToggle = "rateLimitRetryAfterToggle"`, `CapCORSOriginRegex = "corsOriginRegex"`, `CapUDPClientIPRules = "udpClientIPRules"` (all `Exposed: true`), and `CapEG110StrictValidation = "eg110StrictValidation"` (`Exposed: false`). All have `MinMajor: 1, MinMinor: 10, DefaultWhenUnknown: false`, with EnvoyGateway as the source.
  - `func (s *CapabilityService) VersionKnown(ctx context.Context, projectID uuid.UUID) bool`: true when the detected EG version parses as major.minor.
  - Endpoint JSON adds `healthCheckOptionsAvailable`, `retryAfterToggleAvailable`, `corsOriginRegexAvailable`, `udpClientIPRulesAvailable` and `envoyGatewayVersionKnown`.

- [ ] **Step 1: Write failing tests.**
  - `TestEvaluate_EG110Capabilities`: a table over EG `1.9.5`, `1.10.0`, `v1.10.1`, `2.0.0` and `""`. Each of the five capabilities is false, true, true, true, false respectively.
  - `TestCapabilityService_VersionKnown`: true for `1.10.1`, false for `""` and for a getter error.
  - `TestGetCapabilities_EG110Keys`: the response has the five new keys with the evaluated values.
- [ ] **Step 2: Run** `go test ./internal/capabilities/ ./internal/services/ ./internal/handlers/ -run 'EG110|VersionKnown' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement it.** Add the registry entries, `VersionKnown` (reusing `parseMajorMinor` through an exported `capabilities.VersionKnown(v string) bool`) and the endpoint keys.
- [ ] **Step 4: Run** `make mocks && go test ./internal/... -count=1`. Expected: PASS.
- [ ] **Step 5: Commit:** `feat: add Envoy Gateway 1.10 capabilities`

### Task 5: Shared gate check

**Files:**
- Create: `internal/services/eg110_gates.go`, `internal/services/eg110_gates_test.go`
- Modify: `internal/services/route_write_service.go` (struct field and wiring at `route_service.go:~271`), `internal/services/domain_service.go` (add `SetCapabilities`), `cmd/server/main.go:~323` (call `domainService.SetCapabilities(capabilityService)`)
- Modify: `internal/handlers/route_handler.go:31-44` and `internal/handlers/domain_handler.go` (map the error to 400)

**Interfaces:**
- Consumes: `l4VersionResolver` (`Has(ctx, projectID, name) bool`) from `route_deploy_service.go:20`.
- Produces:
  - `var ErrNeedsEnvoyGateway110 = errors.New("requires Envoy Gateway 1.10 or later")`
  - `type gatedValue struct { Capability string; Field string; Set bool; Changed bool }`. `Set` means the new value is non-empty, and `Changed` means it differs from the stored value. On create, the caller passes `Changed = Set`.
  - `func checkGates(ctx context.Context, caps l4VersionResolver, projectID uuid.UUID, vals []gatedValue) error`. It returns `fmt.Errorf("%w: %s", ErrNeedsEnvoyGateway110, field)` for the first value with `Set && Changed && !caps.Has(...)`, so the message reads `<field>: requires Envoy Gateway 1.10 or later`. It returns nil when `caps` is nil.
  - `routeWrite.capabilities l4VersionResolver`, wired from `deps.Capabilities`.
  - `func (s *DomainService) SetCapabilities(c l4VersionResolver)`.

- [ ] **Step 1: Write failing tests** in `eg110_gates_test.go`, using a fake resolver:
  - `TestCheckGates_RejectsNewValueWithoutCapability`: Set and Changed with the capability off returns an error that `errors.Is(err, ErrNeedsEnvoyGateway110)`, with the field name in the message.
  - `TestCheckGates_AllowsUnchangedValueWithoutCapability`: Set without Changed, capability off, returns nil. This is Review Focus 2.
  - `TestCheckGates_AllowsWithCapability`: Set and Changed with the capability on returns nil.
  - `TestCheckGates_IgnoresUnsetValues`: Set false returns nil.
  - `TestRouteWriteKnownErrorStatus_NeedsEG110`: `routeWriteKnownErrorStatus` returns `(400, true)` for a wrapped `ErrNeedsEnvoyGateway110`.
- [ ] **Step 2: Run** `go test ./internal/services/ ./internal/handlers/ -run 'CheckGates|NeedsEG110' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement it.**
  - Add `checkGates` and the sentinel.
  - Add the `routeWrite` field and wiring, and `DomainService.SetCapabilities` plus the main.go call.
  - Map the error to 400 in the route handler. In the domain settings handler, `UpdateDomainSettings` wraps it with `ErrInvalidDomainSettings` from Task 3.
  - Callers pass `context.Background()`, the same as `stream_service.go:214`.
- [ ] **Step 4: Run** `make mocks && go test ./internal/... -count=1 && go build ./...`. Expected: PASS.
- [ ] **Step 5: Commit:** `feat: gate Envoy Gateway 1.10 fields on new or changed values`

### Task 6: Stricter OIDC issuer and Lua checks on EG 1.10

**Files:**
- Create: `internal/models/lua_strict.go`, `internal/models/lua_strict_test.go`
- Modify: `internal/services/route_validation.go:267-290` (OIDC), `internal/services/route_write_service.go` (`validateCreate` and `validateUpdate` call the new check), `internal/services/domain_settings.go:133-138` (domain extension Lua)
- Test: `internal/services/route_write_validation_internal_test.go`, `internal/services/domain_settings_test.go`

**Interfaces:**
- Consumes: `capabilities.CapEG110StrictValidation` (Task 4), `routeWrite.capabilities` and `DomainService` capabilities (Task 5).
- Produces:
  - `func LuaBannedGlobal(script string) (name string, found bool)` in `models`.
  - `func validateOIDCIssuerStrict(issuer string) error` in `services`, with the pattern compiled once as a package var.
  - `func (w *routeWrite) validateStrictEG110(projectID uuid.UUID, sp *routeplan.SecurityPolicyInput, ext *routeplan.EnvoyExtensionPolicyInput) error`. It runs both checks only when `Has(ctx, projectID, CapEG110StrictValidation)`, and checks Lua only when `Lua.Type` is Inline.

- [ ] **Step 1: Write failing tests.**
  - `TestLuaBannedGlobal`: each of `getfenv(1)`, `setfenv(f, {})`, `newproxy(true)` and `module("x")` returns its name and true. None of these are rejected (Review Focus 5):
    - `-- getfenv in a comment`
    - `--[[ module ]]`
    - `local s = "setfenv"`
    - `local module_name = 1`
    - `t.module = 2`
    - `obj:newproxy()`
  - `TestValidateOIDCIssuerStrict`:
    - Accepts `https://idp.example.com` and `https://idp.example.com/realms/a`.
    - Rejects `http://keycloak.svc:8080/realms/a`, `https://idp.example.com?x=1`, `https://idp.example.com#f`, `https://user@idp.example.com` and `idp.example.com`.
  - `TestValidateStrictEG110_OnlyWhenCapability`: an `http` issuer passes with the capability off, and fails with it on, with an error containing `OIDC issuer must match`. The same holds for an inline Lua script calling `getfenv`, whose error contains `getfenv`.
  - `TestUpdateDomainSettings_LuaStrictOnEG110`: domain extension Lua with `module(` is rejected only when the capability is on.
- [ ] **Step 2: Run** `go test ./internal/models/ ./internal/services/ -run 'LuaBannedGlobal|OIDCIssuerStrict|StrictEG110|LuaStrict' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement `LuaBannedGlobal`.** Scan the script once:
  1. Skip `--[[ … ]]` and `--` comments, and `'…'`, `"…"` and `[[ … ]]` strings.
  2. Tokenize identifiers.
  3. Report a banned name only when the previous non-space character isn't `.` or `:` and the identifier isn't part of a longer name.
- [ ] **Step 4: Wire the checks** into `validateCreate` (after `validateWriteSecurityMode`), `validateUpdate`, and the domain settings extension validation.
- [ ] **Step 5: Run** `go test ./internal/... -count=1`. Expected: PASS.
- [ ] **Step 6: Commit:** `feat: enforce EG 1.10 OIDC issuer and Lua rules when the cluster runs 1.10`

### Task 7: Health check options

**Files:**
- Modify: `internal/models/backend_traffic_policy.go:199-252`, `internal/models/backend_traffic_policy_validation.go:91-150`
- Modify: `internal/kubernetes/backendtrafficpolicy_types.go` (health check policy configs), `internal/kubernetes/backendtrafficpolicy.go:156-215`
- Modify: `internal/routeplan/backendtrafficpolicy_map.go:82-135`
- Modify: `internal/services/route_write_service.go` (gate in `validateCreate` and `validateUpdate`)
- Test: `internal/models/backend_traffic_policy_validation_test.go`, `internal/kubernetes/builders_test.go`, `internal/routeplan/backendtrafficpolicy_test.go`, `internal/services/route_write_validation_internal_test.go`

**Interfaces:**
- Consumes: `checkGates`, `gatedValue` (Task 5), `capabilities.CapHealthCheckOptions`.
- Produces:
  - Model fields: `ActiveHealthCheckConfig.DisableConnectionReuse *bool \`json:"disableConnectionReuse,omitempty"\``, `HTTPActiveHealthCheckConfig.Protocol *string \`json:"protocol,omitempty"\`` and `GRPCActiveHealthCheckConfig.Hostname *string \`json:"hostname,omitempty"\``.
  - The kubernetes policy configs carry the same three fields.
  - `func healthCheckOptionsSet(hc *models.HealthCheckConfig) bool`.
  - `func healthCheckOptionsEqual(a, b *models.HealthCheckConfig) bool`, which compares only the three new fields.

- [ ] **Step 1: Write failing tests.**
  - `TestActiveHealthCheck_NewOptionsValidation`:
    - `protocol: "HTTP2"` on type HTTP is valid.
    - `protocol: "HTTP3"` is rejected.
    - `protocol` on type TCP is rejected.
    - `hostname: "grpc.internal"` on type GRPC is valid.
    - A `hostname` on type HTTP is rejected.
    - A 254-character hostname is rejected.
    - `hostname: "bad_host!"` is rejected.
  - `TestBuildBackendTrafficPolicy_HealthCheckOptions`: the output has `active.disableConnectionReuse == true`, `active.http.protocol == "HTTP1"` and `active.grpc.hostname == "grpc.internal"` when set. None of those keys are present when unset.
  - `TestMapHealthCheckConfigToPolicy_NewOptions`: the three fields map through.
  - `TestRouteUpdate_HealthCheckOptionsGated`:
    - With the capability off, a create with `protocol` set fails with `ErrNeedsEnvoyGateway110`.
    - An update keeping the stored `protocol` and changing only the path passes.
    - An update changing `protocol` fails.
    - The stored policy comes from the mocked `backendTrafficPolicyRepo.GetByRouteID`.
- [ ] **Step 2: Run** `go test ./internal/models/ ./internal/kubernetes/ ./internal/routeplan/ ./internal/services/ -run 'NewOptions|HealthCheckOptions' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement it.**
  - Add the model fields, validation, policy config fields, builder output and mapping.
  - Add the gate: `gatedValue{Capability: CapHealthCheckOptions, Field: "healthCheck options (disableConnectionReuse, http.protocol, grpc.hostname)", Set: healthCheckOptionsSet(new), Changed: !healthCheckOptionsEqual(new, stored)}`. On create, `stored` is nil.
- [ ] **Step 4: Run** `go test ./internal/... -count=1`. Expected: PASS.
- [ ] **Step 5: Commit:** `feat: health check connection reuse, HTTP protocol and gRPC hostname`

### Task 8: Retry-After toggle

**Files:**
- Modify: `internal/models/domain_settings.go:43-50` (add `Headers`)
- Modify: `internal/services/domain_settings.go:14-24,46-150` (input field, gate, persist)
- Modify: `internal/kubernetes/clienttrafficpolicy_types.go:96-99`, `internal/kubernetes/clienttrafficpolicy.go:203-212`
- Modify: `internal/domainplan/clienttrafficpolicy.go:92-111`
- Test: `internal/kubernetes/builders_test.go`, `internal/domainplan/domainplan_test.go` (and a golden case in `fixtures_test.go`), `internal/services/domain_settings_test.go`

**Interfaces:**
- Consumes: `checkGates` (Task 5), `capabilities.CapRetryAfterToggle`, `ErrInvalidDomainSettings` (Task 3).
- Produces:
  - `type DomainHeadersConfig struct { DisableRetryAfterHeader *bool \`json:"disableRetryAfterHeader,omitempty"\` }`
  - `DomainSettingsConfig.Headers *DomainHeadersConfig \`json:"headers,omitempty"\``, plus the same field on `UpdateDomainSettingsInput`.
  - `kubernetes.HeadersPolicyConfig.DisableRetryAfterHeader bool`.

- [ ] **Step 1: Write failing tests.**
  - `TestBuildClientTrafficPolicy_DisableRetryAfter`: `Headers{DisableRetryAfterHeader: true}` gives `spec.headers.disableRetryAfterHeader == true` with no `xForwardedClientCert`. With XFCC also set, both keys are in the same `headers` map (Review Focus 1). With false, there is no `disableRetryAfterHeader` key.
  - `TestDomainplan_RetryAfterWithoutMTLS`: a settings config with only `Headers.DisableRetryAfterHeader = true` yields `ctpConfig.Headers.DisableRetryAfterHeader == true`, and `XForwardedClientCert == nil`.
  - `TestUpdateDomainSettings_RetryAfterGated`: with the capability off, newly setting it fails with `ErrNeedsEnvoyGateway110`. Resubmitting the stored `true` passes. With the capability on, it passes.
- [ ] **Step 2: Run** `go test ./internal/kubernetes/ ./internal/domainplan/ ./internal/services/ -run 'RetryAfter' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement it.**
  - In domainplan, create `ctpConfig.Headers` when either XFCC or Retry-After needs it, and don't overwrite one with the other.
  - In the builder, emit the headers map when either field is present.
  - Persist `input.Headers` in the stored config.
  - Gate: `Set` is `*DisableRetryAfterHeader == true`, and `Changed` compares against the stored settings.
- [ ] **Step 4: Run** `go test ./internal/... -count=1 && go test ./internal/domainplan/ -run TestGolden -update-golden && git diff --stat -- internal/domainplan/testdata`. Expected: PASS, and only the new golden case changes.
- [ ] **Step 5: Commit:** `feat: domain setting to turn off the Retry-After header`

### Task 9: CORS origin regexes

**Files:**
- Modify: `internal/models/security_policy.go:71-78` (`CORSConfig`), and add `func (c *CORSConfig) Validate() error` in the same file
- Modify: `internal/kubernetes/securitypolicy_types.go:97-104`, and `buildCORSConfig` in `internal/kubernetes/securitypolicy.go`
- Modify: `internal/routeplan/securitypolicy.go` and `securitypolicy_features.go`, wherever `CORSPolicyConfig` is filled for general and client mode
- Modify: `internal/services/route_validation.go` (call `CORS.Validate` from `validateSecurityModeGeneral` and `validateSecurityModeClient`), `internal/services/route_write_service.go` (gate)
- Test: `internal/models/security_policy_test.go`, `internal/kubernetes/builders_test.go`, `internal/routeplan/golden_test.go` case, `internal/services/route_write_validation_internal_test.go`

**Interfaces:**
- Consumes: `checkGates` (Task 5), `capabilities.CapCORSOriginRegex`, stored policy from `securityPolicyRepo.GetByRouteID`.
- Produces: `CORSConfig.AllowOriginRegexes []string \`json:"allowOriginRegexes,omitempty"\``, and `CORSPolicyConfig.AllowOriginRegexes []string`.

- [ ] **Step 1: Write failing tests.**
  - `TestCORSConfig_Validate`: accepts `^https://[a-z]+\.example\.com$`. Rejects:
    - `""`
    - a 1025-character string
    - `(` (doesn't compile)
    - `\C`
    - `.*` (matches `*`)
    - `^\*$` (matches `*`)
  - `TestBuildSecurityPolicy_CORSOriginRegexes`: `cors.allowOriginRegexes` equals the input list, and the key is absent when the list is empty.
  - A golden case for general mode and one for client mode, each with one regex.
  - `TestRouteWrite_CORSRegexGated`: the same new, unchanged and changed table as Task 7. Compare with `slices.Equal` against the stored `SecurityPolicy.Config.CORS.AllowOriginRegexes`.
- [ ] **Step 2: Run** `go test ./internal/models/ ./internal/kubernetes/ ./internal/routeplan/ ./internal/services/ -run 'CORS' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement it.** Add the field, validation, builder output, mapping in both modes and the gate. Use `regexp.Compile` and `re.MatchString("*")`, and reject when `strings.Contains(p, "\\C")`.
- [ ] **Step 4: Run** `go test ./internal/... -count=1` after `-update-golden` for routeplan. Check that `git diff --stat -- internal/routeplan/testdata` shows only the new cases.
- [ ] **Step 5: Commit:** `feat: CORS origin regexes`

### Task 10: L4 client IP rules (model, validation, policy config)

**Files:**
- Modify: `internal/models/route.go:225-241` (`RouteConfig.ClientIPRules`), and add `internal/models/l4_client_ip_rules.go` with its test
- Modify: `internal/services/route_validation.go` (`ValidateL4RouteConfig`, line 682, validates the rules; `validateHTTPRouteConfig` and `validateGRPCRouteConfig` reject the field)
- Modify: `internal/services/route_write_service.go` (UDP gate)
- Create: `internal/routeplan/l4securitypolicy.go`, `internal/routeplan/l4securitypolicy_test.go`

**Interfaces:**
- Consumes: `checkGates` (Task 5), `capabilities.CapUDPClientIPRules`, `kubernetes.SecurityPolicyConfig`, `AuthorizationPolicyConfig`, `AuthorizationRulePolicyConfig`, `kubernetes.SecurityPolicyName`.
- Produces:
  - `type L4ClientIPRules struct { Allow []string \`json:"allow,omitempty"\`; Deny []string \`json:"deny,omitempty"\` }`
  - `RouteConfig.ClientIPRules *L4ClientIPRules \`json:"clientIPRules,omitempty"\``
  - `func (r *L4ClientIPRules) Normalize() error`, which validates and rewrites entries in place to their canonical prefix form.
  - `func (r *L4ClientIPRules) IsEmpty() bool`
  - `func BuildL4SecurityPolicyConfig(route *models.Route, stream *models.Stream) *kubernetes.SecurityPolicyConfig`. It returns nil when the rules are empty. The target is group `gateway.networking.k8s.io` with kind `TCPRoute` or `UDPRoute`; the group is the same for the v1 and v1alpha2 route types. The name is `SecurityPolicyName(route.K8sRouteName)`, the namespace is `stream.Namespace`, `RouteID` is `route.ID.String()`, `GatewayID` is `stream.ID.String()`, and authorization follows the spec's section 4 ordering.

- [ ] **Step 1: Write failing tests.**
  - `TestL4ClientIPRules_Normalize`:
    - `10.0.0.1` becomes `10.0.0.1/32`.
    - `2001:DB8::1` becomes `2001:db8::1/128`.
    - `10.0.0.0/8` stays the same.
    - `10.0.0.300` is rejected.
    - 101 entries are rejected.
    - A duplicate after normalization (`10.0.0.1` and `10.0.0.1/32` in allow) is rejected.
    - `10.0.0.1` in allow with `10.0.0.1/32` in deny is rejected with `in both allow and deny` (Review Focus 3).
  - `TestValidateRouteConfig_ClientIPRulesOnlyL4`: an HTTP or gRPC config with `ClientIPRules` set is rejected.
  - `TestBuildL4SecurityPolicyConfig`:
    - Deny-only gives `DefaultAction "Allow"` and one `Deny` rule.
    - Allow-only gives `DefaultAction "Deny"` and one `Allow` rule.
    - Both give `DefaultAction "Deny"` and rules `[Deny, Allow]` in that order.
    - Empty gives nil.
    - A UDP route targets `UDPRoute`.
  - `TestRouteWrite_UDPClientIPRulesGated`: a UDP create with rules and the capability off fails with `ErrNeedsEnvoyGateway110`. A TCP create with rules and the capability off passes. A UDP update with unchanged rules passes.
- [ ] **Step 2: Run** `go test ./internal/models/ ./internal/routeplan/ ./internal/services/ -run 'ClientIPRules|L4SecurityPolicy' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement it.**
  - Use `netip.ParsePrefix`, with a fallback to `netip.ParseAddr`, then `Masked()`.
  - Call `Normalize` in `ValidateL4RouteConfig`, so the stored value is the normalized one.
  - Gate UDP only.
- [ ] **Step 4: Run** `go test ./internal/... -count=1`. Expected: PASS.
- [ ] **Step 5: Commit:** `feat: client IP allow and deny rules for stream routes`

### Task 11: L4 deploy path and YAML preview

**Files:**
- Modify: `internal/services/route_deploy_service.go:384-412` (`deployL4`)
- Create: `internal/services/route_deploy_l4_security.go`
- Modify: `internal/services/route_yaml.go:~600-640` (L4 preview)
- Test: `internal/services/route_deploy_service_test.go` (or the existing L4 deploy test file), `internal/services/route_yaml_test.go`

**Interfaces:**
- Consumes: `routeplan.BuildL4SecurityPolicyConfig` (Task 10), `d.k8sPolicies.UpdateSecurityPolicy(ctx, projectID, cfg)`, `d.k8sPolicies.DeleteSecurityPolicy(ctx, projectID, namespace, name)`. Delete treats NotFound as success.
- Produces:
  - `func (d *routeDeploy) applyL4SecurityPolicy(ctx context.Context, route *models.Route, stream *models.Stream) error`. It updates the SecurityPolicy when the config is non-nil, and deletes it otherwise.
  - `func (d *routeDeploy) removeL4SecurityPolicy(ctx context.Context, route *models.Route, stream *models.Stream) error`.

- [ ] **Step 1: Write failing tests** with the mock policy applier:
  - `TestDeployL4_AppliesSecurityPolicyWhenRulesSet`: a create with allow rules calls `UpdateSecurityPolicy` once, with target kind `TCPRoute`.
  - `TestDeployL4_DeletesSecurityPolicyWhenRulesRemoved`: an update with no rules calls `DeleteSecurityPolicy` with `SecurityPolicyName(route.K8sRouteName)` and the stream namespace (Review Focus 4).
  - `TestDeployL4_DeleteRemovesSecurityPolicy`: a delete calls `DeleteSecurityPolicy`. When the delete returns an error, the result `errors.Is(err, ErrClusterCleanup)` and `routeRepo.Delete` is not called. When it returns nil, as the applier does for NotFound, the row is deleted.
  - `TestDeployL4_SecurityPolicyApplyFailureReturnsError`: an `UpdateSecurityPolicy` error is returned and `finishDeploy` isn't reached.
  - `TestL4RouteYAML_IncludesSecurityPolicy`: the preview for a route with rules contains `kind: SecurityPolicy` and `clientCIDRs`.
- [ ] **Step 2: Run** `go test ./internal/services/ -run 'DeployL4_|L4RouteYAML' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement it.**
  - In `deployL4`, call `applyL4SecurityPolicy` right after `applyBackendTrafficPolicy` for create and update.
  - In the delete branch, call `removeL4SecurityPolicy` after the BackendTrafficPolicy removal and wrap its error with `ErrClusterCleanup`, matching the existing pattern at lines 391-398.
  - In the preview, append the SecurityPolicy YAML when the config is non-nil.
- [ ] **Step 4: Run** `make mocks && go test ./internal/... -count=1`. Expected: PASS.
- [ ] **Step 5: Commit:** `feat: deploy and clean up stream route SecurityPolicies`

### Task 12: E2E cases

**Files:**
- Modify: `e2e/harness/version.go` (add `EG110Supported` and `SkipIfBelowEG110`), `e2e/harness/version_test.go`
- Create: `e2e/suites/stream/client_ip_rules_test.go`
- Create: `e2e/suites/traffic/eg110_features_test.go`
- Modify: `e2e/cmd/e2e-seed/main.go` only if the new cases need seed data

**Interfaces:**
- Consumes: `harness.NewStreamFixture`, `fx.Route`, `env.StreamGatewayAddr`, `harness.DialTCP`, `harness.DialUDP`, `env.Cfg.EnvoyGatewayVersion`, and the helpers used in `e2e/suites/traffic/btp_health_check_test.go`.
- Produces: `func EG110Supported(egVersion string) bool` and `func SkipIfBelowEG110(t *testing.T, egVersion string)`, with the same shape as `L4Supported` and `SkipIfL4Unsupported`.

- [ ] **Step 1: Write `TestEG110Supported`.** `1.9.5` is false, `1.10.0` true, `v1.10.1` true, `""` false. Run `go test -tags e2e ./e2e/harness/ -run EG110 -count=1`, expect FAIL, implement it, and rerun to expect PASS.
- [ ] **Step 2: Write `TestStreamTCPClientIPRules` in `client_ip_rules_test.go`.**
  - Use one stream on port `15110`, created like `TestStreamTCPTraffic`.
  - Run three sub-tests, each updating and approving the route and then dialing:
    1. `deny: ["0.0.0.0/0"]`: the dial fails within 30 s.
    2. `allow: ["192.0.2.0/24"]`: the dial fails.
    3. `allow: ["0.0.0.0/0"]`: the echo matches.
  - Because the policy applies asynchronously, a "fails" check retries for up to 30 s until a dial fails. A "succeeds" check retries until a dial succeeds.
  - Write `TestStreamUDPClientIPRules` the same way on UDP port `15111` with `DialUDP`, starting with `SkipIfBelowEG110`.
- [ ] **Step 3: Write `eg110_features_test.go`.** Each test starts with `SkipIfBelowEG110`:
  - `TestHealthCheckOptionsAccepted`: a route with `protocol: HTTP1` and `disableConnectionReuse: true`. Its BackendTrafficPolicy reaches `Accepted=True`, and traffic through the route returns 200.
  - `TestCORSOriginRegex`: a route allowing `^https://[a-z]+\.example\.com$`. A preflight with `Origin: https://app.example.com` returns `Access-Control-Allow-Origin: https://app.example.com`. One with `Origin: https://evil.test` returns no such header.
  - `TestRetryAfterToggleAccepted`: a domain with `disableRetryAfterHeader: true`. Its ClientTrafficPolicy reaches `Accepted=True`.
- [ ] **Step 4: Check that they compile.** Run `go build -tags e2e ./...`. Expected: success. They run in CI on the PR (Task 13).
- [ ] **Step 5: Commit:** `test(e2e): EG 1.10 features and stream client IP rules`

### Task 13: OpenAPI, AI prompts, verification and PR

**Files:**
- Modify: `docs/openapi/schemas/route.yaml`, `domain.yaml`, `security.yaml`, `stream.yaml` (where L4 route config is described), and the project capabilities path under `docs/openapi/paths`
- Regenerate: `cmd/server/openapi.yaml`
- Modify: `internal/ai/prompts.go:~62,295,371`, `internal/ai/chat_prompts.go`

**Interfaces:**
- Consumes: every field name produced in Tasks 3–11.

- [ ] **Step 1: Document the new fields in OpenAPI:**
  - `healthCheck.active.disableConnectionReuse`, `http.protocol` (enum) and `grpc.hostname`
  - `cors.allowOriginRegexes`
  - `settings.headers.disableRetryAfterHeader`
  - `config.clientIPRules.allow` and `.deny`
  - the five capability response keys
  
  Each EG 1.10-only field's description starts with `Requires Envoy Gateway 1.10 or later.`
- [ ] **Step 2: Regenerate the spec.** Run `make openapi && make openapi-check`. Expected: clean.
- [ ] **Step 3: Update the AI prompts.** Add the health check and CORS fields to the prompt schemas, each with `(Envoy Gateway 1.10 or later only)`. Run `go test ./internal/ai/ -count=1`. Expected: PASS.
- [ ] **Step 4: Run the `fastgateway-backend-verify` gate.** It runs `go build ./... && go test ./... -count=1 && go build -tags e2e ./... && make mocks && make mocks-check && make openapi-check`. Expected: every step passes. Paste any failure into the PR description; don't hide it.
- [ ] **Step 5: Commit:** `docs: OpenAPI and AI prompts for EG 1.10 fields`
- [ ] **Step 6: Push and open the PR,** after the user OKs it. Push `feat/envoy-gateway-1.10`, open a PR to `main` titled `feat: support Envoy Gateway 1.10`, and end the body with `🤖 Generated with [Claude Code](https://claude.com/claude-code)`. Bind it with the ccd_pr tools and read CI. The smoke test runs on EG 1.10.1, and the full compatibility matrix is a manual dispatch before release.

---

## Not in this plan

- **Frontend (frontend-v2).** It gets its own plan once this PR's API is fixed. It covers the greyed-out fields with their two notes, the new inputs on both route pages, the domain settings Headers sub-section, `L4RouteForm` IP rules, detail pages and approval diff display, and the payload builder tests.
- **Release.** Tagging v0.7.0, helm chart 1.6.0 with its README line, the site compatibility matrix and feature docs, and the release notes text from spec section 6.
