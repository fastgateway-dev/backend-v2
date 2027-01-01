# ML-DSA certificates — backend implementation plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Issue ML-DSA certificates through the cert-manager integration, gate them on Envoy Gateway 1.10, validate key specs for every algorithm, and let a domain accept ML-DSA client certificates.

**Architecture:** One key-spec validator shared by issuer and managed-certificate creation. One new exposed capability (`mldsaCertificates`, EG ≥ 1.10) used by the shared `checkGates` helper for certificates and for the new domain mTLS flag. The ClientTrafficPolicy builder expands the flag into a fixed `signatureAlgorithms` list. The backend moves to Go 1.27 so `crypto/x509` understands ML-DSA.

**Tech Stack:** Go 1.27, gin, gorm, cert-manager v1.22 CRDs (unstructured), Envoy Gateway ClientTrafficPolicy. Verify gate: the `fastgateway-backend-verify` skill.

**Spec:** `docs/superpowers/specs/2027-01-01-mldsa-certificates-design.md` (sections 1–4, decisions 1–22).

## Global Constraints

- Key algorithms, exact: `RSA`, `ECDSA`, `MLDSA`. Sizes: RSA 2048/3072/4096, ECDSA 256/384/521, MLDSA 44/65/87.
- Defaults when `keySize` is 0: RSA 2048 for leaf certificates and 4096 for CAs; ECDSA 256; MLDSA 65 (leaf and CA). Algorithm default stays `RSA`.
- Key-spec errors, verbatim: `unsupported key algorithm "<alg>": use RSA, ECDSA or MLDSA` and `invalid key size <n> for <alg>: use one of <list>` where `<list>` is `2048, 3072, 4096` / `256, 384, 521` / `44, 65, 87`.
- Capability name `mldsaCertificates` (`CapMLDSACertificates`), built with `eg110(..., true)`; capabilities endpoint key `mldsaCertificatesAvailable`.
- Certificate gate error: the existing `checkGates` error with field `ML-DSA certificates` (reads `ML-DSA certificates requires Envoy Gateway 1.10 or later`) returned as a 400.
- Domain flag: `mtls.acceptMLDSAClientCertificates` (`AcceptMLDSAClientCertificates bool`, JSON `acceptMLDSAClientCertificates,omitempty`).
- Flag errors, verbatim, wrapped in `ErrInvalidDomainSettings`: `ML-DSA client certificates need mutual TLS to be on.` and `Remove the custom signature algorithms to use ML-DSA client certificates: they would replace them.`
- Rendered list, exact order: `mldsa65, mldsa44, mldsa87, ed25519, ecdsa_secp256r1_sha256, rsa_pss_rsae_sha256, rsa_pkcs1_sha256, ecdsa_secp384r1_sha384, rsa_pss_rsae_sha384, rsa_pkcs1_sha384, ecdsa_secp521r1_sha512, rsa_pss_rsae_sha512, rsa_pkcs1_sha512`.
- Existing golden files must not change (byte-identical rendered-Gateway invariant).
- No inline `if dep != nil` guards on wired deps (`TestNoWiringNilGuardsRemain`).
- Commits end with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`. Nothing is pushed.

## Review Focus

1. A stored `acceptMLDSAClientCertificates: true` with mTLS turned off must save and render no `signatureAlgorithms` (Task 5 test).
2. An ECDSA leaf created with no `keySize` must now get 256, not 2048 (Task 2 test).
3. An ML-DSA CSR on EG 1.9 must get the 400 even though `keyAlgorithm` in the request body says `RSA` or is empty (Task 4 test).
4. An existing certificate row with an old invalid spec (e.g. ECDSA 2048) must still list, export and delete: validation runs on create only (Task 2 test via a list/export of a stored row, or a code check that no read path calls the validator).
5. Domains without the flag render byte-identical ClientTrafficPolicies (Task 5: existing goldens unchanged).

---

### Task 1: Go 1.27

**Files:**
- Modify: `go.mod` (`go 1.26.0` → `go 1.27.0`; run `go mod tidy`)
- Modify: `Dockerfile` (`golang:1.26-alpine` → `golang:1.27-alpine`; runtime `alpine:3.19` unchanged)
- Modify: `.github/workflows/main.yml`, `e2e.yml`, `e2e-certificate.yml` (`go-version: '1.26'` → `'1.27'`)

- [ ] **Step 1:** Make the five changes. Check `e2e/tools/http3probe/go.mod` is already ≥ 1.27 and leave it.
- [ ] **Step 2:** The full gate: `go build ./...`, `go test ./... -count=1`, `go build -tags e2e ./...`, `make mocks-check`, `make openapi-check`. Report any behaviour change Go 1.27 causes (vet or test failures) and fix only what the bump broke.
- [ ] **Step 3: Commit** `build: move to Go 1.27`.

### Task 2: Key-spec validation and defaults

**Files:**
- Create: `internal/services/key_spec.go`, `internal/services/key_spec_test.go`
- Modify: `internal/services/certificate_issuer_service.go` (self-signed CA branch, ~line 115-125), `internal/services/managed_certificate_service.go` (`Create`, ~line 247-253)
- Test: golden files for `CACertificate` and `LeafCertificate` with `MLDSA`/65 under `internal/kubernetes/testdata/golden/certmanager/` (add cases to the existing golden test; the builders themselves shouldn't need changes, since they never set `encoding` or `signatureAlgorithm`)
- Modify: `docs/openapi/` sources for the issuer and certificate `keyAlgorithm`/`keySize` fields, then `make openapi`

**Interfaces:**
- Produces: `func resolveKeySpec(alg string, size int, isCA bool) (string, int, error)` — applies the defaults from Global Constraints (empty `alg` → `RSA`), then validates. Returns the resolved algorithm and size.
- Produces: `var ErrInvalidKeySpec = errors.New("invalid key spec")`. The returned errors' `Error()` text is exactly the verbatim message from Global Constraints, and `errors.Is(err, ErrInvalidKeySpec)` is true (use a small error type with an `Is` method, since wrapping with `%w` would change the text).

- [ ] **Step 1: Failing tests** (`key_spec_test.go`, table):
  - `("", 0, false)` → `RSA, 2048`; `("", 0, true)` → `RSA, 4096`
  - `("ECDSA", 0, false)` → `ECDSA, 256`; `("ECDSA", 0, true)` → `ECDSA, 256`
  - `("MLDSA", 0, false)` → `MLDSA, 65`; `("MLDSA", 0, true)` → `MLDSA, 65`
  - `("MLDSA", 87, true)` passes; `("RSA", 3072, false)` passes; `("ECDSA", 521, false)` passes
  - `("MLDSA", 2048, false)` → `invalid key size 2048 for MLDSA: use one of 44, 65, 87`
  - `("ECDSA", 2048, false)` → `invalid key size 2048 for ECDSA: use one of 256, 384, 521`
  - `("RSA", 1024, false)` → `invalid key size 1024 for RSA: use one of 2048, 3072, 4096`
  - `("Ed25519", 0, false)` and `("mldsa", 65, false)` → `unsupported key algorithm "<alg>": use RSA, ECDSA or MLDSA`
  - every error `errors.Is(err, ErrInvalidKeySpec)`
- [ ] **Step 2:** Run → FAIL. Implement. Run → PASS.
- [ ] **Step 3: Wire it.** Replace the inline defaults in both `Create`s with `resolveKeySpec`. On error, return before any repository write or cluster apply. Managed-certificate `Create` in CSR mode skips this (Task 4 derives the spec from the CSR). Add service tests: issuer `Create` with `ECDSA`/0 stores 256; managed `Create` with `MLDSA`/44 stores `MLDSA`/44; invalid spec returns the error and calls no repo `Create` and no `ApplyNamespaced` (assert on the mocks).
- [ ] **Step 4: Handlers.** Confirm the issuer and certificate create handlers return 400 for `ErrInvalidKeySpec` (the certificate handler already returns 400 for `Create` errors; check the issuer handler and add an `errors.Is` branch if it returns 500). Handler test for each.
- [ ] **Step 5: Goldens.** Add golden cases `ca-certificate-mldsa.yaml` and `leaf-certificate-mldsa.yaml` (`privateKey: {algorithm: MLDSA, size: 65}`, no `encoding`, no `signatureAlgorithm`). Existing goldens unchanged.
- [ ] **Step 6: OpenAPI** descriptions list the algorithms, sizes and defaults. `make openapi && make openapi-check`.
- [ ] **Step 7:** Gate, then **commit** `feat: validate certificate key specs and add ML-DSA`.

### Task 3: The `mldsaCertificates` capability

**Files:**
- Modify: `internal/capabilities/capabilities.go` (+ test), `internal/handlers/project_handler.go` (capabilities response, ~line 352) (+ test)

**Interfaces:**
- Produces: `capabilities.CapMLDSACertificates = "mldsaCertificates"`, registered as `eg110(CapMLDSACertificates, true)`; response key `mldsaCertificatesAvailable`.

- [ ] **Step 1: Failing tests:** registry row is EG ≥ 1.10, exposed, `DefaultWhenUnknown: false`; `Evaluate` gives false for EG 1.9.1 and unknown, true for 1.10.1; the capabilities endpoint returns `mldsaCertificatesAvailable`.
- [ ] **Step 2:** Implement, run tests, **commit** `feat: add the mldsaCertificates capability`.

### Task 4: Gate ML-DSA certificates and read ML-DSA CSRs

**Files:**
- Modify: `internal/services/managed_certificate_service.go` (struct, deps, `Create`, `validateCSRPEM`), `cmd/server/main.go` (wiring), tests in `internal/services/managed_certificate_service_test.go`

**Interfaces:**
- Consumes: Task 2 `resolveKeySpec`; Task 3 `CapMLDSACertificates`; existing `checkGates(ctx, caps l4VersionResolver, projectID, []gatedValue)`.
- Produces: `ManagedCertificateServiceDeps.Capabilities l4VersionResolver` (required, panics if nil like the other deps); `func csrKeySpec(csrPEM string) (alg string, size int, err error)` returning `MLDSA` + 44/65/87 for ML-DSA CSRs (Go 1.27 `x509.MLDSA44/65/87` public key algorithms), `ECDSA` + curve bits, `RSA` + modulus bits; other key types return `unsupported key algorithm` via `ErrInvalidKeySpec`.

- [ ] **Step 1: Failing tests:**
  - managed `Create` with `MLDSA` on a project whose caps report `mldsaCertificates=false` → error text `ML-DSA certificates requires Envoy Gateway 1.10 or later`, no repo write, no apply;
  - same with caps true → proceeds;
  - CSR mode with an ML-DSA-65 CSR (generate it in the test with Go 1.27 `crypto/mldsa`) on caps false → the same error, even when the request's `keyAlgorithm` is `RSA` or empty;
  - CSR mode with an ML-DSA-65 CSR on caps true → stored `Config.KeyAlgorithm == "MLDSA"`, `KeySize == 65`;
  - CSR mode with an ECDSA P-256 CSR → stored `ECDSA`/256 (today it's stored as `RSA`/2048: this fixes that too);
  - `validateCSRPEM` accepts an ML-DSA CSR.
- [ ] **Step 2:** Implement. The gate runs in `Create` (submit time) only, not in `OnApproved`. Use `checkGates` with `gatedValue{Capability: capabilities.CapMLDSACertificates, Field: "ML-DSA certificates", Set: alg == "MLDSA", Changed: alg == "MLDSA"}`. Wire `Capabilities` in `cmd/server/main.go` with the same capability resolver the domain and route services use.
- [ ] **Step 3:** Confirm the create handler maps `ErrNeedsEnvoyGateway110` to 400 (handler test). `make mocks && make mocks-check` if an interface changed.
- [ ] **Step 4:** Gate, **commit** `feat: require Envoy Gateway 1.10 for ML-DSA certificates`.

### Task 5: Accept ML-DSA client certificates on a domain

**Files:**
- Modify: `internal/models/domain_settings.go` (`DomainMTLSConfig`), `internal/services/domain_settings.go` (`UpdateDomainSettings` checks, next to `checkHTTP3WithMTLS`), `internal/domainplan/clienttrafficpolicy.go` (~line 63-70), golden tests under `internal/domainplan/testdata/golden/`, `docs/openapi/schemas/domain.yaml` + `make openapi`, `internal/ai/chat_prompts.go` (one line on the flag, marked EG 1.10 or later)

**Interfaces:**
- Consumes: Task 3 `CapMLDSACertificates`; `checkGates`; the stored settings row load already used by `checkHTTP3WithMTLS`.
- Produces: `DomainMTLSConfig.AcceptMLDSAClientCertificates bool`; `domainplan.MLDSAClientSignatureAlgorithms []string` (the exact list).

- [ ] **Step 1: Failing builder tests:**
  - mTLS on + flag on + no custom list → CTP `tls.signatureAlgorithms` is exactly the list (golden `ctp-mtls-mldsa-client.yaml`);
  - flag on + mTLS off → no `signatureAlgorithms`;
  - flag on + mTLS on with TLS versions set → the list is added alongside the versions;
  - all existing goldens unchanged.
- [ ] **Step 2: Failing service tests** (`UpdateDomainSettings`, table):
  - flag newly true, mTLS off → `ML-DSA client certificates need mutual TLS to be on.` (400 via `ErrInvalidDomainSettings`);
  - flag stored true, mTLS turned off in this save → saves;
  - flag true + non-empty `tls.signatureAlgorithms` → `Remove the custom signature algorithms to use ML-DSA client certificates: they would replace them.`;
  - flag newly true on caps false → `ML-DSA client certificates requires Envoy Gateway 1.10 or later` (field `ML-DSA client certificates`);
  - flag stored true, unchanged, caps false → saves;
  - flag true on caps true → saves and applies.
- [ ] **Step 3:** Implement. The builder renders the list only when `MTLS.Enabled && MTLS.AcceptMLDSAClientCertificates` and `TLS.SignatureAlgorithms` is empty; build the `TLSPolicyConfig` even when `config.TLS` is empty in that case.
- [ ] **Step 4:** OpenAPI description and AI prompt line. `make openapi && make openapi-check`.
- [ ] **Step 5:** Gate, **commit** `feat: accept ML-DSA client certificates on a domain`.

### Task 6: E2E

**Files:**
- Modify: `.github/workflows/e2e-certificate.yml` (cert-manager `v1.16.2` → `v1.22.0`; replace `--set installCRDs=true` with `--set crds.enabled=true`; add `--set featureGates=MLDSAPrivateKeys=true --set webhook.featureGates=MLDSAPrivateKeys=true`)
- Modify: `e2e/suites/certificate/server_managed_cert_test.go` (`createSelfSignedCAIssuer` gains an algorithm/size variant)
- Create: `e2e/suites/certificate/mldsa_test.go`
- Modify: `e2e/tools/http3probe/main.go` (add `-insecure`-style leaf reporting: a `leafKeyAlgorithm` field in the JSON line from `ConnectionState().PeerCertificates[0].PublicKeyAlgorithm.String()`)

- [ ] **Step 1: Workflow.** Before changing it, check cert-manager v1.22.0's supported Kubernetes versions include 1.35 (the kind node). If not, stop and report. Keep the readiness waits.
- [ ] **Step 2: Tests** (`//go:build e2e`):
  - `TestMLDSACertificateRejectedBelowEG110`: skip at EG ≥ 1.10; creating an `MLDSA` managed certificate returns 400 with the gate message.
  - `TestMLDSAServerCertificate` (`harness.SkipIfBelowEG110`): ML-DSA-65 self-signed CA issuer → ML-DSA-65 server certificate → attach to the seeded domain → a Go 1.27 `crypto/tls` client that trusts only that CA completes a TLS 1.3 handshake and sees `PeerCertificates[0].PublicKeyAlgorithm == x509.MLDSA65`. Reuse the polling used by `TestServerManagedCertServedByGateway` for issuance, distribution and the listener picking up the Secret.
  - `TestMLDSAClientCertificateMTLS` (`SkipIfBelowEG110`): ML-DSA-65 CA issuer → ML-DSA-65 client certificate (managed key, exported) → domain mTLS on with that CA and `acceptMLDSAClientCertificates: true` → request with the client certificate gets 200; flag off → the handshake or request fails; a classical (ECDSA) client certificate from a second CA also trusted by the domain gets 200 with the flag on. Reuse the helpers in `client_managed_cert_test.go` and restore the domain settings in cleanup.
  - `TestMLDSAServerCertificateHTTP3` (`SkipIfBelowEG110`): with HTTP/3 on and the ML-DSA server certificate attached, run the HTTP/3 probe; log `HTTP3_MLDSA_RESULT connected=<bool> leaf=<alg>` and write it to `$GITHUB_STEP_SUMMARY`. The test passes either way (it records the fact for the docs and the frontend warning); it fails only on setup errors. Build the probe as `http3_curves_test.go` does.
- [ ] **Step 3:** `go build -tags e2e ./...`, `go vet -tags e2e ./e2e/...`, `(cd e2e/tools/http3probe && go vet ./...)`. The tests run only in CI.
- [ ] **Step 4: Commit** `test(e2e): ML-DSA certificates on cert-manager 1.22`.

### Task 7: Verify gate and stop before the PR

- [ ] **Step 1:** The `fastgateway-backend-verify` gate in full. Confirm `git diff origin/main -- internal/**/testdata/golden` shows only added files.
- [ ] **Step 2:** Stop and ask the user before pushing or opening the PR. The PR description must ask for a manual `e2e-compatibility` run (the PR's CI runs only EG 1.10.1) and call out the `HTTP3_MLDSA_RESULT` line.
