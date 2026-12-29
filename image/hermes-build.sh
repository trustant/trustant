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

# Build the Hermes Agent of the image (spec/367-hermes-image.md), in a build
# stage of image/Dockerfile. Usage: hermes-build.sh <commit> <root>
#
# <root> becomes a sealed Hermes: code, its own Node, npm, uv, Python and ripgrep
# (<root>/tools), the Python environment (<root>/.venv) and the built
# dashboard. It never installs anything into itself again, and its data goes to
# HERMES_HOME. Paths are fixed: <root> must be the final path in the image.
#
# WHY not the upstream install.sh: it ties the environment to HERMES_HOME, so
# with the data on the workspace volume Hermes would download Python, uv and its
# libraries again there. This is the way the upstream Dockerfile builds its own
# image, without the browser, ffmpeg (over 400 MB, only for voice and video), the
# desktop app and the optional backends.
#
# setup.sh runs it too, for the dev VM, with HERMES_NPM_PREFIX: the prefix of
# `npm install -g` (default /usr/local, the image's).
#
# Scratch files go to a temporary directory, removed at the end.
set -euo pipefail

COMMIT="${1:?commit}"
ROOT="${2:?root}"
WORK="$(mktemp -d)"
[ ! -e "$ROOT" ] || { echo "$ROOT already exists" >&2; exit 1; }
# The check at the end can leave a process still writing in $WORK: retry, and
# never fail a finished build for the scratch directory.
trap 'chmod -R u+w "$WORK" 2>/dev/null; rm -rf "$WORK" 2>/dev/null || { sleep 2; rm -rf "$WORK"; } || true' EXIT

export HERMES_HOME="$WORK/home" PYTHONDONTWRITEBYTECODE=1

echo "--- Hermes ${COMMIT:0:12}: source"
mkdir -p "$ROOT"
git init -q "$WORK/git"
git -C "$WORK/git" fetch -q --depth 1 https://github.com/NousResearch/hermes-agent.git "$COMMIT"
git -C "$WORK/git" archive --format=tar FETCH_HEAD | tar -x -C "$ROOT"
[ -z "${HERMES_LOCK_OVERRIDE:-}" ] || cp "$HERMES_LOCK_OVERRIDE" "$ROOT/pm/lock.json" # tests only
cd "$ROOT"
# Hermes warns at every start about a required tool that is missing: ffmpeg is
# left out on purpose, so it leaves the list too.
python3 - <<'PY'
import json
from pathlib import Path
path = Path("pm/lock.json")
lock = json.loads(path.read_text())
del lock["packages"]["ffmpeg"]
path.write_text(json.dumps(lock, indent=2, sort_keys=True) + "\n")
PY

echo "--- Hermes: Node, npm, uv, Python, ripgrep"
export HERMES_RUNTIME_DIR="$ROOT/tools"
python3 -c 'from pm import ensure; [ensure(name, explicit=True) for name in ("uv", "npm", "ripgrep")]'
tool() { python3 -c 'import sys; from pm import installed_package; print(installed_package(sys.argv[1]).binary)' "$1"; }
PYTHON="$(readlink -f "$(tool python)")"
"$PYTHON" - "$ROOT" "$PYTHON" <<'PY'
import sys
from pathlib import Path
sys.path.insert(0, sys.argv[1])
from pm import stage_manager_runtime
from scripts.bundles.payload import seal_pm_runtime
root, python = Path(sys.argv[1]), Path(sys.argv[2])
stage_manager_runtime(python=python, destination=root / "pm-runtime", project=root / "pm")
seal_pm_runtime(root, python)
PY

echo "--- Hermes: Python environment"
# What Trustant uses: ACP, dashboard, MCP, cron. The rest of upstream's `all`
# (Google, SMS, YouTube: over 100 MB) and every other backend is downloaded on
# the workspace volume when the user picks it.
"$PYTHON" -m pm.build_env --source "$ROOT" --python "$PYTHON" --cache "$WORK/uv" \
    --out "$ROOT/.venv" --no-install-project --sealed --record-selection \
    --extra acp --extra web --extra mcp --extra cron --extra pty --extra uvloop

echo "--- Hermes: dashboard and terminal UI"
# In a copy with its own tools: pnpm and node_modules never reach <root>.
mkdir "$WORK/front"
tar -c --exclude=./tools --exclude=./.venv --exclude=./pm-runtime -C "$ROOT" . | tar -x -C "$WORK/front"
.venv/bin/python -I scripts/generate_icons.py --source "$ROOT" --out "$WORK/icons"
(
    cd "$WORK/front"
    export HERMES_RUNTIME_DIR="$WORK/tools" HERMES_PYTHON="$ROOT/.venv/bin/python"
    python3 -c 'from pm import ensure; [ensure(name, explicit=True) for name in ("npm", "pnpm")]'
    PATH="$(dirname "$(tool pnpm)"):$(dirname "$(tool node)"):$PATH"
    export PATH
    node scripts/build/node-deps.mjs --source "$PWD" --workspace ui-tui --workspace web
    node scripts/build/tui.mjs --source "$PWD" --out "$WORK/products/tui"
    node scripts/build/web.mjs --source "$PWD" --icons "$WORK/icons" --out "$WORK/products/web"
)
mv ui-tui "$WORK/ui-tui-source"
cp -a "$WORK/products/tui" ui-tui
cp -a "$WORK/products/web" hermes_cli/web_dist

echo "--- Hermes: seal"
printf '{"schemaVersion":2,"commit":"%s","distribution":"docker","source":"trustant","updateMechanism":"external"}\n' "$COMMIT" >install-stamp.json
printf 'docker\n' >.install_method
.venv/bin/python - "$ROOT" <<'PY'
import json, sys
from pathlib import Path
sys.path.insert(0, sys.argv[1])
from docker.build_agent import assemble_image
root = Path(sys.argv[1])
assemble_image(root)
path = root / "install-stamp.json"
stamp = json.loads(path.read_text())
stamp["pmRuntime"] = str(root / "pm-runtime")
path.write_text(json.dumps(stamp) + "\n")
PY
# Move out what a sealed Hermes never reads: INERT_SNAPSHOT_DIRS in the upstream
# scripts/bundles/payload.py, except the products built above and one bridge.
mkdir "$WORK/unused"
for dir in tests tests-js website evals .github nix docker apps web scripts contributors; do
    [ ! -e "$dir" ] || mv "$dir" "$WORK/unused/"
done
mkdir scripts
cp -a "$WORK/unused/scripts/whatsapp-bridge" scripts/

# Files of the tools that nothing uses: Node's C headers and the shared Python
# library (the interpreter and its extensions are not linked to it). Do not run
# `strip` here: it breaks this Python build.
mv "$HERMES_RUNTIME_DIR"/node-*/include "$WORK/unused/node-include"
# `npm install -g` must land in /usr/local (the image) or in the user's prefix
# (setup.sh), not inside Hermes: this is npm's own builtin configuration file,
# read by every user and shell.
printf 'prefix=%s\n' "${HERMES_NPM_PREFIX:-/usr/local}" >"$(dirname "$(dirname "$(readlink -f "$HERMES_RUNTIME_DIR"/npm-*/bin/npm)")")/npmrc"
mkdir "$WORK/unused/libpython"
mv "$HERMES_RUNTIME_DIR"/python-*/lib/libpython3*.so* "$WORK/unused/libpython/"

# Some records are written private to the builder; Hermes runs as another user.
chmod -R a+rX "$ROOT"

HERMES_HOME="$WORK/check" .venv/bin/hermes acp --check
du -sh "$ROOT"
