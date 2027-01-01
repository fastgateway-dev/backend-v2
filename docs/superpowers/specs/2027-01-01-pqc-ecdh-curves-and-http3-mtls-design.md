# ECDH curves, post-quantum default, and HTTP/3 with mutual TLS

Status: approved design, 2027-01-01. Repos: backend-v2, frontend-v2, fastgateway-site.

## Goal

1. Let a domain set its TLS key-exchange curves (`ecdhCurves`) from the settings page, and keep relying on Envoy's default when it is empty. On Envoy Gateway 1.10 that default is already post-quantum.
2. Warn when a domain turns on both HTTP/3 and mutual TLS, because Envoy Gateway never serves HTTP/3 for that combination. Block the combination on Envoy Gateway 1.7, where it produces a listener Envoy rejects.
3. Fix the settings page dropping `ecdhCurves` and `signatureAlgorithms` that were set through the API or an import.

Out of scope: writing a curve list on FastGateway's own initiative (decided against: it would freeze Envoy's default), and working around Envoy Gateway's HTTP/3 + mTLS rule (for example with an EnvoyPatchPolicy).

## Background (verified in upstream source)

### Default curves per version

| Envoy Gateway | Envoy | Server default when `ecdh_curves` is unset | Post-quantum |
|---|---|---|---|
| 1.10.1 | 1.40.2 | `X25519MLKEM768:X25519:P-256` | Yes |
| 1.9.x | 1.39.x | `X25519:P-256` | No |
| 1.8.4 | 1.38.4 | `X25519:P-256` | No |
| 1.7.5 | 1.37.5 | `X25519:P-256` | No |

- Envoy 1.40 added `X25519MLKEM768` to the default curves for upstream and downstream TLS, FIPS builds included (`source/common/tls/server_context_config_impl.cc`, `DEFAULT_CURVES`). The runtime flag `envoy.reloadable_features.pqc_default_ecdh_curves` (a `RUNTIME_GUARD`, so on by default) turns it off. Envoy 1.37–1.39 don't have the flag.
- Envoy Gateway's API docs (`api/v1alpha1/tls_types.go`) still list `X25519, P-256` as the default. Envoy's source is the authority.
- FastGateway never sets curves today. The API accepts `tls.ecdhCurves` and the builder writes it (`internal/kubernetes/clienttrafficpolicy.go`), but the settings page has no field and the TLS profiles don't set it. So on EG 1.10 clusters every domain already offers PQC over HTTPS on TCP.

### HTTP/3

- Enabling HTTP/3 writes `http3: {}` into the domain's ClientTrafficPolicy. Envoy Gateway adds a QUIC listener on UDP on the HTTPS port, adds the UDP port to the Envoy Service and advertises HTTP/3 through `Alt-Svc`. No FastGateway e2e test exercises HTTP/3 today.
- Envoy Gateway passes the same TLS parameters, curves included, to the QUIC transport socket (`buildDownstreamQUICTransportSocket` calls `buildTLSParams`, v1.10.1).
- Envoy's QUIC code (`source/common/quic`, v1.40.2) never applies a curve or group list. The handshake runs on quiche's shared `SSL_CTX`, and Envoy's TLS context is used for certificate selection. So the curve list does not apply to HTTP/3. Confirmed on EG 1.10.1 by the probe in section 5: HTTP/3 negotiates `X25519MLKEM768` by default, and still does with the domain's list set to `X25519, P-256`.

### HTTP/3 with mutual TLS

| Envoy Gateway | Envoy | Both on one domain |
|---|---|---|
| 1.8.4, 1.9.x, 1.10.1 | 1.38–1.40 | Envoy Gateway drops HTTP/3 for the listener (`shouldDisableHTTP3ForClientValidation`) and sets a status condition, reason `UnsupportedHTTP3ClientValidation`: "HTTP/3 was disabled for listener … because Envoy does not support downstream client TLS validation over QUIC". HTTPS over TCP keeps enforcing certificates. |
| 1.7.5 | 1.37.5 | Envoy Gateway builds the QUIC listener with `require_client_certificate: true`. Envoy 1.37 rejects it: "TLS Client Authentication is not supported over QUIC". HTTP/3 fails; clients can't skip the certificate. |

- Envoy 1.40 supports client certificate validation over QUIC (`envoy.reloadable_features.quic_mtls_server_enabled`, on by default), but Envoy Gateway 1.10.1 and `main` (last change to the file 2026-12-18) still drop HTTP/3. A later Envoy Gateway may lift this, which is why the combination is not blocked on 1.8 and later.
- Istio's behavior (HTTP/3 accepted without a client certificate) does not apply to Envoy Gateway on any version FastGateway supports.

## 1. Backend

### ECDH curves check

`TLSSettingsConfig.Validate()` in `internal/models/domain_settings.go` checks `ECDHCurves`:

- Each entry is one of `X25519MLKEM768`, `X25519`, `P-256`, `P-384`, `P-521`, matched case-sensitively (BoringSSL matches names exactly).
- No empty entries, no duplicates.
- Error for an unknown name: `invalid ecdhCurves entry "<entry>": use one of X25519MLKEM768, X25519, P-256, P-384, P-521`.
- No aliases: BoringSSL also accepts `prime256v1`, `secp384r1` and similar, but FastGateway keeps one spelling per curve.
- No FIPS check: FastGateway can't tell whether the cluster runs a FIPS Envoy build (the default Envoy Gateway image isn't). The docs say FIPS builds accept only the FIPS curves.
- Empty list: nothing is written, and Envoy uses its default.

The check runs in `UpdateDomainSettings` (`internal/services/domain_settings.go`), through `validateDomainSettingsInput`. That is the only path that saves domain settings; YAML import and AI import don't write them. Domain settings apply straight to the cluster, with no approval step. The settings preview (`PreviewSettingsChanges`) validates nothing today and gets neither new check. The builder already writes `tls.ecdhCurves`, so it does not change.

### HTTP/3 with mutual TLS on Envoy Gateway 1.7

- New hidden capability `http3WithClientValidation` in `internal/capabilities`: on for EG ≥ 1.8, `Exposed: false`.
- `UpdateDomainSettings` in `internal/services/domain_settings.go` checks it next to the Retry-After check. The rule applies when HTTP/3 is enabled and mTLS is enabled, optional or required. EG 1.7's QUIC builder sets `require_client_certificate: true` in both modes, so Envoy 1.37 rejects both.
- Error: `HTTP/3 can't be combined with mutual TLS on Envoy Gateway 1.7: Envoy rejects the HTTP/3 listener. Turn one of them off, or upgrade to Envoy Gateway 1.8 or later.` Returned as 400.
- Same rule as the EG 1.10 gates: only a new or changed combination is rejected. A domain that already has both, compared against the stored row, still saves on unrelated edits. A create rejects it.
- Unknown EG version: the save goes through, matching the stricter EG 1.10 checks. The frontend warning still shows. Cost: an EG 1.7 cluster whose version can't be detected can still get the rejected listener.
- The check and its capability are removed when EG 1.7 leaves the supported list.

### HTTP/3 with mutual TLS warning in the response

- `UpdateDomainSettings` already returns a `warnings` list (today only `mtlsNoCAWarning`, computed in `applyEnvoyGatewayClientTrafficPolicy` on every apply).
- Add `http3MTLSWarning`, appended on every save where HTTP/3 and mTLS are both on and the save succeeds (EG 1.8+, and unknown version): `HTTP/3 is off for this domain while mutual TLS is on: Envoy Gateway serves it over HTTP/1.1 and HTTP/2 only, and clients still need a certificate.`
- It keeps appearing on each save until one of the two is turned off, like the "no CA" warning.
- Envoy Gateway's own status condition (`UnsupportedHTTP3ClientValidation`) is not read or shown; the warning carries the same information.

### Also updated

- OpenAPI description of `ecdhCurves`: accepted names, and the default per EG version. Regenerate `cmd/server/openapi.yaml`.
- AI prompt schema for domain settings: the `ecdhCurves` field and its accepted names.

### Backend tests

- Table tests for the curve check: each valid name, wrong case (`x25519`), a duplicate, an empty entry, an unknown name (`X448`).
- The EG 1.7 rule: a new combination is rejected (required and optional mTLS); an unchanged one is accepted; EG 1.8 accepts; an unknown version accepts.
- The response warning: present when both are on, absent when either is off, present alongside `mtlsNoCAWarning`.
- A golden ClientTrafficPolicy with `ecdhCurves` set.

## 2. Settings page (frontend-v2)

### Existing bug

The page builds `tls` from `minVersion`, `maxVersion` and `ciphers` only (`settings/page.tsx`, the `if (tlsMinVersion || tlsMaxVersion || tlsCiphers)` block). Saving the page removes `ecdhCurves` and `signatureAlgorithms` set through the API or an import.

### ECDH curves field

- Location: Client Settings → TLS, below the profile choices, shown for every profile. The Modern, Intermediate and Compatible presets don't set curves, and switching profile leaves the field alone.
- Label: `ECDH curves (comma-separated, in order of preference)`. Placeholder: `X25519MLKEM768, X25519, P-256`.
- Help text: `Leave empty to use Envoy's default: X25519MLKEM768, X25519, P-256 on Envoy Gateway 1.10 (post-quantum), X25519, P-256 on 1.7–1.9. Applies to HTTPS over TCP. HTTP/3 ignores this list and uses Envoy's QUIC defaults, which include X25519MLKEM768 on Envoy Gateway 1.10.` The HTTP/3 sentence is the probe result (section 5).
- Loads from `tls.ecdhCurves`. Saves the list in the typed order. Empty sends nothing.
- The decision whether to send a `tls` block counts curves (and `signatureAlgorithms`), so a curves-only setting is not dropped.
- Inline hint for unknown names, using the backend's list: `Unknown curve "<entry>". Use one of X25519MLKEM768, X25519, P-256, P-384, P-521.` It does not block saving; the server's 400 is the final check.
- `signatureAlgorithms` has no field. The page keeps the stored value and sends it back unchanged.

### HTTP/3 with mutual TLS warning

- Shown whenever HTTP/3 and mTLS are both on, in two places: under the HTTP/3 checkbox (Protocol) and under the mTLS switch.
- Text: `HTTP/3 stays off while mutual TLS is on. Envoy Gateway serves this domain over HTTP/1.1 and HTTP/2 only, and clients still need a certificate. On Envoy Gateway 1.7 this combination can't be saved.`
- Shown for optional and required mTLS alike.
- Amber, the same style as the existing UDP warning. Saving is not blocked; on EG 1.7 the server's 400 shows through the page's existing error display.

### Response warnings after save

- The page ignores the response's `warnings` today, so the existing "no CA" warning never reaches anyone.
- Today a successful save navigates to the domain page. When the response carries warnings, the page stays on the settings page instead and shows an amber notice at the top listing each warning, with a link back to the domain. Without warnings it navigates as before. The notice stays until the next save or until the user leaves the page. It is separate from the static inline warning, which shows before saving.

### Where the logic lives

Curve parsing, the unknown-name check, the "send a `tls` block?" decision and the warning condition go into `src/lib/utils/domain-settings.ts` with tests. The page only wires them up.

The domain detail and settings summary list the curves when they are set.

### Frontend tests

- Curve parsing: order kept, spaces trimmed, empty entries dropped.
- The unknown-name hint.
- The `tls` block decision, including curves only.
- `signatureAlgorithms` round-trips unchanged.
- The warning condition.
- The response warnings notice: shown after a save that returns warnings, cleared on the next save.

## 3. E2E (kind, Go)

The harness uses Go 1.26. `crypto/tls` can offer `X25519MLKEM768` alone (`CurvePreferences`) and reports the agreed curve (`ConnectionState().CurveID`), so no OpenSSL build is needed. Helpers go next to the TLS dialers in `e2e/harness/gateway.go`.

| Test | Arms | Expected |
|---|---|---|
| Default curves, client offers only `X25519MLKEM768` | EG 1.10.1 | Handshake succeeds, `CurveID` is `X25519MLKEM768` |
| Same | EG 1.7.5, 1.8.4, 1.9.1 | Handshake fails |
| Domain sets `X25519MLKEM768, X25519, P-256`, client offers only PQC | all arms | Succeeds (proves EG 1.7–1.9 accept the name) |
| Domain sets `X25519, P-256`, client offers only PQC | all arms | Fails (the list replaces the default) |
| Save HTTP/3 + mTLS | EG 1.7.5 | 400 with the section 1 message |
| Same | EG 1.8.4, 1.9.1, 1.10.1 | Save succeeds; the response has the `http3MTLSWarning`; the ClientTrafficPolicy status has the `UnsupportedHTTP3ClientValidation` condition |

The "default" rows branch on the detected EG version, like the EG 1.10 tests.

## 4. Docs (fastgateway-site)

`docs/tasks/extensibility/domain-settings.md`:

- ECDH curves: accepted names, the Envoy default per EG version, PQC by default from EG 1.10, turning it off by listing `X25519, P-256`, and what applies to HTTP/3.
- HTTP/3 and mutual TLS: the same message as the UI warning, and that EG 1.7 refuses the combination.

The next release notes mention the curves field, the warning, the EG 1.7 block and the `signatureAlgorithms` fix.

## 5. HTTP/3 curve probe

**Result (backend-v2 PR #16 e2e, confirmed in the e2e-compatibility run 53125972525 on `d6ded77`):** `HTTP3_CURVE_RESULT curve-list-applies=false default=X25519MLKEM768 restricted=true/X25519MLKEM768`. On EG 1.10.1, HTTP/3 is post-quantum by default and ignores the domain's curve list; the same list does take effect over TCP. The probe is skipped below EG 1.10. Consequence: a domain can't turn PQC off for HTTP/3 through `ecdhCurves`; only turning HTTP/3 off does that.

The same matrix run confirmed on EG 1.7.5, 1.8.4 and 1.9.1 that the default curves don't include PQC, that `X25519MLKEM768` is accepted when listed explicitly, that EG 1.7 returns the 400 for HTTP/3 with mTLS, and that EG 1.8+ returns the warning and sets `UnsupportedHTTP3ClientValidation`.

### How the probe works

The development machine has neither kind nor Helm 4, and the official curl image (`curlimages/curl` 8.24.0) is built without HTTP/3, so the check runs in CI as a Go probe:

- A small program in its own module, `e2e/tools/http3probe` (own `go.mod`), using quic-go. quic-go builds on `crypto/tls`, so the probe offers only `X25519MLKEM768` and prints the agreed curve. quic-go never becomes a dependency of the backend module.
- It runs as an e2e step on the EG 1.10.1 arm against an HTTP/3 domain, first with curves unset, then with curves set to `X25519, P-256`.
- If it still connects with PQC only in the second run, the curve list does not apply to HTTP/3, and the help text and docs say so. If both runs behave like TCP, they say the list applies to HTTP/3 too.
- If QUIC can't get through kind and cloud-provider-kind in CI, the help text and docs say the list "may not apply to HTTP/3".

## 6. Order of work

1. Backend: curve check, capability and EG 1.7 rule, response warning, OpenAPI, AI prompt, unit and e2e tests, HTTP/3 probe. One backend-v2 PR with one commit per step, opened only after the user OKs it.
2. Frontend: curves field, bug fix, inline warning, response warnings notice, helper tests. One frontend-v2 PR, after the backend merges. Its help text follows the probe result.
3. Site docs, committed at release time.

Release: v0.7.0 ships as planned without this; this goes into v0.8.0.

## Decisions log

1. Rely on Envoy's default curves; FastGateway writes no curve list of its own.
2. Add an ECDH curves field: comma-separated text in order of preference, checked against a fixed list of names.
3. Warn about HTTP/3 with mTLS on every version; block it only on EG 1.7.
4. Unknown EG version does not block the combination.
5. Don't work around Envoy Gateway's HTTP/3 + mTLS rule.
6. Fix the page dropping `ecdhCurves` and `signatureAlgorithms` in the same change.
7. The curve check and the EG 1.7 rule run in `UpdateDomainSettings`, the only settings write path; the preview stays unchecked.
8. The backend also returns a warning for HTTP/3 with mTLS on every successful save, and the page shows response warnings after save.
9. Optional and required mTLS are treated the same.
10. Curve names: no aliases; no FIPS check, docs note only.
11. Envoy Gateway's status condition isn't shown in the UI.
12. The EG 1.7 block is built now and removed when EG 1.7 leaves the supported list.
13. The HTTP/3 check is a quic-go probe in its own module, run on the EG 1.10.1 arm, with "may not apply" wording as the fallback.
14. Ships in v0.8.0; v0.7.0 goes out without it.
15. The help text and docs state that HTTP/3 ignores the curve list and is post-quantum by default on EG 1.10 (probe result).
16. After a save that returns warnings, the settings page stays open and shows them, instead of navigating to the domain page.
