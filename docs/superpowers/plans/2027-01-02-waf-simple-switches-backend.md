# WAF simple switches, backend: Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Let a WAF policy name the attacks it covers and check request bodies, without breaking uploads.

**Architecture:** Two new `WafPolicyConfig` fields drive the directives in `routeplan`. A route that checks bodies also
gets a bigger request buffer in its `BackendTrafficPolicy`, built by one function that deploys, previews and approval
diffs share. Defaults and version gates live in `services`, next to the fail strategy.

**Tech Stack:** Go, GORM (JSONB config, no migration), Coraza for directive checks, Envoy Gateway CRDs.

**Spec:** `docs/superpowers/specs/2027-01-02-waf-simple-switches-design.md`

## Global Constraints

- Policies without the new fields render byte for byte as before. Golden files of existing policies don't change.
- Body directives: `SecRequestBodyAccess On`, `SecRequestBodyLimit 16384`, `SecRequestBodyLimitAction ProcessPartial`, rules 890001 (XML) and 890002 (JSON).
- Buffer: `requestBuffer: {limit: 1Mi, mode: LimitOnly}`; a policy made only for it has `mergeType: StrategicMerge`.
- Body checks need Envoy Gateway 1.10 and an HTTP route. An unknown version counts as older.
- The directives must load in both WAF builds (`internal/wafcheck`).
- Commits keep the repository's author and trailer style.

## Review Focus

1. An attack at the start of a 100 KB JSON or XML body, cut at 16 KB: still found, and a clean one passes. (Task 1)
2. A route whose WAF or body switch is turned off: the added policy leaves the cluster, after the WAF change. (Task 3)
3. A failed database lookup during deploy: an error, never a deleted live policy. (Task 3)
4. A client that doesn't know `inspectRequestBody` edits a route: the stored value stays. (Task 2)
5. Rolling back to a version from before the field: body checks go off, they don't keep today's value. (Task 2)

---

### Task 1: Fields and directives

**Files:**
- Create: `internal/models/waf_protections.go`, `internal/models/waf_protections_test.go`
- Modify: `internal/models/waf_policy.go`, `internal/routeplan/input.go`, `internal/routeplan/waf_directives.go`, `internal/routeplan/envoyextensionpolicy.go`, `internal/services/{route_write_service,route_write_approval,waf_directives}.go`
- Test: `internal/wafcheck/request_body_test.go` (exists, failing), `internal/wafcheck/protections_test.go`, `internal/routeplan/waf_directives_test.go`

**Interfaces, produces:**
- `models.WafPolicyConfig.DisabledProtections []string` (`disabledProtections`), `.InspectRequestBody *bool` (`inspectRequestBody`), `func (c *WafPolicyConfig) InspectsRequestBody() bool`
- `models.WafProtections []WafProtection{Name string; RuleRanges []string}`, `models.ErrInvalidWafProtection`, `models.ValidateWafProtections([]string) error`
- the same two fields on `routeplan.WafPolicyInput`, and `func (i *WafPolicyInput) ToConfig() models.WafPolicyConfig`

- [ ] Tests: the table of 10 names and ranges from the spec; an unknown name fails; directives of `{block, owasp-crs}` unchanged; order with everything set is engine, body, paranoia, threshold, CRS, ranges, rule IDs, custom; ranges only with the CRS, in table order, once each
- [ ] Tests in `wafcheck`: each switch off alone lets its own sample pass and still finds the other nine; body attacks in form, JSON, XML and multipart, small and at the start of 100 KB, are blocked; clean ones pass
- [ ] Run `go test ./internal/models ./internal/routeplan ./internal/wafcheck`: FAIL, fields not defined
- [ ] Implement. Replace every field-by-field copy of `WafPolicyInput` with `ToConfig()`, so a field can't be lost on one path; a reflection test fails when the two structs differ
- [ ] Same command: PASS. Commit `feat(waf): name the protections and check request bodies`

### Task 2: Defaults, gates and removal

**Files:**
- Create: `internal/services/waf_request_body.go`, `internal/services/waf_request_body_test.go`
- Modify: `internal/capabilities/capabilities.go`, `internal/handlers/project_handler.go`, `internal/services/{route_write_service,route_yaml,route_version_service,route_write_approval}.go`

**Interfaces, produces:** `capabilities.CapWAFRequestBody` (`wafRequestBody`, exposed as `wafRequestBodyAvailable`);
`fillWafRequestBody(caps l4VersionResolver, repo repository.WafPolicyRepositoryInterface, projectID uuid.UUID, routeID *uuid.UUID, protocol models.RouteProtocol, waf *routeplan.WafPolicyInput) error`

- [ ] Tests, one row per line of the spec's API table, plus: stored true and cluster now older stays editable; nil `caps` defaults to off; lookup error is returned; create and update both keep the value through approval and storage; rollback of a policy without the field gives an explicit false
- [ ] Test: an update without `wafPolicy` deletes the stored WAF when it is approved, and not when it is refused or cancelled
- [ ] Run `go test ./internal/services ./internal/capabilities ./internal/handlers`: FAIL
- [ ] Implement; call it in create, update and both previews, right after `fillWafFailStrategy`
- [ ] PASS. Two commits: `fix(waf): remove the WAF when a route update leaves it out`, `feat(waf): default and gate request body checks`

### Task 3: The buffer

**Files:**
- Create: `internal/routeplan/waf_request_buffer.go`, `internal/routeplan/waf_request_buffer_test.go`, `internal/services/route_deploy_waf_buffer_test.go`
- Modify: `internal/kubernetes/backendtrafficpolicy{,_types}.go`, `internal/services/{route_deploy_service,route_deploy_policies,route_yaml,approval_service}.go` and the approval service's wiring

**Interfaces, produces:**
- `kubernetes.RequestBufferPolicyConfig.Mode string`, `kubernetes.BackendTrafficPolicyConfig.MergeType string`, both left out of the object when empty
- `routeplan.BuildRouteTrafficPolicyConfig(route *models.Route, domain *models.Domain, btp *models.BackendTrafficPolicy, waf *models.WafPolicyConfig, domainBTP *models.BackendTrafficPolicyConfig) *kubernetes.BackendTrafficPolicyConfig` and `GenerateRouteTrafficPolicyYAML` with the same parameters, returning `string`

- [ ] Tests: the four rows of the spec's buffer table; no WAF, or body checks off, gives exactly today's object; a gRPC route never gets it
- [ ] Deploy tests: with body checks on, the traffic policy is applied before the extension policy; off, after it. When no policy is wanted, the cluster object is deleted, also on route delete. A lookup error fails the deploy and deletes nothing
- [ ] Run `go test ./internal/routeplan ./internal/services`: FAIL, then implement, then PASS
- [ ] Commit `feat(waf): give routes that check bodies a bigger request buffer`

### Task 4: API docs, AI text, e2e

**Files:** `docs/openapi/schemas/{waf,project}.yaml` and the generated `cmd/server/openapi.yaml`, `internal/ai/chat_prompts.go`, `e2e/suites/security/waf_request_body_test.go`, the 0.8.0 upgrade notes

- [ ] e2e, skipped below Envoy Gateway 1.10: POST attack gets 403, a clean 100 KB upload gets 200, a domain-level traffic setting still applies on the same route, turning the WAF off lets the attack pass
- [ ] e2e on every version: a switch that is off lets its attack pass
- [ ] Notes: bodies were not checked before, existing routes must turn it on, leaving `wafPolicy` out of an update now removes the WAF, and a route relies on the domain's `requestBuffer` until its next deploy
- [ ] Commit `docs(waf): document the protections and request body checks`

### Task 5: Gate

- [ ] `fastgateway-backend-verify` skill, all steps green
- [ ] Whole-branch review by a fresh reviewer, findings fixed
- [ ] Push, open the PR, don't merge
