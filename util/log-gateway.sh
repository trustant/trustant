#!/bin/bash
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

# log-gateway.sh — follow the log of the public MCP gateway (trugw) on this k3s
# server, with the lines saying whether the cloud tools were turned off in
# colour: DISABLED red, ENABLED green. See spec/379-cloud-disable.md. It only
# reads. When the gateway restarts it goes on with the new pod; ^C ends it.

set -euo pipefail
cd "$(dirname "$0")/.." # repo root

usage() {
  cat <<'USAGE'
Usage: ./util/log-gateway.sh [-d] [-n <lines>] [-1]

  -d          only the lines about turning the cloud tools off and on
  -n <lines>  how many past lines to start from (default 200, with -d all)
  -1          print and stop, without following
  -h          show this help

Run it on the k3s server where util/setup-gateway.sh installed the gateway.
USAGE
}

only=false lines="" follow=true
while getopts dn:1h opt; do
  case "$opt" in
    d) only=true ;;
    n) lines="$OPTARG" ;;
    1) follow=false ;;
    h) usage; exit 0 ;;
    *) usage >&2; exit 1 ;;
  esac
done
[[ "$lines" =~ ^[0-9]*$ ]] || { echo "ERROR: -n wants a number" >&2; exit 1; }
[[ -n "$lines" ]] || { $only && lines=-1 || lines=200; }

red="" green="" off=""
if [[ -t 1 ]]; then red=$'\e[1;31m' green=$'\e[1;32m' off=$'\e[0m'; fi

show() {
  local line
  while IFS= read -r line; do
    case "$line" in
      *"cloud DISABLED"*) printf '%s%s%s\n' "$red" "$line" "$off" ;;
      *"cloud ENABLED"*) printf '%s%s%s\n' "$green" "$line" "$off" ;;
      *) $only || printf '%s\n' "$line" ;;
    esac
  done
}

logs() { sudo k3s kubectl -n trustant-gateway logs deployment/trugw "$@"; }

if ! $follow; then
  logs --tail="$lines" | show
  exit
fi

sudo k3s kubectl -n trustant-gateway get deployment trugw >/dev/null \
  || { echo "ERROR: no gateway on this server (util/setup-gateway.sh installs it)" >&2; exit 1; }
from=(--tail="$lines")
while true; do
  logs -f "${from[@]}" | show || true
  from=(--since-time="$(date -u +%Y-%m-%dT%H:%M:%SZ)")
  echo "--- the log ended (gateway restarted?), connecting again" >&2
  sleep 2
done
