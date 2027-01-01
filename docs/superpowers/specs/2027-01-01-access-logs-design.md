# Access logs on route and domain pages

Date: 2027-01-01. Status: agreed, in progress.

## Goal

A person debugging a route sees its recent requests in FastGateway, including
those blocked before they reached a backend, and why. FastGateway queries the
log system the project already runs. It stores no logs.

## Decisions

| Topic | Decision |
|---|---|
| Source | The project's own log system: Grafana Loki or VictoriaLogs |
| Use | Debugging requests, with filters and a Refresh button |
| Access | Everyone with access to the project. Query string values are hidden; project admins can see them |
| Collection | JSON access logs on the Envoy pods' output, shipped by the operator's own collector |

Not in the first version: live tail, free LogQL or LogsQL, TCP and UDP streams,
logs sent through the OpenTelemetry sink, installing a collector, alerts.

## What exists

- A gateway template can set the access log format and sink
  (`internal/models/telemetry.go`, `internal/kubernetes/envoyproxy_telemetry.go`).
- Without a setting, Envoy Gateway writes its own JSON format to stdout. Its
  fields are identical in 1.7.5, 1.8.4, 1.9.1 and 1.10.1 and include
  `route_name` and `:authority`.
- The "JSON (recommended)" preset in the frontend has neither field and uses
  other names (`path`, `status`, `request_id`, `user_agent`).
- Metrics are the pattern to follow: settings per project, a test button, a
  small HTTP client, a tab on the route and domain pages.

## Settings

New columns on `projects`, next to the metrics columns: type (`loki` or
`victorialogs`), endpoint URL, auth type (none, basic, bearer), username,
encrypted password and token, CA certificate, skip TLS verification, tenant,
and the log filter as JSON. The migration takes the next free number when it is
written; other branches may add one first.

- **Tenant:** `X-Scope-OrgID` for Loki, `AccountID` and `ProjectID` for
  VictoriaLogs. Optional.
- **One log system per project**, as for metrics.
- **Log filter:** the same form and rules as the metrics label filter
  (`feat/metrics-label-filter`), stored on its own because the label names can
  differ. Pairs of label and value, compared for equality. Names are
  checked against a strict pattern and values are escaped. Loki needs at least
  one pair. VictoriaLogs takes them as `extra_filters`, which it enforces on the
  whole query. Without a pair, the settings page warns that clusters sharing the
  log system can mix.
- **Permission:** project admins. A changed endpoint URL needs the credential in
  the same request, or the save is refused (`ErrCredentialRebindRequired`).
- **Test:** a light query for the last hour, with one of these results: refused
  or unreachable, with the reason; connected, but no Envoy log matches the
  filter; logs found, but not in a readable format; working.

## Gateway templates

The JSON preset becomes Envoy Gateway's default field set. Stored templates do
not change until someone saves them.

## API

- `GET /projects/:projectId/routes/:routeId/logs`
- `GET /projects/:projectId/domains/:domainId/logs`
- `POST /projects/:projectId/logs/test-connection` (project admins)

A route or domain of another project is not found.

Parameters: `range` (15m, 1h, 6h, 24h, 7d; default 15m) or an exact `start` and
`end` of at most 7 days, `status` (a code or a
class such as `5xx`), `method`, `path` (contains), `requestId` (exact),
`cursor`, `reveal`. A page has up to 100 entries, newest first. The browser never sends
query text.

## Matching entries

`route_name` is `httproute/<namespace>/<name>/rule/<n>/match/<n>`, or
`grpcroute/…`. `<name>` is the Kubernetes name, not the display name.

- **Route page:** the names of the route and of each of its clients
  (`<name>-ak-<client>`), each followed by `/`. The client is known from the name.
- **Domain page:** `:authority` equals the domain's hostname, with or without a
  port. A wildcard hostname matches its subdomains. This includes requests that
  matched no route.

After the query, each entry is checked again. An entry that names a route
outside the page is dropped. On the domain page, entries of deleted routes are
therefore not shown.

An entry without a route name is accepted only when Envoy says that no route
matched (flag `NR` or `route_not_found`) and it reached no backend. That the name
is missing is not enough: another project's custom format may not log it. Other
requests without a route, such as invalid ones refused early, are not shown.

Known limits: the hostname comes from the caller, so two projects with the same
hostname in one cluster both see its requests that matched no route. A wildcard
domain also sees unmatched requests for a more specific hostname that is another
domain.

## Running a query

- One interface with two clients. Each builds its own query text from the same
  typed request.
- **Loki:** the log filter as the stream selector, then a line filter on the
  route name to narrow the scan, then named JSON fields, then the filters.
- **VictoriaLogs:** filters on the fields, and the JSON unpacked from `_msg` when
  the collector did not parse it.
- 10 second limit for a page, however many queries it takes; what was found by
  then is shown. Also a cap on the response size, and at most 4 queries at a time
  per project. More answer 429.
- **Load older:** both systems treat the end time as exclusive, so the next page
  starts just after the oldest entry shown and repeats are removed.

## Hidden values

- The backend replaces query string values: `/login?token=***`. A query without
  `=` is hidden as a whole. This happens before the response is written.
- Project admins see them hidden too, until they choose **Show values**
  (`reveal=true`), which resets when they leave the page. Each page loaded that
  way adds an audit entry with the page and time range; a path filter is noted
  without its text. API tokens have the rights of their owner.
- While the values are hidden, the path filter matches only the part
  before `?`, and a filter that contains `?` is refused. Otherwise a value could
  be guessed letter by letter.
- If the reveal can't be written to the audit log, nothing is shown. The entry
  has the time that was really searched, also for older pages.
- The position of the next page is encrypted. It is made from whole entries, so
  in the clear it would let someone test guesses of a hidden value.
- FastGateway's own request log leaves out the filters of a log search. A proxy
  in front of it may still log them.
- Fields outside the known set, which a custom JSON format can add, are
  shown with **Show values** only.
- Secrets inside the path itself are not recognised.
- People with direct access to the log system still see everything.

## Logs tab

- Columns: time, method, path, status, duration, client IP, reason; on the
  domain page also the route. A row opens the full entry.
- The client IP is `downstream_remote_address`, which follows Envoy's trusted
  hop setting. The raw `x-forwarded-for` is in the details, because a caller can
  write anything there.
- **Reason:** `response_flags` and `response_code_details` in plain words with
  the original code beside them. An unknown code is shown as it is.

## When there is nothing to show

| Case | What the tab says |
|---|---|
| Not configured | How to set it up, with a link for project admins |
| The template turns logs off, uses text, or sends them through OpenTelemetry | Which setting prevents it |
| The template's JSON format lacks the needed fields | To use the JSON preset |
| No entries | No requests in this time range, with the filters in use |
| Log system unreachable, login refused, or too slow | Which of these, without credentials; project admins see the detail |

A failed refresh keeps the entries on screen and says they are old.

## Testing

- **Query text:** exact expected queries per system, with hostile values in every
  filter and in the log filter.
- **Isolation:** entries of another project, a route whose name starts the same,
  and a route name in the path or user agent are never returned.
- **Hiding:** encoded, repeated, empty and malformed query strings; the path
  filter can't match a hidden value; unknown fields for admins only.
- **Real systems:** the same cases against a real Loki and a real VictoriaLogs.
- **Frontend:** filters, paging, each case of the table above.
  They run in CI (`logs.yml`) instead of an end-to-end test with a mock, which
  could not show whether a query is accepted.

Confirmed on Loki 3.5.8 and VictoriaLogs 1.57.0: both extract `:authority`;
Loki allows 5,000 entries per query by default; one VictoriaLogs query covers
logs the collector parsed and logs it left as JSON. Loki refuses some patterns
that contain a backtick, so it is written as `\x60`.

Still open: what Envoy logs as the reason when the WAF blocks a request.

## Rollout

Additive: without settings, only an empty Logs tab is new. Backend first, then
frontend; they go into the same release.

Known limits: a collector that stores whole seconds gives many requests one
timestamp. Above roughly 200 of them, some can be missing, and the page says so.
The log system's address is part of the project's details, which every member can
read, as with metrics.
