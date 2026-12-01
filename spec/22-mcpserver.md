# MCP entry point (`/mcp`)

Trustant exposes one MCP server that lets an external agent (Claude Code,
Claude Desktop, Codex, Pi on the user's machine) drive Trustant end to end:
create apps from repos, launch them, edit the current app's files, use the
app's own MCP servers, save, push and publish. Code: `main/mcpserver.go`
(endpoint, token, tools, resources) and `main/mcpproxy.go` (proxied app MCP
servers). Client setup and local proxy: `util/mcp.py`. Issue #252.

## Endpoint

- Path **`/mcp`** on the `trustant.<domain>` host (`:8910`), MCP **Streamable
  HTTP** transport, stateful sessions. Built in the Go binary with
  `github.com/modelcontextprotocol/go-sdk` (pure Go, `CGO_ENABLED=0` safe).
- Every request needs `Authorization: Bearer <token>`. Missing or wrong: 401
  with `WWW-Authenticate: Bearer realm="trustant"`; the comparison is
  constant-time.
- `/mcp`, `/api/v1/token` and `/api/v1/current` are public in the session middleware
  (`publicAuthPath` in `auth.go`): they carry their own auth, and an agent
  cannot hold a browser session.
- The SDK's localhost DNS-rebinding protection is disabled: the bearer token
  already defeats rebinding, and the protection would refuse a
  `trustant.127.0.0.1.nip.io` client (WSL).

## Token

The **client owns the token**; the server only stores it.

- Client side: `util/mcp.py` keeps it in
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
`util/mcp.py refresh` rotates).

### `GET /api/v1/current`

Bearer-authenticated like `/mcp` (401 otherwise). Returns
`{"app": "<current app or \"\">", "active": <bool>}`; `active` is true when an
app is current (`WorkbenchDir/current`) **and** its Vite dev server (`:5173`)
is listening. Used by `util/mcp.py` to route the local proxy.

## Initialize

The `initialize` result carries `instructions`: what Trustant is, the
workflow (apps_list → app_create → app_launch → files_* → app_save →
app_push/app_deploy/app_publish), that the agent calls `ui_location` and opens
`urls.split` (app on top, ACP below) in its browser pane and reloads it after
changes, and which resources to read first.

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
| `app_status` | current app, git status, URLs, proxied server status | `GET /api/git/status/<name>` |
| `app_view` | URLs + HTTP status and `<title>` of the dev server home page | probes `127.0.0.1:5173` |
| `app_logs` `{lines?}` | tail (default 200, max 2000) of `ops-ide-devel.log` | `opsDevelLogPath` |
| `app_save` `{message?, name?}` | commit the workbench | `POST /api/git/save` |
| `app_push` `{name?, repo?}` | push to the production GitHub repo (`needs_config` → pass `repo`) | `POST /api/publish/push` (SSE) |
| `app_deploy` `{name?}` | deploy to the local OpenServerless | `POST /api/git/deploy` (SSE) |
| `app_publish` `{name?, apihost?, user?, password?}` | publish to production; license gates unchanged | `POST /api/publish/remote` (SSE) |

`name` defaults to the current app where optional.

**Seeing the app.** The server takes no screenshots and adds no browser
runtime (setup.sh forbids browser runtimes). `ui_location`, `app_view`,
`app_status` and `app_launch` return `urls` (below); the agent opens them in its
own browser pane (e.g. the Claude desktop app's side browser) to look at or
screenshot the app, and reloads after `app_launch` / `files_write`.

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
`GET /api/v1/token`) and the `python3 util/mcp.py` / `python3 util/mcp.py
refresh` commands. No token and no regenerate button: rotation is
`util/mcp.py refresh`.

## `util/mcp.py` (local proxy)

`python3 util/mcp.py [start|stop|remove|refresh|show] [-c|--claude-code]
[-d|--claude-desktop] [-x|--codex] [-m|--dotmcp] [--all] [--url URL]
[--token TOKEN] [--port PORT] [--no-configure] [--dry-run]`. Python standard
library only, so the same script runs on macOS, Linux and Windows.

**Targets are explicit**: `start` and `remove` need at least one of `-c`, `-d`,
`-x`, `-m` or `--all` (all four), else a usage error (exit 2) before anything
is touched; nothing is auto-detected. `start --no-configure` (proxy only),
`stop`, `show` and `refresh` take none. `-c` without the `claude` CLI on PATH
is skipped with a warning, so `--all` works without Claude Code.

- **URL**: `--url` (a trailing `/mcp` is accepted), else
  `http://trustant.<ip>.nip.io:8910` with `<ip>` from `current.ip` in the
  support dir, else `127.0.0.1` (WSL localhost forwarding). The Vite upstream
  is the same URL with the first label `trustant.` replaced by `vite.`.
- **start** (default): read the local token (or generate it; `--token`
  overrides), **bind `127.0.0.1:<port>` first** (default port **8912**; 8911
  is `util/proxy.sh`'s nginx), then save the token, `PUT <base>/api/v1/token`
  (bearer = the same token), and only on success configure the agents against
  **`http://127.0.0.1:<port>/mcp`**. A busy port therefore fails before the
  token or any agent config changes.
  - **Port in use**: if the holder is a previous `mcp.py` proxy — the pid in
    `mcp.pid` in the support dir (`{"pid","port"}`, written after the bind,
    removed on exit by its owner) when its command line says `mcp.py`, else the
    listener reported by `lsof` when its command line says `mcp.py` — it is
    sent `SIGTERM` and the bind is retried for up to 20 s (`✓ replaced the
    running proxy (pid N)`). Any other holder: `✗ 127.0.0.1:<port> is already
    in use by pid N (<cmd>); stop it or use --port` (the command line cut to
    100 characters). VS Code's extension host (`Code Helper`, `Code.exe`, …)
    holding the port means a remote window forwards it: the error says to stop
    that forward in the Ports view; VS Code is never killed. A zombie counts as exited.
    On Windows the command line is only the image name, so a `python` holder
    recorded in `mcp.pid` is taken as the proxy.
  - Then serve that port until **Enter** (when stdin is a terminal),
    **Ctrl-C** or **`SIGTERM`** (`stop`, or a newer `start` taking over). All
    three stop the proxy **and remove the targets this run configured** (as
    `remove` would; `--no-configure` removes nothing), remove `mcp.pid`, and
    print `✓ proxy stopped`. Further Ctrl-C/`SIGTERM` are ignored during the
    cleanup so it is never left half done; a configure that failed midway is
    cleaned up the same way. A taking-over `start` waits up to 20 s for the old
    proxy to finish its cleanup before it binds and configures, so the two never
    race on the same config files.
  - **`/mcp`** (and `/mcp/...`) → `<base>/mcp`, with any client
    `Authorization` replaced by `Bearer <token>`. Responses are streamed
    unbuffered (server-sent events); `Mcp-Session-Id` passes through.
  - **every other path** → decided per request from `GET /api/v1/current`
    (cached 1 s): app active → the Vite host; no app active → the Trustant host,
    with `/` mapped to `/applist.html`, so the app list (list, create, launch
    apps) shows on the same origin. While an app is active the Trustant UI is
    reached at its own URL.
  - Upstream `Host` is the target FQDN (`middleware.go` routes on the first
    label). `Origin`/`Referer` of the proxy are rewritten to the upstream (CSRF
    origin check), absolute `Location` headers pointing at either upstream back
    to the proxy, `Domain=` is dropped from `Set-Cookie`, and HTML responses get
    `Cache-Control: no-store` so a reload after launch/stop switches target.
  - `Connection: Upgrade` requests (Vite HMR, `/api/terminal`) are relayed as a
    raw byte tunnel.
  - It listens on `127.0.0.1` only and answers 403 to any `Host` other than
    `127.0.0.1:<port>` / `localhost:<port>` (DNS-rebinding guard: the token is
    injected with no other check).
- **refresh**: generate a new token, PUT it with the old one as bearer, save
  it. The agents need no change; rerun `start`, which replaces the running
  proxy. **stop**: `SIGTERM` the running proxy (found as above); no proxy is
  not an error.
- **remove**: drop the `trustant` entry from the selected targets (the token
  file is kept). **show**: Trustant URL, local MCP URL, token file, local and
  server fingerprints, the proxy (running with its pid, or not running), and
  per-agent configured / not configured (`.mcp.json` only when one exists in
  the current directory).
- Agents (idempotent — an existing `trustant` entry is replaced), all pointing
  at the local proxy and holding **no token**:
  - **Claude Code**: `claude mcp remove --scope user trustant`, then
    `claude mcp add --scope user --transport http trustant
    http://127.0.0.1:8912/mcp`.
  - **Claude Desktop** (`~/Library/Application Support/Claude/` on macOS,
    `%APPDATA%\Claude\` on Windows, `~/.config/Claude/` on Linux):
    `mcpServers.trustant = {command: "npx", args: ["-y", "mcp-remote",
    "http://127.0.0.1:8912/mcp", "--allow-http"]}` — Desktop's file only
    launches local commands. The file is backed up to `.bak`, other keys are
    kept; restart Desktop.
  - **Codex** (`${CODEX_HOME:-~/.codex}/config.toml`): the marked block and any
    other `[mcp_servers.trustant]` table are removed, then a block is appended
    between `# >>> trustant mcp >>>` / `# <<< trustant mcp <<<`:
    `[mcp_servers.trustant]`, `url = "http://127.0.0.1:8912/mcp"`.
  - **`.mcp.json`** (`-m`, project scope, **in the current directory**):
    `mcpServers.trustant = {type: "http", url: "http://127.0.0.1:8912/mcp"}`;
    other servers and keys kept, an existing file backed up to `.bak`. Removal
    pops the entry and deletes the file when nothing else is left in it.
- Tests: `python3 -m unittest util/mcp_test.py` (routing, Host guard,
  Location/Origin rewrite, Codex block, end-to-end through fake upstreams incl.
  streaming and a WebSocket tunnel, port takeover from a previous proxy,
  `stop`, a foreign port holder changing nothing, target flags, `.mcp.json`
  add/remove, and `SIGTERM` removing the configuration). `main/mcp_script_test.go` guards the
  source: loopback-only, Host guard, port 8912, bind before saving the token, PUT before configuring, no
  token in any agent config (incl. `.mcp.json`) or `.env`, replace-not-duplicate,
  the `--dotmcp`/`--all` flags and the cleanup on exit.
