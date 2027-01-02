# Dynamic modules

A dynamic module is a shared library (`.so`) that Envoy loads and runs on each request. Use one when Lua is too slow or WASM too limited for what you need. It needs **Envoy Gateway 1.8 or later**.

## Know this first

- **There is no sandbox.** The module runs inside Envoy. If it crashes, the gateway pod restarts, and every route on that pod is affected. It can also read all traffic there.
- **It fails open.** If Envoy can't download the file, or the checksum is wrong, requests pass through without the module. Don't use one for sign-in checks or as a firewall.
- **A refused config can block the gateway.** If the module refuses its config and Envoy already has the file, Envoy rejects later updates to that gateway until you remove the module. FastGateway can't check the config in advance, so try it on a test gateway first.

## Build a module

Build against the header of the **oldest** Envoy version you run. Envoy's guide says that a module built for one version also works on later ones.

| Envoy Gateway | Envoy |
|---|---|
| 1.8.4 | 1.38.4 |
| 1.9.1 | 1.39.1 |
| 1.10.1 | 1.40.2 |

The header is [`abi.h`](https://github.com/envoyproxy/envoy/blob/v1.38.4/source/extensions/dynamic_modules/abi/abi.h) in the Envoy repository. For a small working example in C, with its build commands, see [`e2e/servers/module-host`](../e2e/servers/module-host). Envoy also has a [Rust SDK](https://github.com/envoyproxy/envoy/tree/main/source/extensions/dynamic_modules/sdk/rust).

Build for the CPU type of your nodes, amd64 or arm64. One file works on one type only, and gateway pods on other nodes skip the module.

## Host the file

The gateway pods download the file, and FastGateway downloads it too when you save.

- The link must answer `200` directly, without a login. **Redirects don't work**, so GitHub release downloads can't be used.
- `http` and `https` both work. The checksum protects the file in either case.
- The file can be at most 32 MiB.
- Keep it online for as long as it is in use. Running pods keep working without it, but new and restarted pods skip the module, and FastGateway doesn't warn you yet.
- Don't put a token in the link. Everyone who can see the route can see it.
- Publish a new version under a new file name. If you replace the file behind a link, its checksum no longer matches.

Get the checksum with:

```bash
sha256sum module.so
```

## Use it

Open a route, or a domain's settings, and fill in **Extensions > Dynamic Module**:

| Field | Meaning |
|---|---|
| URL | Link to the `.so` file |
| SHA-256 | Its checksum |
| Filter name | Optional, for a file that contains several filters |
| Config | Optional JSON of at most 32 KiB, passed to the module |

- **On a route**, the change goes live after the normal approval and a deploy.
- **On a domain**, it goes live as soon as you save. There is no approval step.
- A route that has its own extensions or WAF doesn't run the domain's module. The domain page lists those routes.

FastGateway checks the file when you save, without running it. It refuses a wrong checksum, a redirect, a file that is too big, and a file that isn't an Envoy module for 64-bit Linux. If FastGateway can't reach the link, it only warns, in the preview and after saving, because your gateway pods may be on another network. It never downloads from loopback, link-local or cloud metadata addresses.

One gateway template can hold 16 different files.

## Stop a module

If a module causes trouble, an owner or project admin can open the gateway template and click **Stop module**. This removes it from every route and domain on that template at once, without approval. Their settings are kept, and other extensions keep running.

A stopped file stays out until someone clicks **Allow again**. A route can't be saved with it, so pick another file or turn the module off. A fixed version has a different checksum, so it isn't stopped.

Stopping only needs the Kubernetes API, so it also works while the gateway is down. Both actions are in the audit log.

## Before you go back to 0.8.0 or older

**Remove every module from your routes and domains first, and deploy.** Older versions don't know about modules. They drop the list when a gateway template is saved, and that breaks the routes that still use one.

Going back also means undoing the newer database migrations. Undoing the one for dynamic modules deletes which files are stopped and which routes and domains use them.
