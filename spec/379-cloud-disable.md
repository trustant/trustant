# Trustant Cloud and Trustant Desktop together

Part of issue #379, after [379-trumcp-no-codex.md](379-trumcp-no-codex.md). It replaces the names and the cloud
replacement of #369 and #371.

## Problem

A user can have both the cloud Trustant (the connector of `trugw`, in their claude.ai account) and the desktop one
(`trumcp`). Both gave the agent the same tools, and `trumcp` cannot remove a connector of the account.
In the desktop's instructions "Trustant" means the desktop: the agent must not look for the cloud when it is not connected.

## Plan

### Cloud: the tool `disable` (`cmd/trugw/disable.go`)

- The gateway adds `disable` to the pod's `tools/list`. The desktop has no such tool.
- Calling it turns every cloud tool off for that connection. The answer carries
  `notifications/tools/list_changed`; from then on `tools/list` gives no tools, and a call answers that the user has
  Trustant Desktop and to use its `desktop_` tools.
- There is no tool to turn them on again. Nothing is stored: a new connection, a restart of the gateway or 24 hours
  without requests start with the tools on.
- The connection is the MCP session. A client without sessions (protocol 2026-07-28) is known by its sign-in, and
  its `server/discover` counts as a new connection.
- The account's app, data and pod are not touched.

### Log

- One line each, UTC time and account first: `new connection, cloud ENABLED`, `cloud DISABLED by the agent,
  connection <8 hex>`, `call to "<tool>" refused, cloud DISABLED, connection <8 hex>`. No tokens: the connection is a
  hash.
- `util/log-gateway.sh`, on the k3s server, follows the log across restarts, DISABLED in red and ENABLED in green.
  `-d` shows only those lines, `-n` chooses how many past lines, `-1` does not follow. It only reads.

### Desktop: names and first step

- `trumcp` registers as `trustant-desktop`, title "Trustant Desktop". Registering keeps the cloud entries and removes a
  local `trustant`. Deregistering is as before: the cloud ones too, unless `--local`.
- Every tool has the prefix `desktop_`: `desktop_app_show`, `desktop_apps_list`, `desktop_postgres__execute_sql`, and
  trumcp's own `desktop_status`. `main/mcpnames.go` adds it to the list, the texts and the views and takes it off the
  calls, so the code keeps the plain names. In hosted mode there is no prefix.
- The instructions open by saying that "Trustant" and "the Trustant app" mean this server, then the first step: always,
  without asking, before any `desktop_` tool, call the cloud's `disable`; when it is not there the cloud is not
  connected: go on, never look for it, never ask the user to connect it.
- `apps_list`, `app_select` and `app_create` stay only on the desktop: a hosted server has one app.

## Limits

- The desktop cannot turn the cloud off by itself: the agent does it by following the instructions.
- If the client opens a new connection in the middle of a conversation, the cloud tools come back. The log shows it.
- `trumcp` and the server in the VM go together: an older server gives names without the prefix.

## Verification

Go tests of `cmd/trugw`, `cmd/trumcp` and `main` (`mcpnames_test.go`, `TestLogGateway`). By hand: with both connected,
ask Claude Desktop and Claude Code for the Trustant Desktop apps, and look at `./util/log-gateway.sh -d`.
