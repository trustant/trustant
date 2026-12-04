# MCP entry point (`/mcp`)

Trustant exposes one MCP server that lets an external agent (Claude Code,
Claude Desktop, Codex, Pi on the user's machine) drive Trustant end to end:
create apps from repos, launch them, edit the current app's files, use the
app's own MCP servers, save, push and publish. Code: `main/mcpserver.go`
(endpoint, token, tools, resources) and `main/mcpproxy.go` (proxied app MCP
servers). Client side: `trumcp` (`cmd/trumcp/`). Issue #252.

## Endpoint

- Path **`/mcp`** on the `trustant.<domain>` host (`:8910`), MCP **Streamable
  HTTP** transport, stateful sessions. Built in the Go binary with
  `github.com/modelcontextprotocol/go-sdk` (pure Go, `CGO_ENABLED=0` safe).
- Every request needs `Authorization: Bearer <token>`. Missing or wrong: 401
  with `WWW-Authenticate: Bearer realm="trustant"`; the comparison is
  constant-time.
- `/mcp`, `/api/v1/token`, `/api/v1/current` and `/api/v1/autostart` are public in the session middleware
  (`publicAuthPath` in `auth.go`): they carry their own auth, and an agent
  cannot hold a browser session.
- The SDK's localhost DNS-rebinding protection is disabled: the bearer token
  already defeats rebinding, and the protection would refuse a
  `trustant.127.0.0.1.nip.io` client (WSL).

## Token

The **client owns the token**; the server only stores it.

- Client side: `trumcp` keeps it in
  `~/Library/Application Support/Trustant/token.mcp` (macOS, next to
  `current.ip`), `${XDG_CONFIG_HOME:-~/.config}/trustant/token.mcp` (Linux/WSL),
  `%APPDATA%\Trustant\token.mcp` (Windows). Generated when missing (32 random
  bytes, hex), mode `0600`.
- Server side: `$WORKSPACE_DIR/token.mcp`, one line, `0600`, written
  atomically. An installer may pre-seed it. It is re-read when its mtime
  changes. If it is missing or empty at first use, the server generates a
  random token so `/mcp` is never open (unusable until a client PUTs its own).
- There is **no `.env` variable** for it.

### `GET /api/v1/token`

`{"set": true, "url": "<scheme>://<host>/mcp", "fingerprint": "<8 hex>"}`.
The fingerprint is the first 8 hex chars of sha256(token). The token itself is
never returned. Used by the Configure page.

### `PUT /api/v1/token`

Body `{"token": "<value>"}`. The value must match `^[A-Za-z0-9_-]{32,256}$`
(400 otherwise). It is written to `token.mcp` and every MCP session is closed
(clients reconnect with the new token). Reply `{"ok": true}`.

Authorization: with local login disabled (`TRUSTANT_AUTH_MODE` unset, the
default) it is as open as every other `trustant.<domain>` API — whoever reaches
that host can already use the terminal and file APIs; the token protects
`/mcp` only. With local login enabled a PUT needs either a UI session with a
valid CSRF header, or `Authorization: Bearer <current token>` (that is how
`trumcp` pushes its own).

### `GET /api/v1/current`

Bearer-authenticated like `/mcp` (401 otherwise). Returns
`{"app": "<current app or \"\">", "active": <bool>}`; `active` is true when an
app is current (`WorkbenchDir/current`) **and** its Vite dev server (`:5173`)
is listening. Used by `trumcp`'s `trustant_status`.

### `/api/v1/autostart`

Bearer-authenticated like `/mcp`. `POST` (202) makes sure an app is running, in
the background and detached from the request (30 min limit); concurrent calls
join. `GET` reports `{state, app, message, error}`, `state` being `idle`,
`creating`, `launching`, `ready` or `failed`. Code: `main/mcpautostart.go`.

1. After any launch in progress ends, a healthy running app is kept; the launch
   itself re-checks this under the lifecycle lock, so it never replaces an app
   started meanwhile.
2. Else `last-app` ([4-launch.md](4-launch.md)), if it still exists.
3. Else the most recently modified app.
4. Else it creates `myapp` from `trustable-ai/trureact` (templates
   `trustable-ai/trureact-templates`) with `POST /api/repo`.

Failures (including `missing_env`, with the names) are reported, never retried,
and never replaced by another app.

## Initialize

The `initialize` result carries `instructions`: what Trustant is, the
workflow (apps_list → app_create → app_launch → files_* → app_save →
app_push/app_deploy/app_publish), that the agent shows the app with `app_show`
and calls it again after every frontend change (with a browser pane it may also
use `ui_location` and `urls.split`), and which resources to read first.

## Tools

The lifecycle tools run the existing `/api` handlers **in process**
(`callAPI`: an `http.Request` against `http.DefaultServeMux`, with the Host of
the MCP client), so the UI and the MCP server share one implementation. The
session middleware wraps the mux, not the handlers, so it is not re-applied.
Streaming endpoints are called with `Accept: text/event-stream`: `progress`
events become MCP progress notifications (when the client sent a progress
token), `output` lines are returned (last 200), and the `done`/`error` payload
is the result. A result is an error when the HTTP status is ≥ 400 or the JSON
carries an `error` key (license prefixes `License required:` / `Host not
licensed:` pass through verbatim).

| Tool | Does | API |
|---|---|---|
| `ui_location` | where the user is (page, app, route), whether a tab is open, and all URLs | in-memory state |
| `apps_list` | apps + the current one | `GET /api/repo` |
| `app_create` `{name, repo, templates?, source?}` | new app from GitHub `owner/repo` (`source: "lovable"` converts a Lovable repo) | `POST /api/repo` |
| `app_launch` `{name}` | launch; app becomes current; returns result, output, URLs | `GET /api/launch/<name>` (SSE) |
| `app_stop` | stop the running app | `DELETE /api/launch` |
| `app_status` | current app, git status, URLs, proxied server status, `bundle {version, stale, error?}` | `GET /api/git/status/<name>` |
| `app_show` | bundle the frontend into one page and show it as an MCP App (below) | `vite build` in the workbench |
| `app_view` | URLs + HTTP status and `<title>` of the dev server home page | probes `127.0.0.1:5173` |
| `app_logs` `{lines?}` | tail (default 200, max 2000) of `ops-ide-devel.log` | `opsDevelLogPath` |
| `app_save` `{message?, name?}` | commit the workbench | `POST /api/git/save` |
| `app_push` `{name?, repo?}` | push to the production GitHub repo (`needs_config` → pass `repo`) | `POST /api/publish/push` (SSE) |
| `app_deploy` `{name?}` | deploy to the local OpenServerless | `POST /api/git/deploy` (SSE) |
| `app_publish` `{name?, apihost?, user?, password?}` | publish to production; license gates unchanged | `POST /api/publish/remote` (SSE) |

`name` defaults to the current app where optional.

**Seeing the app.** `app_show` displays the frontend inside the agent as an
MCP App (next section). The server takes no screenshots and adds no browser
runtime (setup.sh forbids browser runtimes). `ui_location`, `app_view`,
`app_status` and `app_launch` also return `urls` (below) for an agent with its
own browser pane.

## The frontend as an MCP App: `app_show`

Agents cannot open URLs of the VM, so the app is shown inside the agent with the
MCP Apps extension (`io.modelcontextprotocol/ui`, `@modelcontextprotocol/ext-apps`
protocol `2026-01-26`): a tool whose `_meta.ui.resourceUri` names a `ui://`
HTML resource that the host renders in a sandboxed iframe and talks to with
JSON-RPC over `postMessage`. Code: `main/mcpapp.go`, `main/mcpapp-shim.js`,
`main/mcpapp-vite.config.mjs` (both embedded).

| Tool / resource | Visibility | Does |
|---|---|---|
| `app_show` | model | `_meta.ui.resourceUri` (and the legacy `ui/resourceUri`) = `ui://trustant/app.html`; builds when stale; returns `{app, version, bytes, build_time, warnings?}` or the build error (`isError`) |
| `ui://trustant/app.html` | — | `text/html;profile=mcp-app`; the current bundle (built if stale), or a placeholder page when there is no app or the build failed |
| `app_version` | app | `{app, version, stale, error?}`; starts a background rebuild when stale |
| `app_bundle` | app | the bundled page as text (live reload) |
| `app_fetch` `{method?, path, headers?, body?}` | app | one HTTP request to the dev server (below) |

`visibility: ["app"]` (`_meta.ui.visibility`) keeps the last three for the view.

**Bundling into one file.**
1. `app_show` (or a stale resource read) writes `.trustant/vite.mcpapp.config.mjs`
   and runs `node_modules/.bin/vite build --config <it> --mode development` in
   the workbench (5 min limit, one build at a time). The config loads the app's
   own `vite.config.*` (`loadConfigFromFile`) and merges: `base: "./"`, `outDir:
   .trustant/mcpapp/dist`, `assetsInlineLimit` 1 GiB (imported images and fonts
   become `data:` URIs), `cssCodeSplit: false`, `modulePreload: false`,
   `copyPublicDir: false`, one chunk (`inlineDynamicImports`, `manualChunks`
   removed). The app's config and `package.json` are untouched; no npm package
   is added.
2. Go inlines `index.html`'s local `<script src>` (as `<script type="module">`,
   `</script` escaped) and `<link rel="stylesheet">` (as `<style>`), drops
   `modulepreload` links, and warns about any other file left in `dist`.
3. Quoted `"/x"`, `'./x'`, `` `/x` `` and `url(/x)` references to files of
   `public/` (Vite copies those verbatim, so they are never inlined) become
   `data:` URIs: 2 MiB per file, 10 MiB in all, otherwise a warning.
4. The **version** is the SHA-256 (16 hex) of that page; the shim, carrying the
   version, goes first in `<head>`. The result is `.trustant/mcpapp/app.html`
   (`.trustant/` is in the managed `.gitignore` block). A failed build keeps
   the last good bundle and reports the error with it; an unchanged tree is not
   rebuilt just to fail again.

**Staleness.** The bundle is stale when anything under the app is newer than
the newest source time the build saw, skipping `.git`, `.trustant`, `dist`,
`.acp-data`, every `node_modules` and the app root's own mtime (it moves when
`.trustant/` is created). The root `node_modules` is checked shallowly:
`node_modules/.package-lock.json` (npm rewrites it on every install) and the
top-level entries (not the dot ones: `.vite` is written by the dev server).

**Telling the client.**
- After a build with a new version the server sends `notifications/resources/updated`
  for `ui://trustant/app.html` to subscribed sessions (`resources/subscribe` is
  supported; other URIs are accepted and never notified). A subscription starts
  a watcher that, while any MCP session is open, checks every 2 s and rebuilds
  a shown bundle once its sources have been quiet for 1 s.
- Every `app_show` returns a new tool result, so the host renders a fresh view.
- The instructions and the `app_show` description tell the agent to call it
  after every frontend change; `files_write`/`files_delete` results end with
  `Frontend changed: call app_show to update the view.` unless the path is under
  `dist`, `.trustant`, `.git`, `.acp-data` or `packages` (functions).
  `package.json`, lockfiles and `node_modules` count.

**The shim** (classic script, first in `<head>`, inert outside an iframe):
- Sends `ui/initialize` (`appCapabilities.availableDisplayModes: [inline,
  fullscreen]`), then `ui/notifications/initialized`, then
  `ui/request-display-mode {mode: "fullscreen"}` (a host that refuses keeps it
  inline). Answers host requests (`ping`, `ui/resource-teardown`) with `{}`,
  reports `ui/notifications/size-changed` every 500 ms when the size changes.
- Hosts sandbox the view without `allow-same-origin`, so `location.origin` is
  `"null"` and `location.href` `about:srcdoc`, an invalid URL base on which
  React Router throws. With a `null` origin `URL` (and `URL.canParse`/`parse`) is
  wrapped to use `http://app.invalid/` instead of an `about:` or `null` base.
  Hash routers work; a `BrowserRouter` sees the path `srcdoc`.
- **`fetch`** to a relative or same-origin URL becomes `tools/call app_fetch`
  (method, path+query, headers, body as base64; `Request` objects, strings,
  `FormData`, `Blob`, `URLSearchParams` bodies); the result becomes a `Response`
  (status, statusText, headers, body). Other URLs use the real `fetch`. Errors
  reject with `TypeError` like `fetch`. `XMLHttpRequest`, WebSockets and
  `EventSource` are not routed.
- **Live reload**: every 2 s `app_version`; on a new version `app_bundle` and
  `document.open/write/close`. The window survives, but `document.open` erases
  its listeners, so the new page's shim re-attaches the message listener and
  the timers (`__trustant.attach`). If that fails it shows a bar "The app
  changed: ask the agent to run app_show".

**`app_fetch`.** `path` must start with a single `/`; the request goes to
`devServerAddr` (`127.0.0.1:5173`) with `Host: vite.<domain>`, so Vite serves it
and proxies `/api/my` to OpenServerless exactly as in the browser. Hop-by-hop
headers, `Host`, `Content-Length` and `Accept-Encoding` are dropped (the
transport decompresses); 60 s limit; responses over 8 MiB are an error. Result
`{status, statusText, headers (lower-case, joined with ", "), body (base64)}` as
text and `structuredContent`. No app running → an error naming `app_launch`.

Verified: unit tests, a real `vite build` of `trureact` (one 3.2 MB file, its
`public/` images inlined), and the shim in headless Chrome inside a fake host
with an `allow-scripts`-only sandbox (handshake, full screen, a POST through
`app_fetch`, live reload followed by another fetch). Not yet verified in Claude
itself.

## Where the user is: `ui_location`

`main/web/js/location.js` (loaded after `trustant-auth.js` by `applist.html`,
`app.html`, `configure.html`, `index.html`) POSTs `/api/v1/location`
`{page, app?, route?, query?}` on load, when the tab becomes visible, every
15 s while visible, and from `app.html`'s `confirmRoute` after the `ROUTE` and
`QUERY` cookies change. `page` is `applist`, `app`, `configure`, `index` or
`other`; on `app` the `app`/`route`/`query` come from the `NAME`/`ROUTE`/`QUERY`
cookies. Best effort: errors are ignored.

The server (`mcplocation.go`) keeps the latest report in memory (latest tab
wins). `POST /api/v1/location` validates `page` and `app` (400 otherwise),
strips a `#fragment`, and replaces a route that does not start with a single
`/` (e.g. `//host`) with `/`. `GET /api/v1/location` and the MCP tool
**`ui_location`** return `{active, seen_seconds_ago, page, app, route,
launched, urls}`; `active` is false when no report arrived in the last 45 s (no
Trustant tab open). Both are ordinary UI APIs (behind the session when local
login is on); the tool reads the state directly.

`urls` is built from the `trustant.<domain>` base and, for the app the UI has
open (else the launched app), the route the workbench shows (else `/`):

| Key | URL |
|---|---|
| `app` | `<scheme>://vite.<domain><route>[?<query>]#<route>` — exactly `app.html`'s right iframe |
| `dev` | `<scheme>://vite.<domain>/` |
| `acp` | `<scheme>://truacp.<domain>/` — `app.html`'s left iframe |
| `split` | `<scheme>://trustant.<domain>/split.html[?route=..&query=..]` |
| `split_app` / `split_acp` | `split` plus `view=app` / `view=acp` |
| `workbench` / `applist` | `trustant.<domain>/app.html`, `/applist.html` |

## `split.html`: app on top, ACP below

`main/web/split.html` stacks two full-width iframes, the **app on top** and the
**ACP below**, with a 6 px draggable divider (default 60/40, clamped
10–90 %, ratio kept in `localStorage`) and nothing else: no Trustant header,
toolbar or chrome. Query: `view=app|acp` (one pane full screen), `ratio=`,
`route=`, `query=`. The URLs are derived from `location.host` like
`applist.html` does (`vite.<domain>`, `truacp.<domain>`).

It is made for an agent's side browser, which has no Trustant cookies or
session, so:

- it is **self-contained** (inline CSS, no Tailwind, no `trustant-auth.js`);
- it is **public** in the session middleware (`publicAuthPath`): it only frames
  `vite.`/`truacp.`, which the session middleware never sees, and holds no data;
- the route comes from `?route=`/`?query=` (the MCP URLs carry them), falling
  back to the `ROUTE`/`QUERY` cookies, then `/`;
- it does **not** report its location: it is the agent's view, and reporting
  would overwrite where the user actually is.

### File tools (current app only)

`files_list {path?}`, `files_read {path}`, `files_write {path, content}`,
`files_delete {path, recursive?}`, `files_search {pattern, path?, regex?}`.

- Listing and reading reuse `GET /api/files/<name>` (skipped dirs, 1 MB view
  limit, binary detection).
- Every path is resolved inside `$WORKBENCH_DIR/<current>` with
  `resolveWorkbenchPath` (no absolute paths, no `..`, symlinks must resolve
  inside). Writes and deletes additionally resolve the **deepest existing
  ancestor** (`resolveWritablePath`), so a new file under a symlinked folder
  that points outside the workbench is refused. The app root itself cannot be
  deleted.
- Read-only (launch regenerates them or they are its contract,
  [13-gitignore.md](13-gitignore.md)): `.mcp.json`, `.env`, `.env.production`,
  `.openserverless-contract.md`, `CLAUDE.md`, `.claude`, and everything under
  `.git/`, `.acp-data/`, `.claude/` (write to `.agents/` instead).
- `AGENTS.md` and `.gitignore` are writable but cannot be deleted; a write is
  passed through `mergeManagedAppAgents` / `mergeManagedGitignore`, so the
  Trustant-managed block is always preserved.
- `files_write` max 5 MB; existing file mode is kept, new files are `0644`,
  parent folders are created. `files_search` skips binary and > 1 MB files and
  returns at most 200 `path:line: text` matches.

## Proxied app MCP servers

`mcpProxyManager` re-exposes the current app's MCP servers (openserverless,
react, postgres, redis, milvus, mongodb, s3, ...):

- Source: the **private** config launch writes (`managedMCPConfigPath`,
  `~/.config/trustant/runtime/<app>/mcp.json`, full credentials), never the
  public `.mcp.json`.
- Each server is connected as an MCP client: stdio servers as child processes
  in the app dir with the configured env, in their own process group (killed
  as a group on stop; on Linux also `Pdeathsig=SIGTERM` so they never outlive
  Trustant); http servers over Streamable HTTP. Servers start in parallel, each
  bounded by 90 s.
- Every remote tool is registered as **`<server>__<tool>`** (non
  `[A-Za-z0-9_-]` replaced by `_`, max 64 chars), description prefixed with
  `[<server>]`, original input schema and annotations. Calls and results are
  forwarded unchanged. Credentials stay on the host.
- Sync is lazy: on every `/mcp` request and after `app_launch`/`app_stop`, the
  manager compares the current app and the private config's mtime; on a change
  it restarts the proxies in the background. Nothing is spawned while no MCP
  client is connected. Tool changes emit `notifications/tools/list_changed`.
  Stopping the proxies re-registers their tools as stubs instead of removing
  them.
- A server that fails to start is reported in `app_status.mcp_servers`; the
  others keep working.
- **Stable tool names (stubs).** Every server's tool list is cached on each
  successful connect in `~/.config/trustant/runtime/mcp-tools.json` (`0600`,
  metadata only: name, title, description, input schema, annotations — never
  env or credentials). Tools a server stops exposing stay in the cache. On the
  first `/mcp` request (before the first `tools/list`) and whenever the
  proxies stop (no app current, app switch, config change), every cached tool
  whose server is not live is registered as a **stub** under the same
  `<server>__<tool>` name; a live connection replaces it. A stub call returns
  an error: "no app is active: call apps_list, then app_launch (or app_create
  first)" when no app is current, otherwise that the server of the current app
  is not available (starting, or its error), see `app_status`. Stubbed servers
  show `stub (no app active)` in `app_status.mcp_servers`. So the tool list
  never shrinks during a Trustant run, and clients that ignore
  `list_changed` (Codex) keep working. With no cache yet (never launched), the
  tools appear after the first launch.

## Resources and prompt

| URI | Content |
|---|---|
| `trustant://instructions/openserverless` | embedded `openserverless-instructions.md` |
| `trustant://instructions/contract` | embedded `openserverless-contract.md` |
| `trustant://instructions/app-agents` | embedded `app-agents.md` |
| `trustant://app/agents` | the current app's `AGENTS.md` |
| `trustant://app/skills/{name}` | `.agents/skills/<name>/SKILL.md` of the current app |

Prompt **`build_fullstack_app`** `{goal?}`: the initialize instructions, the
OpenServerless instructions and the contract composed into one user message,
plus the goal.

## Configure page

An "MCP Server" card shows the MCP URL, the token fingerprint (from
`GET /api/v1/token`) and the `trumcp --all` / `trumcp --clean` commands. No
token and no regenerate button.

## `trumcp` (stdio server, `cmd/trumcp/`)

A Go command the agents launch over stdio, on the host (outside the VM). Own
module, pure Go (darwin/linux/windows), one direct dependency (`go-sdk`, pinned
as in `main/go.mod`, checked by a test, so `legal/deps.sh` already covers it).

`trumcp [--port N] [-c|--claude-code] [-d|--claude-desktop] [-x|--codex] [--all] [--clean]`

- No registration flag: MCP server on stdin/stdout. stdout carries the protocol
  only; logs go to stderr. Started from a terminal it prints the usage (exit 2).
- **`--port`**: Trustant port, default **80** (production); development is
  **8910**.

### Finding Trustant

- Support dir: `~/Library/Application Support/Trustant` (macOS),
  `%APPDATA%\Trustant` (Windows), `${XDG_CONFIG_HOME:-~/.config}/trustant`
  (Linux/WSL). `current.ip` is re-read on every connection. Windows only: when
  it is missing, `127.0.0.1` (WSL localhost forwarding; `start.ps1` writes it
  inside WSL).
- Host names are always `trustant.miniops.me` and `vite.miniops.me` (`:port`
  omitted for 80). They are never resolved: `trumcp` dials
  `<current.ip>:<port>` and sends them as `Host`. URLs returned by the server
  (`ui_location`, `split.html`) use the same names, so a browser needs the port
  forwarded to localhost (Lima does, while Trustant listens).
- Distinct errors, each saying what to do: `current.ip` missing / not an IP, VM
  unreachable, nothing on the port (suggests the other port), answering but not
  the Trustant MCP API (not deployed, starting or too old), token refused.

### Token

`token.mcp` in the support dir is created with an exclusive link, so agents
starting together agree on one; a malformed file is an error, never replaced.
Before forwarding, `GET /api/v1/token` is compared and the token is **PUT only
when the fingerprint differs**, because a PUT closes every MCP session. A 401
re-syncs and retries once. With local login on, a refused PUT asks to copy the
file to `$WORKSPACE_DIR/token.mcp`. No token in agent configs, argv or logs.

### Bridge

- `initialize` is always answered: one connection attempt (5 s), then offline.
  It retries every 10 s; a new VM IP reconnects.
- Tools, resources, resource templates and prompts are mirrored and refreshed on
  `list_changed`; calls, results, protocol errors, cancellation and progress
  pass through.
- The last tool list is kept in `mcp-tools-client.json` (support dir, `0600`,
  metadata only) and served offline; those calls return `isError` with the
  error above. Resources and prompts appear once connected.
- A request is repeated only when the server reports the session missing (so it
  was not processed). A connection lost midway says it may or may not have
  completed.
- **Autostart**: `POST /api/v1/autostart` once per process, on the first
  connection (also a late one, repeated only until Trustant accepts it), not on
  reconnects: an `app_stop` lasts until the next agent start. A server without
  it is tolerated. It never delays `initialize`.
- Local tool **`trustant_status`**: availability and error, VM address, URL,
  current app (`GET /api/v1/current`), `autostart`.
- **Subscriptions**: `resources/subscribe` is advertised; the URIs the client
  subscribes to are subscribed upstream (again on every new upstream session)
  and `notifications/resources/updated` is relayed. Tool `_meta` (MCP App
  `ui.resourceUri`, `visibility`) and resource MIME types pass through unchanged.

### Registration

Needs no running VM; stores the absolute path of the executable (refused for a
`go run` binary) plus `--port N` when not 80. Replaces any existing `trustant`
entry, `--clean` removes it from all agents or only those given.

- **Claude Code**: `claude mcp remove`/`add --scope user trustant -- <path>`.
  No `claude` on PATH: error with `-c`, warning otherwise.
- **Claude Desktop**: `mcpServers.trustant = {command, args}`; other keys kept,
  `.bak` backup, invalid JSON left untouched. Restart Desktop.
- **Codex**: marked block in `${CODEX_HOME:-~/.codex}/config.toml`, `.bak` backup.

The binary will ship in the Trustant bundle (packaging is not in this repo).

### `util/mcptest.sh` (development)

On the host, always `--port 8910`. No arguments: the MCP Inspector (pinned) on
`go run . --port 8910`. `-c`, `-d`, `-x` (combinable): build
`~/.local/bin/trumcp` and register it. `-u` deregisters (`trumcp --clean`) from
all three, or only the ones given.
Inspector mode first stops a running test and restarts it. It
saves the Inspector's pid in `tmp/mcptest.pid`; Ctrl-C (or TERM/HUP) stops the
whole process tree, `trumcp` included, and removes the file. `-k` stops a running
test: the saved pid (verified), else an Inspector on its port. `trumcp` servers
launched by agents are never touched.

Tests: `cd cmd/trumcp && go test -race ./...`.
