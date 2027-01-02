# Dynamic modules: extend Envoy with a shared library

Date: 2027-01-02
Status: approved

## Goal

Let people attach an Envoy dynamic module (a `.so` file) to a route or a domain by giving its URL, next to the Lua, WASM and ext-proc extensions that exist today.

## Decisions

| Decision | Choice |
|---|---|
| Who can add a module | Anyone who can edit the route or domain |
| Approval | The normal route approval. Domain changes have no approval step, so a module on a domain goes live on save |
| Source | An `http` or `https` URL without a login, plus a required SHA-256 |
| Where | Routes (including per-client routes) and domains |
| Envoy Gateway | 1.8 or later |
| How many | One module per route or domain, like the other extension types |
| `http` links | Allowed. The checksum already stops a changed file from loading |
| Links that redirect | Refused. Envoy only accepts a direct `200` |
| CPU types | One file is one CPU type. The form shows which |
| Broken module | Owners and project admins can stop it at once, without approval |
| Release | 0.9.0, before the warning for modules that aren't running |

Projects that turn approvals off deploy a module directly, like any other route change.

### Not in this version

- Files mounted into the gateway pod, or a custom Envoy image (Envoy Gateway's `Local` source).
- URLs that need a login. Envoy Gateway has no setting for it.
- `terminalFilter` and `loadGlobally`.
- A dynamic module build of the WAF.
- AI route creation and OpenAPI import.
- Combining a domain's extensions with a route's own. See "Domain modules and routes".
- A warning when a module isn't running. It comes right after this, for modules, WAF and WASM together.

## How Envoy Gateway does it

Two objects work together:

1. `EnvoyProxy.spec.dynamicModules` registers modules: a name and a source, 16 at most. FastGateway has one `EnvoyProxy` per gateway template.
2. `EnvoyExtensionPolicy.spec.dynamicModule` uses a registered module by name, with an optional filter name and JSON config. A policy that names an unregistered module is rejected, and its route returns an error.

## What people fill in

| Field | Rule |
|---|---|
| `url` | Required. `http` or `https`, with a host, no user name or password, at most 4096 characters |
| `sha256` | Required. 64 lowercase hex characters. Uppercase input is lowercased |
| `filterName` | Optional, at most 253 characters |
| `config` | Optional. Must be valid JSON |

API and storage: `dynamicModule` is a new optional object in `EnvoyExtensionPolicyConfig`, so it is stored in the existing JSON column and is part of approval snapshots, previews, rollback and version history.

`IsEmpty` must count it. Otherwise a policy that has only a dynamic module would be treated as empty and deleted.

The form and the approval page show two notes:
- The code runs inside Envoy. A crash restarts the gateway pod and affects every route on it, and the module can read all traffic there.
- If Envoy can't download the file, requests pass through without the module. Don't use it for sign-in checks or as a firewall.

The form also says to keep the file online for as long as it is in use, because new and restarted pods download it again, and not to use a link that contains a token, because everyone who can see the route can see the URL.

### Domain modules and routes

In Envoy Gateway, a route with its own extension policy ignores the domain's policy. So a domain's module doesn't run on a route that has its own Lua, WASM, ext-proc, module or WAF. This is how the other domain extensions behave today and it stays that way. The domain page lists the routes that skip the module.

## Registering the module

FastGateway registers modules itself; people never see the registration step.

**Name:** `fg-` plus the first 32 hex characters of the SHA-256 of `<sha256>\n<url>`. The same file from the same URL has one entry, however many routes use it.

**Entry:** source type `Remote`, with `doNotClose: true`. Unloading native code from a running process is risky, and Go modules can't be unloaded at all. Old versions stay in memory until the pod restarts.

### What is deployed must be stored separately

The list can't be rebuilt from `envoy_extension_policies`. That table already holds an update while it waits for approval. Rebuilding from it would register a module nobody has approved, and would remove the version that is still live, which breaks the route.

New table `dynamic_module_uses`:

| Column | Notes |
|---|---|
| `id` | |
| `domain_template_id` | Foreign key, deleted with the template |
| `route_id` / `domain_id` | Exactly one is set. No foreign key: the row must outlive a route whose cleanup failed |
| `name`, `url`, `sha256` | The entry as registered |
| `registered` | False while the file is stopped |

Unique on owner plus `name`. An owner has two rows for a short time while it moves to a new version.

The list for a template is the distinct registered entries in this table, sorted by name.

### Order of a deploy

1. Add the new row. Write the template's `EnvoyProxy` with the full list.
2. Apply the `EnvoyExtensionPolicy`, including those of per-client routes.
3. Remove the owner's old rows. Write the `EnvoyProxy` again if the list changed.

Removing a module, a route or a domain runs steps 2 and 3 only.

If step 1 or 2 fails, the deploy fails as it does today and the old version keeps working. If step 3 fails, the deploy still succeeds and logs the error: an unused entry does no harm, and the next deploy on that template removes it.

### One change at a time per template

A deploy of an owner that has a module, or had one, holds a lock on the template from step 1 to step 3. Saving the template, **Stop** and **Allow again** take the same lock. Without it, a deploy could apply a policy just after **Stop** removed its registration, and the route would return errors.

The lock is a Postgres advisory lock, so it works across backend replicas. Waiting uses `pg_try_advisory_lock` in a loop and holds no connection between tries, so waiting deploys can't use up the connection pool. After 30 seconds it gives up: "Another change to this gateway template is still running. Try again in a moment."

### Saving a template

Every place that builds an `EnvoyProxy` must include the list: create, update, the manifests page and both previews. `templateplan.BuildEnvoyProxyConfig` therefore takes the list as a required argument, so a caller that forgets it doesn't compile.

### Stopping a module

A module that keeps crashing takes down every route on its gateway, and removing it from a route waits for approval. So the template page has a **Stop** button for each module, for owners and project admins.

New table `stopped_dynamic_modules`: `domain_template_id` and `sha256` (unique together), `stopped_by`, `stopped_at`. It is keyed by checksum, so the same file under another URL is stopped too.

- **Stop** stores the row, then takes the module out of the live `EnvoyExtensionPolicy` objects, then removes the registration. It edits the live objects and never rebuilds them from the database, because the database can hold a change that isn't approved yet.
- **In the cluster**, the removed entry moves from `spec.dynamicModule` to the annotation `fastgateway.dev/stopped-dynamic-module`. The policy stays even when nothing else is in it, so a domain's extensions don't suddenly start to apply to the route. Envoy Gateway accepts such a policy.
- **Every deploy** writes a stopped file as that annotation too, so a pending approval or a rollback can't bring it back.
- **Allow again** removes the row, registers the file, and moves the annotation back into the spec. It needs no approval.
- Saved route and domain settings don't change, and other extensions keep running.
- Both write an audit entry and work while the gateway is down, because they only use the Kubernetes API. If some policies fail, the registration stays, the response lists them, and the action can be repeated.
- Affected routes and domains show "Stopped by an admin". Saving a route with a stopped file is refused.
- A fixed version has another checksum, so it isn't stopped and goes through the normal approval.

`dynamic_module_uses` keeps the rows of stopped owners, marked as not registered, so **Allow again** can register the file again and the template page can list who uses it.

### The limit of 16

Saving is refused when the template already has 16 other files in use: "This gateway template already uses 16 different modules, the most Envoy Gateway allows." Deploying checks again under the lock, because a change can wait for approval while others deploy.

## Checking the file

On save and preview, the backend downloads the file and looks at it. **It never loads or runs it.**

| Result | Action |
|---|---|
| Larger than 32 MiB | Refuse. Envoy rejects larger downloads, and the module would be skipped with no visible error |
| Checksum differs | Refuse, and show the checksum that was found |
| Not a 64-bit Linux shared library | Refuse |
| Doesn't export `envoy_dynamic_module_on_program_init` | Refuse: not an Envoy module |
| Answers with a redirect | Refuse, and say that Envoy needs a direct link. GitHub release links redirect |
| URL can't be reached, or answers with an error | Save, with a warning. Gateway pods may be on another network |
| Fine | Show the size and the CPU type (amd64 or arm64) |

The result is part of the preview response, so the form shows it before saving. An unchanged URL and checksum isn't checked again.

Limits: 20 seconds in total, reading stops after 32 MiB, redirects are not followed, and two checks run at a time per backend.

**Requests to internal addresses.** The backend fetches a URL that a user typed. Private addresses must stay allowed, because internal file servers are the normal case. So:
- Loopback, link-local and cloud metadata addresses are refused, checked on the address actually connected to.
- No part of the response is ever returned, only the outcome, size, checksum and CPU type.

## When something goes wrong

| Problem | Effect |
|---|---|
| Download fails, or the checksum is wrong in the pod | Requests pass through without the module |
| The module refuses its config | Passes through the first time. Once the file is cached in the pod, Envoy rejects the listener update, which blocks updates for the whole gateway until the module is removed |
| The module crashes | The gateway pod restarts |
| The file was built for another CPU type | Like a failed download |

From 1.39, Envoy counts `remote_fetch_error` and `config_init_error`. Showing these in FastGateway belongs to the planned warning for WAF and WASM modules that aren't running, and is not part of this work.

## Version check

New capability `dynamicModules`: Envoy Gateway 1.8 or later, exposed to the frontend, off when the version is unknown. On older versions the form option is disabled with a reason and the API refuses to add a module. Removing one always works.

## Frontend

- A "Dynamic module" card next to the WASM card on the route create and edit pages and in the domain settings.
- The route and domain pages show the URL, checksum, filter name and config.
- The template page lists the modules in use and which routes and domains use them, because a crash affects all of them.

## Testing

**Proven in plain Docker** on 2027-01-02, with Envoy 1.38.4, 1.39.1 and 1.40.2 (Envoy Gateway 1.8, 1.9 and 1.10), as user 65532 without capabilities, like Envoy Gateway's pods. The module was a small C filter built against the 1.38 header. All three versions behaved the same:

| Check | Result |
|---|---|
| Module from a URL | Loads. A module built for 1.38 works on 1.40, which logs that it should be rebuilt |
| During the download | Envoy waits. A new pod isn't ready until it is done, and a live change keeps the old version until then. No request passes through without the module |
| 404, wrong checksum, redirect, wrong CPU type, not a module | Requests pass through without the module |
| 33.0 MB file / 33.6 MB file | Loads / requests pass through (the limit is 33,554,432 bytes) |
| Config refused, first load | Requests pass through |
| Config refused, file already cached | The listener update is rejected and the old config keeps running. Removing the module unblocks updates |
| Crash during a request | Envoy exits |

Envoy 1.38 has no counters for these failures; 1.39 and 1.40 have `remote_fetch_error` and `config_init_error`. A file for the wrong CPU type and a file that isn't a module both count as `remote_fetch_error`.

**Unit tests**
- Validation, naming and the rendered YAML, checked against the published definitions for 1.8.4, 1.9.1 and 1.10.1.
- Templates without modules render exactly as before.
- An update waiting for approval changes neither the list nor the live version.
- Moving to a new version registers it before the policy changes, and removes the old one afterwards.
- A file shared by two routes stays until the last one stops using it.
- A failure at each step leaves the old version working.
- Saving a template keeps its modules.
- Stop while an update waits for approval: the live policy loses only the module, and nothing of the update goes live.
- Stop and allow again, including a pending approval and a rollback with the stopped file, and a partial failure.
- The file check, with real files of each kind, including an oversized one and a loopback address.

**Database tests:** two deploys at once on one template keep both entries, and many waiting deploys don't block the one that runs.

**e2e on Envoy Gateway 1.10.1, and by hand on all versions:** a route and a domain with a test module, a version change, and removal. Also that registering a module doesn't restart the gateway pods.

## Rollout

- One new migration for the two tables. Nothing changes for templates without modules.
- Going back to an older release: remove all modules first. An older backend ignores the field, drops the list when a template is saved, and so breaks routes that still use a module. The release notes must say this.
- Backend first, then frontend.
