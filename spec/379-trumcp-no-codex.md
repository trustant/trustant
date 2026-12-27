# trumcp: no Codex, -c -d -C -D -l only; build.sh --go

## Problem

`trumcp` still registers in Codex (`-x`, `-X`, `--all`, `--clean`), which `start.sh` stopped using in #341.
The registration options must be only `-c -d` (register), `-C -D` (deregister) and `-l` (list). There is no
command that builds and installs the Go commands on the developer's machine.

## Plan

### trumcp (`cmd/trumcp`)

- Remove Codex: the options `-x`, `--codex`, `-X`, `--all`, `--clean`, `codexConfig`, the TOML reader and
  writer, the Codex agent of `--up`. An unknown option fails with the usage, as any other.
- Kept as they are: `-c`/`--claude-code`, `-d`/`--claude-desktop`, `-C`, `-D`, `-l`/`--list`, `--local`,
  `--up`, `--proxy`, `--port`.
- `-c -d` replace every other Trustant of that agent (cloud one included, with the #371 warning) and close
  with one line per agent saying the registration happened:
  `✓ <agent>: trustant registered -> <command> (<config>)`.
- `-C -D` deregister (cloud ones too, unless `--local`), as in #371.
- `-l` marks each line: `✓` when trumcp is registered, `⚠` when it is not:
  `⚠ <agent>  trumcp is not registered (<config>)`, and
  `⚠ <agent>  trumcp is not registered: <name> is the cloud version, <url> (<config>)` when only the cloud
  Trustant is there.
- A Codex entry written by an older `trumcp` is no longer read or removed.

### Callers

- `start.ps1`: no Codex detection, no `-x`; `-c` (clean) runs `trumcp -C -D` instead of `--clean`; texts.
- `uninstall.ps1`, `util/mcptest.sh`, `README.md`, `install`: texts no longer name Codex as a `trumcp` agent.

### `util/build.sh --go`

Compiles every command under `cmd/` (`trumcp`, `trugw`) for this machine with the `go` on PATH (or the one
`setup.sh` installed with `g`) and installs them in `~/.local/bin`, replacing the file atomically. No tag,
image, deploy or commit.

### Docs and tests

`AGENTS.md`, `spec/22-mcpserver.md`, `spec/build.md`, `spec/start.md` where they name the options;
`cmd/trumcp/trumcp_test.go`, and the script tests in `main/`.

Done as planned. `-l` also warns for an agent without a config file
(`trumcp is not registered: no config`). The `install` closing box and `README.md` name Claude Code where they
named Codex. `main/build_script_test.go` guards `--go`.
