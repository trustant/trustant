#!/usr/bin/env bash
# Copyright 2025-2026 Nuvolaris Inc
#
# This program is free software: you can redistribute it and/or modify
# it under the terms of the GNU Affero General Public License as published
# by the Free Software Foundation, either version 3 of the License, or
# (at your option) any later version.
#
# This program is distributed in the hope that it will be useful,
# but WITHOUT ANY WARRANTY; without even the implied warranty of
# MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
# GNU Affero General Public License for more details.
#
# You should have received a copy of the GNU Affero General Public License
# along with this program.  If not, see <https://www.gnu.org/licenses/>.


# mcptest.sh - try trumcp against the development Trustant (port 8910), from the
# host. See spec/22-mcpserver.md.
set -euo pipefail
cd "$(dirname "$0")/.."

PORT=8910
BIN="$HOME/.local/bin/trumcp"
INSPECTOR="@modelcontextprotocol/inspector@2.17.0"

usage() {
  cat <<USAGE
Usage: ./util/mcptest.sh [-c] [-d] [-x] | -k

  (no arguments)        open the MCP Inspector on trumcp --port $PORT
  -c, --claude-code     build $BIN and register it in Claude Code
  -d, --claude-desktop  same, in Claude Desktop
  -x, --codex           same, in Codex
  -k, --kill            stop every running trumcp (yours)
  -h, --help            this help

Undo a registration with: $BIN --clean
USAGE
}

need() {
  command -v "$1" >/dev/null 2>&1 || { echo "✗ $1 not found on PATH" >&2; exit 1; }
}

TARGETS=()
while test $# -gt 0; do
  case "$1" in
    -c|--claude-code|-d|--claude-desktop|-x|--codex) TARGETS+=("$1") ;;
    -k|--kill) pkill -u "$(id -u)" -x trumcp && echo "✓ trumcp stopped" || echo "no trumcp running"; exit 0 ;;
    -h|--help) usage; exit 0 ;;
    *) echo "✗ unknown argument: $1" >&2; usage >&2; exit 2 ;;
  esac
  shift
done

need go
if test ${#TARGETS[@]} -gt 0; then
  mkdir -p "$(dirname "$BIN")"
  (cd cmd/trumcp && go build -o "$BIN" .)
  exec "$BIN" "${TARGETS[@]}" --port "$PORT"
fi

need npx
cd cmd/trumcp
exec npx -y "$INSPECTOR" -- go run . --port "$PORT"
