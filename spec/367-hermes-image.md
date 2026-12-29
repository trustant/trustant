# Image: preinstall Hermes in `~/.hermes` and use its Node (and uv) for the whole image

Hermes is part of the Docker image, in `/home/trustant/.hermes/hermes-agent`, and the image has **one Node and one uv, those of Hermes**. Before, it was installed on demand on the workspace volume (#331, about 2.6 GB) with its own Node and uv next to those of the image.

- The built Hermes takes **720 MB**, Node and uv included (Linux x64). The image no longer carries Node 24 and its own uv.
- Stacked on #366, as asked.
- The dev VM is the same: `setup.sh` builds Hermes first and uses its Node and uv (section 7).

## What we know (Hermes commit pinned in `main/hermes.version`)

- Hermes always uses its own pinned toolchain and has no option to use the system one, so the image adapts to Hermes: Node 26.15.1, npm 12.2.2, uv 0.13.5, Python 3.14.9.
- The upstream `install.sh` ties the Python environment to `HERMES_HOME`. With the data on the workspace volume, Hermes would download Python, uv and its libraries again there at the first start (about 800 MB). So the image does not use it: it builds a **sealed** Hermes, the way the upstream Dockerfile builds its own image.

## Plan

### 1. Build Hermes first, in its own stage

- `image/hermes-build.sh <commit> <root>`, run by the `hermes` stage of `image/Dockerfile`: source at the pin, tools, Python environment, dashboard, seal, `hermes acp --check`. Compilers, pnpm, `node_modules` and caches stay in that stage.
- `main/hermes.version` is the only pin; `image.sh` stages it.
- Changed from the first plan: a sealed build in a stage, not `install.sh`.

### 2. One Node and one uv

- No NodeSource and no `astral.sh/uv`. `/usr/local/bin/{node,npm,npx}` and `/usr/bin/{uv,uvx}` link to Hermes' copies.
- npm's builtin configuration sets the global prefix to `/usr/local`, so `npm install -g` never writes inside Hermes.
- The `trustant` user is created before Hermes is copied. Hermes is owned by root.
- The build fails if a system Node appears. `ops` may still bring its own uv.

### 3. What is in and what is out

- In: ACP, dashboard, MCP, cron, terminal; ripgrep.
- Out: ffmpeg (over 400 MB, voice and video), Google libraries (over 100 MB, Gmail/Calendar/Drive), SMS, YouTube, browser, computer use, desktop app, tests, docs, Node headers, the unused shared Python library.
- The Python extras are one list in `hermes-build.sh`. An optional backend chosen later is downloaded on the workspace volume; ffmpeg cannot be added later.
- Do not `strip` the Python binary: it breaks it.

### 4. Run time

- `HERMES_HOME` stays on the workspace volume: configuration, keys, sessions, dashboard token. They survive a redeploy.
- `TRUSTANT_HERMES_ROOT` (`image/supervisord.ini`) tells the server where the image's Hermes is. `hermesBinary` prefers it to an on-demand install left in the workspace, which is not deleted.
- `/api/hermes/status` has `builtin`; `/api/hermes/install` answers 409. The modal shows only the state and the restart of the services.

- Turned off (image and VM): the kanban background jobs (`kanban.dispatch_in_gateway`, `kanban.notify_in_gateway`), the review of every conversation, which spends tokens (`auxiliary.background_review.enabled`), and the update check (`updates.check`). `writeHermesDefaults` sets them once per `HERMES_HOME`, before the services start: what the user turns on again in the Hermes admin stays on. Scheduled jobs stay on.

### 5. Hermes admin viewer

- **Hermes dashboard**, a button of the app list's top bar shown only when Hermes is installed (Configure has no Hermes section), opens the Hermes dashboard in a full-page frame on `vite.<domain>`, the ingress that shows the running app. It replaces the `/hermes/` proxy and its new window.
- That ingress goes straight to port 5173, so the dashboard takes the place of the app: `main/hermes_view.go` listens on 5173 only while the viewer is open. If an app runs, the app list asks before stopping it. Launching an app closes the viewer.
- Port 5173 is outside the Trustant session, and the dashboard holds keys and a terminal. `POST /api/hermes/view` (session and CSRF) gives a one-time ticket, valid one minute, that buys an HttpOnly cookie. Writes and WebSockets must come from the dashboard's own origin, and only `trustant.<domain>` may frame it. The key ends with the viewer: Close, logout, an app launch, or 8 hours.
- The frame is on the name the browser used: behind a proxy that rewrites `Host` (`trumcp --proxy` on the Mac) that is `X-Forwarded-Host`, when it starts with `trustant.`. On the rewritten name the frame is on another site and its SameSite cookie is never sent back: the viewer then shows only "Open the Hermes dashboard from Trustant's app list".
- Hermes marks its dashboard deprecated, in favour of its Webapp (the Hermes Desktop workspace, another product: not used), with a notice above every page. The viewer dismisses it in the page it serves (`sessionStorage` key `dashboardDeprecatedBannerDismissed`, what the notice's own Dismiss sets).
- The dashboard also asks, above every page, whether to send usage metrics to Nous. Opening the viewer answers "No thanks" through Hermes' own route (`PUT /api/shared-metrics/consent`), only while the question is undecided: an answer given later in the dashboard is kept.
- The dashboard's page asks for a sign-in link when it has no token: the proxy gives the page a placeholder and puts the real token on each request, so the token never reaches the browser.

### 6. Legal, tests, docs

- `legal/deps.manual.txt`: Node, npm, uv, ripgrep and Python at Hermes' versions.
- Go: `setup_test.go`, `hermes_test.go`; `tests/hermes.test.mjs`.
- `spec/331-hermes.md`, `spec/build.md`, `spec/2a-config.md`, `AGENTS.md`.

### 7. The dev VM: `setup.sh` builds Hermes first

Asked after the first implementation: the VM must work like the image, with Codex and everything else on Hermes' Node and uv, and no other Node or uv installed.

- Step 3 of `setup.sh`, before anything is installed with npm or uv, builds the pin with `image/hermes-build.sh` into `~/.local/share/trustant/hermes-agent`, owned by the user. Not `~/.hermes/hermes-agent`: in the VM `~/.hermes` is `HERMES_HOME`, and an on-demand install may be there. It is not deleted.
- It rebuilds only when the commit or the build script changed (`.trustant-built`), after stopping the Hermes services. The build packages (`build-essential`, `python3`, `xz-utils`, `libatomic1`, ...) are installed with apt when missing.
- `node`, `npm`, `npx`, `uv`, `uvx` are links in `~/.local/bin`, the first entry of PATH, to Hermes' copies. Setup fails if `node`, `npm` or `uv` resolve elsewhere.
- No NodeSource and no `astral.sh/uv` installer. The `nodejs` package of an earlier setup is removed, unless another installed package needs it. The uv that ops brings stays, behind in PATH.
- `hermes-build.sh` takes `HERMES_NPM_PREFIX` (default `/usr/local`, the image's): setup passes `~/.npm-global`. It now removes its scratch directory. The removal is retried once and never fails the build: the final `hermes acp --check` can still be writing there.
- `run.sh` exports `TRUSTANT_HERMES_ROOT`, so the server behaves as in the image: `builtin` in the status, no install. At its start the server writes the systemd units again when they still run another Hermes (`hermesUnitsCurrent`).
- Not changed: `./start.sh -i` (a server prepared for the gateway) still installs Node 24 from NodeSource to build the images; it runs no `setup.sh`.

## Checked

- `hermes-build.sh` run for real (Linux x64, Python 3.12 as on Ubuntu 24.04), with one difference: Node 26.15.1 came from the GitHub `actions/node-versions` archive, because nodejs.org was not reachable.
- As a normal user on a tree it cannot write: gateway, dashboard and `hermes acp` start, the dashboard API answers with the token, no toolchain or library is downloaded, `HERMES_HOME` takes about 24 MB. At the first start Hermes does download four small plugins of its own (google, hermes-mobile-app-connector, qqbot, weixin: 2.5 MB, not configured) and looks for its plugin catalog online.
- With the features turned off, the real gateway logs the kanban dispatcher and notifier as disabled, the scheduler still runs, and the conversation review reads as off.
- On that Node 26: the TruACP tests and build, a clean `acp/setup.sh` with Pi and Codex.
- The full Go suite, except `TestTerminalShellResolution`, which fails in the test environment in code not touched here; the frontend tests.

- The viewer in Chrome with the real Hermes dashboard: pages, chat terminal over WebSocket, a configuration write; after Close the port is free and the sockets are closed.

- **`setup.sh` in the dev VM** (Lima, Ubuntu 24.04 arm64), which had Node 24 from NodeSource and the uv of the installer: the build takes about 4 minutes and 704 MB; `node` 26.15.1, `npm` 12.2.2 and `uv` 0.13.5 resolve to Hermes; the `nodejs` package is removed; Pi, Codex 0.180.0, the MCP servers and TruACP install and build on them; a second run does not rebuild (48 s). Then `run.sh`: the two systemd services run from the built Hermes, the dashboard answers on 9119, and the full Go suite passes in the VM.
- The rebase on `main` of 2026-12-27 (conflicts in `image/image.sh` and `spec/build.md`: both sides kept).

## Not checked yet

- In the VM: a prompt answered by Pi, Hermes and Codex, and an app built and previewed on Node 26. npm 12 blocks the install scripts of dependencies (`esbuild` here); the TruACP build passed anyway.
- `setup.sh` on Debian 12 (Python 3.11 starts the build there) and on WSL.

- **The Docker build itself**, on arm64 and amd64, and the final image size compared with `main`.
- The viewer through the real ingress, with an app running, and over HTTPS.
- In the pod: Pi, Hermes and Codex answer a prompt, the MCP servers connect, an app builds and previews on Node 26, the configuration survives a redeploy.
- `DEPS`, `LICENSE` and `NOTICE` are **not regenerated**: run `legal/deps.sh` before merging.

## Risk

- Upgrading Hermes now also changes the Node used by Pi, Codex and the apps.
