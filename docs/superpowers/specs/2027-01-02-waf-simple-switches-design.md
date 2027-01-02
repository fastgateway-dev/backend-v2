# WAF settings in plain words

Status: approved on 2027-01-02
Repos: `backend-v2` first, then `frontend-v2`

## Why

The WAF form asks for a ruleset, a paranoia level and rule IDs. Most users don't know these OWASP CRS terms.
It also hides a gap: the WAF never looks at request bodies, so an attack in a login form or a JSON API passes.

After this change, a user picks what to check and what to protect against, in plain words.

## Goals

- One switch for each kind of attack, and one for request bodies.
- Body checks that don't break uploads.
- Existing WAF routes render exactly as they do today until someone changes them.

Not in this change: checks on responses (they broke large pages in tests), body checks on gRPC routes, and a second
WAF engine.

## What the user sees

```
When an attack is found    (•) Block it   ( ) Only log it

What to check
  [x] URL and headers      always on
  [x] Request body         forms, JSON and XML, first 16 KB

Protect against            (all on by default)
  [x] SQL injection        [x] Malformed requests
  [x] Cross-site scripting [x] Session fixation
  [x] Command injection    [x] PHP attacks
  [x] File access          [x] Java attacks
  [x] Scanners and tools   [x] Node.js and other languages

How strict                 (•) Normal  ( ) High  ( ) Very high  ( ) Maximum

> Advanced: score limit, turn off single rules, custom rules, if the WAF can't run, share the WAF
```

- "How strict" is today's paranoia level 1 to 4. "Score limit" is today's anomaly threshold. Only the labels change.
- A route without body checks shows: "Attacks in forms and JSON are not checked."
- The body switch says: "Turn this off for two-way streaming."
- The body switch is disabled, with a note, below Envoy Gateway 1.10. It is hidden on gRPC routes.
- The route page lists the switches that are off, in the same words.

## The switches

| API value | Label | CRS rules |
|---|---|---|
| `sql-injection` | SQL injection | 942000-942999 |
| `xss` | Cross-site scripting | 941000-941999 |
| `command-injection` | Command injection | 932000-932999 |
| `file-access` | File access | 930000-931999 |
| `scanners` | Scanners and tools | 913000-913999 |
| `malformed-requests` | Malformed requests | 911000-911999, 920000-922999 |
| `session-fixation` | Session fixation | 943000-943999 |
| `php` | PHP attacks | 933000-933999 |
| `java` | Java attacks | 944000-944999 |
| `other-languages` | Node.js and other languages | 934000-934999 |

Both WAF builds have all of these groups. One request can match two groups, so turning one off does not promise that
such a request passes.

## API

Two new fields in `WafPolicyConfig`. Nothing is removed, and no migration is needed (the config is JSON).

**`disabledProtections`**: a list of the API values above. Unknown values get a 400. It stores what is *off*, so old
policies have everything on, and a group added later is on for everyone.

**`inspectRequestBody`**: true or false.

| Request | Result |
|---|---|
| Left out, existing policy | Keeps the stored value. Old policies: off |
| Left out, new policy | On if the route is HTTP and the cluster has Envoy Gateway 1.10. Otherwise off |
| `true`, older or unknown Envoy Gateway | 400 that names the needed version |
| `true`, gRPC route | 400 |

`rulesets` stays. In the form, a policy without `owasp-crs` shows all attack switches off. Turning one on adds
`owasp-crs` and disables the others. Turning all off removes it.

## Generated WAF config

In this order. The parts in bold are new.

1. `SecRuleEngine`
2. **With body checks on:** `SecRequestBodyAccess On`, `SecRequestBodyLimit 16384`,
   `SecRequestBodyLimitAction ProcessPartial`, and two rules (IDs 890001 and 890002) that read XML and JSON
3. Paranoia level, score limit, CRS
4. **One `SecRuleRemoveById` line for each range that is off**
5. Single disabled rules, then custom directives. They come last, so they still win

## The buffer

The WAF holds the body while it checks it. Envoy Gateway allows 32 KiB for that, and longer uploads get a 413, even in
detect mode. So a route with body checks also needs this in its `BackendTrafficPolicy`:

```yaml
requestBuffer: { limit: 1Mi, mode: LimitOnly }   # mode needs Envoy Gateway 1.10
```

| The route has | We do |
|---|---|
| No traffic policy, and the domain has no `requestBuffer` | Create one with only this, and `mergeType: StrategicMerge`, so the domain's policy still applies |
| No traffic policy, but the domain has a `requestBuffer` | Nothing. The domain's setting applies and already holds the whole body |
| A traffic policy without `requestBuffer` | Add it there, whatever the domain has: a route policy replaces the domain's |
| A traffic policy with its own `requestBuffer` | Nothing. It already holds the whole body |

- Turning body checks off, or removing the WAF, removes what we added.
- Today an update without a WAF leaves the old WAF running, because nothing deletes it. This change fixes that.
- Order: the buffer goes in before body checks go on, and comes out after they go off. Uploads never fail in between.
- 1 MiB is a maximum. The WAF stops holding the body after about 16 KB.

## Limits to document

- An attack after the first 16 KB of a body is not seen. A higher limit costs more CPU: about 150 ms for 120 KB.
- Two-way streaming over HTTP hangs with body checks on. WebSocket works.
- In block mode, body checks can block good requests. Advice: use "Only log it" first.
- With body checks on, a custom `SecRequestBodyInMemoryLimit` above 16384 is refused when saving.

## Known gap, not fixed here

In client mode, each API key client gets its own route, and that route is built without the WAF. So traffic with an
API key skips the WAF, with or without this change. It needs its own fix, and that fix must add the buffer there too.

## Approaches

| | Trade-off |
|---|---|
| **Named switches, mapped in the backend (picked)** | API, YAML and form use the same words. Needs two PRs |
| Mapping only in the form | No API change, but it can't set the buffer, and API users get nothing |
| Three presets: basic, standard, strict | Simplest, but a team without PHP can't turn off only PHP |

## What was tested before this design

Envoy 1.39 and 1.40, WAF builds 0.6.0 and 1.2.0, 32 KiB connection buffer, full CRS.

| Setting | Attack in form, JSON, XML | Uploads above 32 KiB |
|---|---|---|
| Today | Missed | Work |
| Body access only | Blocked | 413 |
| First 8 KB or 16 KB, no extra buffer | Blocked | 2 to 8% of HTTP/1 uploads get a 413 |
| **First 16 KB and a 1 MiB route buffer** | Blocked | Work: 864 uploads, no failures (build 1.2.0) |

Each switch was turned off alone with the newer CRS: its own group stopped matching and the others still matched.

**Not tested yet:** `mergeType` together with `LimitOnly` in a real Envoy Gateway. The e2e tests must prove it.

## Tests

- Body test, already written and failing on `main`: form, JSON and XML attacks are found, normal ones pass.
- Each switch off: its sample passes, the other samples are found.
- Golden files of existing policies don't change.
- API rules from the table above, and the four buffer cases, including removal.
- Old values survive approval, version restore and YAML import.
- e2e on Envoy Gateway 1.10: POST attack gets 403, a 100 KB upload gets 200, a domain setting still applies.

## Order of work

1. Backend PR: fields, config, buffer, API docs, AI assistant text, tests.
2. Frontend PR: form and route page.
3. Release note: bodies were not checked before, and existing routes must turn it on.
