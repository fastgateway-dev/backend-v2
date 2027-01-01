# ECDH curves and HTTP/3 with mutual TLS — backend implementation plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Validate domain `tls.ecdhCurves`, block HTTP/3 with mutual TLS on Envoy Gateway 1.7, warn about it on every other version, and prove PQC and the HTTP/3 curve behavior on kind.

**Architecture:** The curve check lives in `TLSSettingsConfig.Validate()`. The EG 1.7 rule is a hidden capability plus one check in `UpdateDomainSettings`, beside the Retry-After check. The warning joins `mtlsNoCAWarning` in `applyEnvoyGatewayClientTrafficPolicy`. E2E uses Go's `crypto/tls` for TCP and a separate quic-go module for HTTP/3.

**Tech Stack:** Go 1.26, gin, gorm, testify, kind e2e (`//go:build e2e`), quic-go (probe module only).

**Spec:** `docs/superpowers/specs/2027-01-01-pqc-ecdh-curves-and-http3-mtls-design.md`

## Global Constraints

- Accepted curve names, exact and case-sensitive: `X25519MLKEM768`, `X25519`, `P-256`, `P-384`, `P-521`. No aliases.
- Curve error, verbatim: `invalid ecdhCurves entry "<entry>": use one of X25519MLKEM768, X25519, P-256, P-384, P-521`. Empty entry and duplicate get their own messages: `ecdhCurves has an empty entry` and `ecdhCurves lists "<entry>" more than once`.
- New capability name: `http3WithClientValidation` (`capabilities.CapHTTP3WithClientValidation`): Envoy Gateway ≥ 1.8, `Exposed: false`, `DefaultWhenUnknown: true`.
- EG 1.7 error, verbatim: `HTTP/3 can't be combined with mutual TLS on Envoy Gateway 1.7: Envoy rejects the HTTP/3 listener. Turn one of them off, or upgrade to Envoy Gateway 1.8 or later.` Wrapped in `ErrInvalidDomainSettings` (HTTP 400).
- Warning, verbatim: `HTTP/3 is off for this domain while mutual TLS is on: Envoy Gateway serves it over HTTP/1.1 and HTTP/2 only, and clients still need a certificate.`
- "mTLS on" means `MTLS != nil && MTLS.Enabled`, optional or required. "HTTP/3 on" means `HTTP3 != nil && HTTP3.Enabled`.
- The EG 1.7 rule rejects only a new or changed combination: compared with the stored settings row. A missing row counts as "not stored".
- quic-go must not enter the backend module's `go.mod`.
- Every commit ends with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`. Nothing is pushed.

## Review Focus

1. A stored domain that already has HTTP/3 and mTLS, on EG 1.7, must still save an unrelated edit (Task 2 test "stored combination resubmitted").
2. A domain with mTLS but no CA and HTTP/3 must return both warnings, in the order no-CA first, then HTTP/3 (Task 3 test).
3. Turning HTTP/3 on for a domain that already stores mTLS counts as a new combination on EG 1.7 (Task 2 test "http3 added to stored mtls").
4. An empty `ecdhCurves` list (`[]`) is not an error and writes nothing (Task 1 test).
5. The probe must not fail CI when QUIC can't reach the gateway through kind; it skips with a reason (Task 5).

---

### Task 1: ECDH curves check, OpenAPI and AI prompt

**Files:**
- Modify: `internal/models/domain_settings.go` (`TLSSettingsConfig.Validate`, around line 364)
- Test: `internal/models/domain_settings_test.go` (create the test function there; create the file if missing)
- Modify: `docs/openapi/schemas/domain.yaml:403-407`, regenerate `cmd/server/openapi.yaml`
- Modify: `internal/ai/chat_prompts.go:72`

**Interfaces:**
- Produces: `models.AllowedECDHCurves []string` (the five names, in the order above), used by error text and docs.

- [ ] **Step 1: Write the failing test** `TestTLSSettingsConfig_ValidateECDHCurves`, a table test calling `(&models.TLSSettingsConfig{ECDHCurves: c}).Validate()`:
  - each of the five names alone → nil
  - `{"X25519MLKEM768","X25519","P-256"}` → nil
  - `nil` and `[]string{}` → nil
  - `{"x25519"}` → error equal to `invalid ecdhCurves entry "x25519": use one of X25519MLKEM768, X25519, P-256, P-384, P-521`
  - `{"prime256v1"}`, `{"X448"}` → same error shape with that entry
  - `{"X25519",""}` → `ecdhCurves has an empty entry`
  - `{"X25519","X25519"}` → `ecdhCurves lists "X25519" more than once`
- [ ] **Step 2: Run it and see it fail:** `go test ./internal/models -run TestTLSSettingsConfig_ValidateECDHCurves -count=1` → FAIL.
- [ ] **Step 3: Implement** the check inside `Validate()`, after the version checks. Entries are not trimmed; `" X25519"` is an unknown name.
- [ ] **Step 4: Run it and see it pass**, then `go test ./internal/... -count=1` (the existing golden `ctp-tls-configured` uses `X25519, P-256` and must stay unchanged).
- [ ] **Step 5: OpenAPI.** Set the `ecdhCurves` description to: `ECDH key-exchange curves in order of preference. Accepted names: X25519MLKEM768, X25519, P-256, P-384, P-521. Leave unset to use Envoy's default: X25519MLKEM768, X25519, P-256 on Envoy Gateway 1.10 (post-quantum); X25519, P-256 on 1.7–1.9.` Run `make openapi && make openapi-check` (clean).
- [ ] **Step 6: AI prompt.** Change line 72 to `- **TLS**: Profile presets (modern/intermediate/compatible/custom), min/max version, ciphers, ECDH curves (X25519MLKEM768, X25519, P-256, P-384, P-521; unset uses Envoy's default, post-quantum on Envoy Gateway 1.10)`. Run `go test ./internal/ai -count=1`.
- [ ] **Step 7: Commit** `feat: validate domain ECDH curves`.

### Task 2: Block HTTP/3 with mutual TLS on Envoy Gateway 1.7

**Files:**
- Modify: `internal/capabilities/capabilities.go` (const and `Registry` entry)
- Test: `internal/capabilities/capabilities_test.go` (extend the existing Evaluate table)
- Modify: `internal/services/domain_settings.go` (new `checkHTTP3WithMTLS`, called in `UpdateDomainSettings` right after `checkRetryAfterToggle`)
- Test: `internal/services/domain_settings_test.go`

**Interfaces:**
- Consumes: `checkGates`-style capability lookup through `s.capabilities.Has(ctx, projectID, name)`; `s.settingsRepo.GetByDomainID`.
- Produces: `capabilities.CapHTTP3WithClientValidation = "http3WithClientValidation"`; `services.ErrHTTP3WithMTLSOnEG17` (sentinel whose message is the EG 1.7 error) — the returned error wraps both `ErrInvalidDomainSettings` and it.

- [ ] **Step 1: Capability test.** Add rows to the Evaluate table: EG `1.7.5` → `http3WithClientValidation` false; `1.8.4`, `1.10.1` → true; `""` and `"unknown"` → true. Confirm it is not in the exposed set (the handler test that lists exposed capabilities must not change).
- [ ] **Step 2: Run, see it fail; add** the const and the registry entry (EG source, 1.8, `Exposed: false`, `DefaultWhenUnknown: true`); run, see it pass.
- [ ] **Step 3: Service test** `TestUpdateDomainSettings_HTTP3WithMTLS`, modelled on `TestUpdateDomainSettings_RetryAfterGated` (same mocks from `newTestDomainServiceWithK8s`). Add a stub type answering only `CapHTTP3WithClientValidation`. Rows (`capable=false` means EG 1.7):

  | name | capable | input | stored | want |
  |---|---|---|---|---|
  | required mtls, no row | false | http3 on, mtls on | ErrRecordNotFound | `ErrHTTP3WithMTLSOnEG17` and `ErrInvalidDomainSettings` |
  | optional mtls | false | http3 on, mtls on+optional | empty row | same error |
  | http3 added to stored mtls | false | http3 on, mtls on | row with mtls on only | same error |
  | stored combination resubmitted | false | http3 on, mtls on | row with both | nil |
  | only http3 | false | http3 on | empty row | nil |
  | only mtls | false | mtls on | empty row | nil |
  | EG 1.8+ | true | http3 on, mtls on | empty row | nil |
  | unreadable settings | false | http3 on, mtls on | error `database down` | that error |

  Also assert that on a rejected row `CreateClientTrafficPolicy` was never called.
- [ ] **Step 4: Run, see it fail; implement** `checkHTTP3WithMTLS(domain, input)`: return nil unless both are on in the input; load the stored row (ignore `gorm.ErrRecordNotFound`, return other errors); return nil if the stored row has both on; return nil if the capability is present; else return `fmt.Errorf("%w: %w", ErrInvalidDomainSettings, ErrHTTP3WithMTLSOnEG17)`. A nil `s.capabilities` skips the check, like `checkGates`.
- [ ] **Step 5: Run it and see it pass;** run `go test ./internal/services ./internal/capabilities ./internal/handlers -count=1`.
- [ ] **Step 6: Commit** `feat: reject HTTP/3 with mutual TLS on Envoy Gateway 1.7`.

### Task 3: Warning for HTTP/3 with mutual TLS

**Files:**
- Modify: `internal/services/domain_settings.go` (`const http3MTLSWarning`, appended in `applyEnvoyGatewayClientTrafficPolicy` after the no-CA warning)
- Test: `internal/services/domain_service_test.go`, next to `TestDomainService_UpdateDomainSettings_MTLSNoCAAnywhere_ReturnsWarning`

- [ ] **Step 1: Write failing tests**, reusing `mtlsWarningTestDomain` and `setupMTLSWarningTestMocks`:
  - http3 on + mtls on with a domain CA → warnings exactly `[http3MTLSWarningText]`
  - http3 on + mtls on with no CA anywhere → `[mtlsNoCAWarningText, http3MTLSWarningText]`
  - http3 on, mtls off → no warnings
  - mtls on + optional, http3 on, with a CA → `[http3MTLSWarningText]`
  Define `http3MTLSWarningText` in the test file with the verbatim text from Global Constraints.
- [ ] **Step 2: Run, see them fail; implement;** run, see them pass. The warning needs no capability lookup: on EG 1.7 the save never reaches the apply.
- [ ] **Step 3: Run** `go test ./internal/services -count=1`.
- [ ] **Step 4: Commit** `feat: warn that HTTP/3 stays off with mutual TLS`.

### Task 4: E2E for PQC curves and the HTTP/3 + mTLS rule

**Files:**
- Modify: `e2e/harness/gateway.go` (new method beside `TLSServedChain`)
- Test: `e2e/harness/gateway_stub_test.go` only if the file already unit-tests dial helpers; otherwise none
- Create: `e2e/suites/domain/ecdh_curves_test.go`
- Create: `e2e/suites/domain/http3_mtls_test.go`
- Modify: `e2e/suites/domain/domain_settings_helpers_test.go` (a variant of `updateDomainSettings` that also returns `warnings`)

**Interfaces:**
- Produces: `func (g *Gateway) HandshakeCurve(ctx context.Context, curves []tls.CurveID) (tls.CurveID, error)` — dials `gatewayAddr()` with `InsecureSkipVerify`, SNI `cfg.GatewayDomain`, `CurvePreferences: curves`, `MinVersion: tls.VersionTLS13`, and returns `ConnectionState().CurveID`.
- Produces: `func updateDomainSettingsWithWarnings(ctx, projectID, domainID string, input services.UpdateDomainSettingsInput) (models.DomainSettingsConfig, []string, error)` decoding `{"settings":…, "warnings":[…]}`.

Every test calls `cleanupDomainSettings(t, false)` first and registers `cleanupDomainSettings(t, true)`, and waits for the ClientTrafficPolicy with `harness.WaitForNamedPolicyAccepted` (pattern: `eg110_retry_after_test.go`). Handshakes retry with the suite's existing polling helper until `routeLiveTimeout`, because a new policy takes a moment to reach Envoy.

- [ ] **Step 1: `TestECDHCurvesDefault`:** no curves set. Offer only `tls.X25519MLKEM768`. On `harness.EG110Supported(version)`: handshake succeeds and the curve is `tls.X25519MLKEM768`. Otherwise: the handshake fails (poll until the first successful baseline handshake with default Go curves proves the domain is live, then assert PQC-only fails).
- [ ] **Step 2: `TestECDHCurvesExplicitPQC`:** set `ecdhCurves: ["X25519MLKEM768","X25519","P-256"]`; PQC-only handshake succeeds with `tls.X25519MLKEM768` on every arm.
- [ ] **Step 3: `TestECDHCurvesWithoutPQC`:** set `["X25519","P-256"]`; PQC-only handshake fails on every arm, and a handshake offering `tls.X25519` succeeds with `tls.X25519`.
- [ ] **Step 4: `TestECDHCurvesRejectsUnknown`:** set `["x25519"]`; the API returns 400 (`*harness.StatusError`, `StatusCode == 400`) whose body contains `invalid ecdhCurves entry "x25519"`.
- [ ] **Step 5: `TestHTTP3WithMTLS`:** enable mTLS with a CA using the same setup as `setupMTLSStrict` in `mtls_strict_test.go`, then save with `http3: {enabled: true}` added.
  - EG 1.7 (`!harness.L4Supported(version)`, which is exactly "below 1.8"): 400 whose body contains `HTTP/3 can't be combined with mutual TLS on Envoy Gateway 1.7`.
  - EG ≥ 1.8: 200; `warnings` contains the verbatim warning; the live ClientTrafficPolicy's `status.ancestors[*].conditions` eventually has a condition with `type: Warning` and `reason: UnsupportedHTTP3ClientValidation`.
- [ ] **Step 6: Build** `go build -tags e2e ./...` and `go vet -tags e2e ./e2e/...`. The suites run only in CI.
- [ ] **Step 7: Commit** `test(e2e): PQC curves and HTTP/3 with mutual TLS`.

### Task 5: HTTP/3 curve probe

**Files:**
- Create: `e2e/tools/http3probe/go.mod` (module `github.com/fastgateway-dev/backend-v2/e2e/tools/http3probe`, `go 1.26.0`), `go.sum`, `main.go`
- Create: `e2e/suites/domain/http3_curves_test.go`

**Interfaces:**
- Probe CLI: `go run . -addr <ip:port> -sni <host> -curve X25519MLKEM768|X25519 -timeout 10s`. Prints one JSON line to stdout: `{"connected":bool,"curve":"<name or empty>","error":"<text or empty>"}`, exit code 0 in every case (the caller decides).

- [ ] **Step 1: Write `main.go`:** dial with `quic.DialAddr` using a `tls.Config{InsecureSkipVerify: true, ServerName: sni, NextProtos: []string{"h3"}, CurvePreferences: []tls.CurveID{curve}}`; on success read `conn.ConnectionState().TLS.CurveID` and map it to its name with `tls.CurveID.String()`. `go mod tidy` in that directory. Confirm the backend root `go.mod` has no `quic-go` line.
- [ ] **Step 2: `TestHTTP3CurveProbe`** (`harness.SkipIfBelowEG110`): enable `http3: {enabled: true}` only (no mTLS), wait for the policy, then run the probe with `exec.CommandContext(ctx, "go", "run", ".", …)` and `cmd.Dir` set to the probe directory (path resolved from the test file with `runtime.Caller`), `-addr env.Cfg.GatewayIP:env.Cfg.GatewayPort`, `-sni env.Cfg.GatewayDomain`, `-curve X25519MLKEM768`.
  - Poll the probe until `routeLiveTimeout`. If it never connects, `t.Skip("HTTP/3 not reachable through kind: <last error>; docs keep the 'may not apply to HTTP/3' wording")`.
  - Then set `ecdhCurves: ["X25519","P-256"]` (keeping HTTP/3 on), wait for the policy, run the PQC-only probe again, and record the outcome.
  - `t.Logf` one line: `HTTP3_CURVE_RESULT curve-list-applies=<true|false> default=<curve> restricted=<connected/curve>`. Also append it to `$GITHUB_STEP_SUMMARY` when that variable is set. The test passes in both outcomes; it only fails on setup errors.
- [ ] **Step 3: Build** `go build -tags e2e ./...`, and `go vet ./...` inside `e2e/tools/http3probe`.
- [ ] **Step 4: Commit** `test(e2e): probe whether HTTP/3 honors the ECDH curve list`.

### Task 6: Verify gate and stop before the PR

- [ ] **Step 1:** Run the `fastgateway-backend-verify` gate: `go build ./...`, `go test ./... -count=1`, `go build -tags e2e ./...`, `make mocks && make mocks-check`, `make openapi && make openapi-check`. All clean.
- [ ] **Step 2:** `git log --oneline origin/main..HEAD` shows one commit per task plus the two design commits. Stop and ask the user before pushing or opening the PR. The PR body names the e2e arms that exercise each behavior and asks for a manual `e2e-compatibility` run, since the PR's own CI covers only EG 1.10.1.
