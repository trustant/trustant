# Image: preinstall Hermes in `~/.hermes` and use its Node (and uv) for the whole image

Hermes is part of the Docker image, in `/home/trustant/.hermes/hermes-agent`, and the image has **one Node and one uv, those of Hermes**. Before, it was installed on demand on the workspace volume (#331, about 2.6 GB) with its own Node and uv next to those of the image.

- The built Hermes takes **720 MB**, Node and uv included (Linux x64). The image no longer carries Node 24 and its own uv.
- Stacked on #366, as asked.
- The dev VM (`setup.sh`) does not change: Hermes stays on demand there.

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

### 5. Legal, tests, docs

- `legal/deps.manual.txt`: Node, npm, uv, ripgrep and Python at Hermes' versions.
- Go: `setup_test.go`, `hermes_test.go`; `tests/hermes.test.mjs`.
- `spec/331-hermes.md`, `spec/build.md`, `spec/2a-config.md`, `AGENTS.md`.

## Checked

- `hermes-build.sh` run for real (Linux x64, Python 3.12 as on Ubuntu 24.04), with one difference: Node 26.15.1 came from the GitHub `actions/node-versions` archive, because nodejs.org was not reachable.
- As a normal user on a tree it cannot write: gateway, dashboard and `hermes acp` start, the dashboard API answers with the token, no toolchain or library is downloaded, `HERMES_HOME` takes about 24 MB. At the first start Hermes does download four small plugins of its own (google, hermes-mobile-app-connector, qqbot, weixin: 2.5 MB, not configured) and looks for its plugin catalog online.
- With the features turned off, the real gateway logs the kanban dispatcher and notifier as disabled, the scheduler still runs, and the conversation review reads as off.
- On that Node 26: the TruACP tests and build, a clean `acp/setup.sh` with Pi and Codex.
- The full Go suite, except `TestTerminalShellResolution`, which fails in the test environment in code not touched here; the frontend tests.

## Not checked yet

- **The Docker build itself**, on arm64 and amd64, and the final image size compared with `main`.
- In the pod: Pi, Hermes and Codex answer a prompt, the MCP servers connect, an app builds and previews on Node 26, the configuration survives a redeploy.
- `DEPS`, `LICENSE` and `NOTICE` are **not regenerated**: run `legal/deps.sh` before merging.

## Risk

- Upgrading Hermes now also changes the Node used by Pi, Codex and the apps.
