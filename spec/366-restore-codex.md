# Restore Codex as a TruACP agent, next to Pi and Hermes

#331 removed Codex and Claude Code when Hermes was added. Codex is back, with its ChatGPT login: the TruACP agents are **Pi, Hermes and Codex**. Codex is **preinstalled**, both in the Docker image and in the dev VM through `setup.sh`. Claude Code stays removed, and Hermes does not change (installed on demand).

The code comes from what these commits removed, ported by hand because both also added Hermes and `acp` has moved on since:

- `trustant/trustant-acp` 64323d2 (state before it: b51a7be)
- `trustant/trustant` bac34ac

Codex and its ACP adapter are Apache-2.0, so they may ship in the image (#12).

## Plan

### 1. Install: image and VM

- `acp/pi.version`: `@openai/codex@0.180.0` and `@agentclientprotocol/codex-acp@2.18.0`, the latest versions (before #331: 0.144.6 and 1.1.4). The root `setup.sh` (VM) and `acp/setup.sh` (run by `image/Dockerfile`) both install this file.
- The adapter depends on `@openai/codex ^0.180.0`: keep the CLI pin in that range, or npm installs a second copy (over 400 MB).
- Root `setup.sh` checks `codex` and `codex-acp` on `PATH`; `acp/setup.sh` runs both with `--version`, so an image build fails if Codex is missing or does not run.

### 2. Codex in the agent list (`acp`)

- `config.json` and `DEFAULT_CONFIG`: agent `codex` (`apiKeyEnvVar: OPENAI_API_KEY`), last in the list. Pi stays the default.
- It runs the installed `codex-acp`, no longer `npx -y`, so the pinned adapter is the one that runs. A stored config with the old `npx` entry is moved to the new command.
- `REMOVED_AGENT_IDS` is only `claude`. A stored or saved session naming `codex` opens Codex again.

### 3. ChatGPT login (OAuth, device code)

- `server/codex-login.ts`, with `POST /api/codex/login-status` and `POST /api/codex/login-device`. If `codex login` exits without a code, its own error is reported at once instead of a timeout.
- `web/ChatApp.tsx`: login check when Codex is selected, "Sign in to Codex" popup (link, code, **I have signed in**), and the header gear that renews the login.
- **The login survives a redeploy**: the image sets `CODEX_HOME` to `~/workspace/.trustant/codex`, on the workspace volume (`image/supervisord.ini`), and `main/launch.go` creates it and passes it to TruACP. In the VM Codex keeps its default `~/.codex`.

### 4. Session behaviour

- Codex reads the whole `AGENTS.md` of the app: at server start and at launch `main/launch.go` adds `project_doc_max_bytes = 262144` to `config.toml` in Codex's home (`CODEX_HOME`, or `~/.codex` in the VM) when the file does not set it. The default, 32768, is less than the app's instructions (about 64 KB), so Codex loaded half of them and warned in the chat.
- Codex runs in `agent-full-access`, applied before the reasoning effort; the session fails with a clear error if the adapter does not offer that mode. TruACP allows every permission request of Hermes (issue #367).
- Reasoning effort selector, remembered per agent.
- Codex receives the app's managed MCP servers in `session/new`, `session/load`, `session/resume` and `session/fork`.

### 6. Codex on OpenAI only (the bridge was removed)

Codex uses its ChatGPT login and lists only its own OpenAI models. For a while it ran on the AI chosen in Configure, through a Responses to Chat Completions bridge in the server (`main/codexbridge.go`, `main/codex.go`, `TRUSTANT_CODEX_API_KEY`): the selector then showed the local model as default next to OpenAI models that could not work. That was reverted, in the server and in `acp`: no bridge, no `model`/`model_provider` written in `config.toml`, the popup and the gear are back.

A `config.toml` written in that period keeps `model`, `model_provider = "trustant"`, `model_context_window` and `[model_providers.trustant]`: remove them by hand. It was never released.

### 5. Legal, tests, docs

- `legal/deps.manual.txt`, `main/DEPS`, `LICENSE`, `NOTICE`.
- Go: `setup_test.go`. `acp`: `config-store`, `session-config`, `managed-runtime`, `setup-script`, and the new `codex-login` tests.
- `acp/SPEC.md`, `acp/setup.md`, `acp/README.md`, `acp/AGENTS.md`, `spec/setup.md`, `spec/4-launch.md`, `spec/pi.md`, `spec/331-hermes.md`, `AGENTS.md`.

## Checked

- `acp`: unit tests and build.
- A clean `acp/setup.sh` install (Linux x64): one copy of Codex, `codex` and `codex-acp` run.
- On that install, over the real adapter: Codex is listed, a session opens, `agent-full-access` and `high` are accepted.
- The login popup in a browser, with a stub `codex` in place of the ChatGPT sign-in.
- The two changed Go tests, run on their own.

## Not checked yet

- The full Go test suite, `./setup.sh` in the VM, and an image build.
- A real ChatGPT login and a prompt that edits a file and calls an MCP tool.
- The login after a redeploy.
- `DEPS`, `LICENSE` and `NOTICE` were edited by hand in the generated format: run `legal/deps.sh` to confirm.
