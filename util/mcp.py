#!/usr/bin/env python3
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

"""mcp.py - local Trustant MCP proxy (spec/22-mcpserver.md).

`python3 util/mcp.py -c|-d|-x|-m|--all` (start) pushes the token to Trustant,
configures the chosen targets (Claude Code, Claude Desktop, Codex, a .mcp.json
in the current directory) against http://127.0.0.1:8912/mcp, and serves that
port until Enter, Ctrl-C or `stop`, which also removes those configurations:

  /mcp        -> trustant.<ip>.nip.io:8910/mcp, Authorization: Bearer added
  any other   -> the current app's Vite (vite.<ip>.nip.io:8910) when an app
                 is active, else the Trustant app list (trustant.<ip>...)

The token lives only on this machine (token.mcp next to current.ip) and in
the proxy: the agents' configs hold no secret. Standard library only, so the
same script runs on macOS, Linux and Windows.
"""

import argparse
import errno
import hashlib
import http.client
import json
import os
import secrets
import shutil
import signal
import socket
import ssl
import subprocess
import sys
import threading
import time
import urllib.parse
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

NAME = "trustant"
DEFAULT_PORT = 8912
CODEX_BEGIN = "# >>> trustant mcp >>>"
CODEX_END = "# <<< trustant mcp <<<"
HOP_BY_HOP = {
    "connection", "keep-alive", "proxy-authenticate", "proxy-authorization",
    "te", "trailer", "trailers", "transfer-encoding", "upgrade", "host",
}


def ok(msg):
    print(f"\033[0;32m✓ {msg}\033[0m", flush=True)


def warn(msg):
    print(f"\033[1;33m⚠ {msg}\033[0m", flush=True)


class Fail(Exception):
    pass


# --- Where things live --------------------------------------------------------

def support_dir():
    if sys.platform == "darwin":
        return os.path.expanduser("~/Library/Application Support/Trustant")
    if os.name == "nt":
        return os.path.join(os.environ.get("APPDATA", os.path.expanduser("~")), "Trustant")
    return os.path.join(os.environ.get("XDG_CONFIG_HOME") or os.path.expanduser("~/.config"), "trustant")


def desktop_config():
    if sys.platform == "darwin":
        return os.path.expanduser("~/Library/Application Support/Claude/claude_desktop_config.json")
    if os.name == "nt":
        return os.path.join(os.environ.get("APPDATA", ""), "Claude", "claude_desktop_config.json")
    return os.path.join(os.environ.get("XDG_CONFIG_HOME") or os.path.expanduser("~/.config"),
                        "Claude", "claude_desktop_config.json")


def codex_config():
    return os.path.join(os.environ.get("CODEX_HOME") or os.path.expanduser("~/.codex"), "config.toml")


def token_file():
    return os.path.join(support_dir(), "token.mcp")


def base_url(url_arg):
    """Trustant base URL: --url, else trustant.<current.ip>.nip.io:8910."""
    if url_arg:
        base = url_arg.rstrip("/")
        return base[: -len("/mcp")] if base.endswith("/mcp") else base
    ip = ""
    try:
        with open(os.path.join(support_dir(), "current.ip")) as f:
            ip = f.read().strip()
    except OSError:
        pass
    return f"http://trustant.{ip or '127.0.0.1'}.nip.io:8910"


def vite_base(base):
    """vite.<domain> for trustant.<domain>: middleware.go routes by first label."""
    u = urllib.parse.urlsplit(base)
    host = u.hostname or ""
    if not host.startswith("trustant."):
        raise Fail(f"cannot derive the Vite host from {base}: the host must start with 'trustant.'")
    netloc = "vite." + host[len("trustant."):] + (f":{u.port}" if u.port else "")
    return urllib.parse.urlunsplit((u.scheme, netloc, "", "", ""))


# --- Token --------------------------------------------------------------------

def new_token():
    return secrets.token_hex(32)


def valid_token(tok):
    return 32 <= len(tok) <= 256 and all(c.isascii() and (c.isalnum() or c in "_-") for c in tok)


def read_token():
    try:
        with open(token_file()) as f:
            return f.read().strip()
    except OSError:
        return ""


def save_token(tok, dry):
    if dry:
        print(f"[dry-run] write token to {token_file()}")
        return
    os.makedirs(support_dir(), exist_ok=True)
    tmp = token_file() + ".tmp"
    fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
    with os.fdopen(fd, "w") as f:
        f.write(tok + "\n")
    os.replace(tmp, token_file())


def fingerprint(tok):
    return hashlib.sha256(tok.encode()).hexdigest()[:8]


def http_request(method, url, body=None, headers=None, timeout=15):
    u = urllib.parse.urlsplit(url)
    conn = upstream_connection(u.scheme, u.hostname, u.port, timeout)
    try:
        path = (u.path or "/") + (f"?{u.query}" if u.query else "")
        conn.request(method, path, body=body, headers=headers or {})
        resp = conn.getresponse()
        return resp.status, resp.read().decode("utf-8", "replace")
    finally:
        conn.close()


def put_token(base, new, current, dry):
    """current is the bearer: needed when Trustant has local login enabled."""
    if dry:
        print(f"[dry-run] PUT {base}/api/v1/token (fingerprint {fingerprint(new)})")
        return
    try:
        code, msg = http_request("PUT", base + "/api/v1/token", json.dumps({"token": new}),
                                 {"Content-Type": "application/json", "Authorization": f"Bearer {current}"})
    except OSError as e:
        raise Fail(f"Trustant is not answering at {base} ({e}); is it running? use --url")
    if code == 401:
        raise Fail(f"Trustant refused the token ({msg.strip()}). Local login is enabled: run 'refresh' "
                   "from a machine holding the current token, or set it from the UI.")
    if code != 200:
        raise Fail(f"PUT {base}/api/v1/token failed: HTTP {code} {msg.strip()}")
    ok(f"token pushed to {base} (fingerprint {fingerprint(new)})")


# --- Agents -------------------------------------------------------------------

def has_claude():
    return shutil.which("claude") is not None


def run(cmd, dry, quiet=False):
    if dry:
        print("[dry-run] " + " ".join(cmd))
        return 0
    exe = shutil.which(cmd[0]) or cmd[0]  # claude.cmd on Windows
    out = subprocess.DEVNULL if quiet else None
    return subprocess.call([exe] + cmd[1:], stdout=out, stderr=out)


def claude_add(mcp_url, dry):
    if not has_claude():
        warn("claude CLI not found, skipping Claude Code")
        return
    run(["claude", "mcp", "remove", "--scope", "user", NAME], dry, quiet=True)
    if run(["claude", "mcp", "add", "--scope", "user", "--transport", "http", NAME, mcp_url], dry) != 0:
        raise Fail("claude mcp add failed")
    if not dry:
        ok(f"Claude Code: {NAME} -> {mcp_url}")


def claude_remove(dry):
    if has_claude():
        run(["claude", "mcp", "remove", "--scope", "user", NAME], dry, quiet=True)
        if not dry:
            ok(f"Claude Code: {NAME} removed")


def _edit_json(path, fn, dry, what):
    """Read-modify-write a JSON config: other keys kept, previous file in .bak."""
    if dry:
        print(f"[dry-run] {what} in {path}")
        return False
    os.makedirs(os.path.dirname(path), exist_ok=True)
    cfg = {}
    if os.path.exists(path) and os.path.getsize(path) > 0:
        with open(path) as f:
            cfg = json.load(f)
        shutil.copyfile(path, path + ".bak")
    fn(cfg)
    tmp = path + ".tmp"
    with open(tmp, "w") as f:
        json.dump(cfg, f, indent=2)
        f.write("\n")
    os.replace(tmp, path)
    return True


def desktop_add(mcp_url, dry):
    # Desktop's config only launches local commands: mcp-remote bridges to HTTP.
    args = ["-y", "mcp-remote", mcp_url, "--allow-http"]

    def fn(cfg):
        cfg.setdefault("mcpServers", {})[NAME] = {"command": "npx", "args": args}

    if _edit_json(desktop_config(), fn, dry, f"set mcpServers.{NAME}: npx {' '.join(args)}"):
        ok(f"Claude Desktop: {NAME} -> {mcp_url} (restart Claude Desktop)")


def desktop_remove(dry):
    if not os.path.exists(desktop_config()):
        return
    if _edit_json(desktop_config(), lambda cfg: cfg.get("mcpServers", {}).pop(NAME, None), dry,
                  f"delete mcpServers.{NAME}"):
        ok(f"Claude Desktop: {NAME} removed")


def dotmcp_path():
    """Project-scope .mcp.json in the current directory (Claude Code and others)."""
    return os.path.join(os.getcwd(), ".mcp.json")


def dotmcp_add(mcp_url, dry):
    def fn(cfg):
        cfg.setdefault("mcpServers", {})[NAME] = {"type": "http", "url": mcp_url}

    if _edit_json(dotmcp_path(), fn, dry, f"set mcpServers.{NAME}: {mcp_url}"):
        ok(f".mcp.json: {NAME} -> {mcp_url} ({dotmcp_path()})")


def dotmcp_remove(dry):
    path = dotmcp_path()
    if not os.path.exists(path):
        return
    if dry:
        print(f"[dry-run] delete mcpServers.{NAME} in {path}")
        return
    with open(path) as f:
        cfg = json.load(f)
    if NAME not in cfg.get("mcpServers", {}):
        return
    cfg["mcpServers"].pop(NAME)
    if not cfg["mcpServers"] and set(cfg) == {"mcpServers"}:
        os.remove(path)  # it held only trustant: leave no empty file behind
        ok(f".mcp.json: removed {path}")
        return
    _edit_json(path, lambda c: c["mcpServers"].pop(NAME, None), dry, f"delete mcpServers.{NAME}")
    ok(f".mcp.json: {NAME} removed")


def codex_strip_text(text):
    """Drop the managed block and any other [mcp_servers.trustant] table."""
    out, skip, table = [], False, False
    for line in text.splitlines():
        if line == CODEX_BEGIN:
            skip = True
            continue
        if line == CODEX_END:
            skip = False
            continue
        if skip:
            continue
        stripped = line.strip()
        if stripped.startswith("["):
            table = stripped in (f"[mcp_servers.{NAME}]", f"[mcp_servers.{NAME}.env]",
                                 f"[mcp_servers.{NAME}.http_headers]")
        if not table:
            out.append(line)
    return "\n".join(out).rstrip("\n") + ("\n" if out else "")


def codex_block(mcp_url):
    return f'{CODEX_BEGIN}\n[mcp_servers.{NAME}]\nurl = "{mcp_url}"\n{CODEX_END}\n'


def codex_add(mcp_url, dry):
    path = codex_config()
    if dry:
        print(f"[dry-run] write to {path}:\n{codex_block(mcp_url)}", end="")
        return
    os.makedirs(os.path.dirname(path), exist_ok=True)
    text = ""
    if os.path.exists(path):
        with open(path) as f:
            text = f.read()
    text = codex_strip_text(text)
    text = (text + "\n" if text.strip() else "") + codex_block(mcp_url)
    with open(path, "w") as f:
        f.write(text)
    ok(f"Codex: {NAME} -> {mcp_url}")


def codex_remove(dry):
    path = codex_config()
    if dry:
        print(f"[dry-run] remove {NAME} from {path}")
        return
    if os.path.exists(path):
        with open(path) as f:
            text = f.read()
        with open(path, "w") as f:
            f.write(codex_strip_text(text))
    ok(f"Codex: {NAME} removed")


# --- Proxy --------------------------------------------------------------------

def upstream_connection(scheme, host, port, timeout):
    if scheme == "https":
        return http.client.HTTPSConnection(host, port or 443, timeout=timeout)
    return http.client.HTTPConnection(host, port or 80, timeout=timeout)


class Router:
    """Decides where a request goes. Kept free of sockets so it is testable."""

    def __init__(self, base, token, port, current=None, ttl=1.0, vite=None):
        self.trustant = base
        self.vite = vite or vite_base(base)
        self.token = token
        self.port = port
        self.ttl = ttl
        self._current = current or self._fetch_current
        self._lock = threading.Lock()
        self._cache = (0.0, {"app": "", "active": False})

    def allowed_host(self, host):
        return (host or "").lower() in (f"127.0.0.1:{self.port}", f"localhost:{self.port}")

    def local_origin(self):
        return f"http://127.0.0.1:{self.port}"

    def _fetch_current(self):
        try:
            code, body = http_request("GET", self.trustant + "/api/v1/current",
                                      headers={"Authorization": f"Bearer {self.token}"}, timeout=3)
            if code == 200:
                return json.loads(body)
        except (OSError, ValueError):
            pass
        return {"app": "", "active": False}

    def current(self):
        with self._lock:
            at, state = self._cache
            if time.monotonic() - at < self.ttl:
                return state
        state = self._current()
        with self._lock:
            self._cache = (time.monotonic(), state)
        return state

    def route(self, path):
        """-> (upstream base URL, upstream path, inject bearer)."""
        bare = path.split("?", 1)[0]
        if bare == "/mcp" or bare.startswith("/mcp/"):
            return self.trustant, path, True
        if self.current().get("active"):
            return self.vite, path, False
        if bare in ("", "/"):
            query = path[len(bare):]
            return self.trustant, "/applist.html" + query, False
        return self.trustant, path, False

    def rewrite_location(self, value):
        """Absolute redirects to either upstream come back to this proxy."""
        for up in (self.trustant, self.vite):
            if value == up or value.startswith(up + "/"):
                return self.local_origin() + value[len(up):]
        return value

    def rewrite_origin(self, value, upstream):
        """Origin/Referer of the proxy -> the upstream (CSRF origin checks)."""
        for local in (self.local_origin(), f"http://localhost:{self.port}"):
            if value == local or value.startswith(local + "/"):
                return upstream + value[len(local):]
        return value


def strip_cookie_domain(value):
    return "; ".join(p for p in value.split("; ") if not p.lower().startswith("domain="))


class ProxyHandler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"
    router = None  # set by serve()

    def log_message(self, fmt, *args):
        if os.environ.get("TRUSTANT_MCP_PROXY_DEBUG"):
            sys.stderr.write("[mcp.py] " + (fmt % args) + "\n")

    def _error(self, code, msg):
        body = (msg + "\n").encode()
        self.send_response(code)
        self.send_header("Content-Type", "text/plain; charset=utf-8")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def _proxy(self):
        r = self.router
        # DNS-rebinding guard: the token is injected without any check.
        if not r.allowed_host(self.headers.get("Host")):
            self._error(403, f"forbidden host; use http://127.0.0.1:{r.port}")
            return
        upstream, path, bearer = r.route(self.path)
        u = urllib.parse.urlsplit(upstream)
        headers = {}
        for k, v in self.headers.items():
            lk = k.lower()
            if lk in HOP_BY_HOP or lk == "content-length":
                continue
            if lk in ("origin", "referer"):
                v = r.rewrite_origin(v, upstream)
            headers[k] = v
        headers["Host"] = u.netloc
        headers["X-Forwarded-Host"] = self.headers.get("Host", "")
        if bearer:
            headers = {k: v for k, v in headers.items() if k.lower() != "authorization"}
            headers["Authorization"] = f"Bearer {r.token}"
        if "upgrade" in self.headers.get("Connection", "").lower() and self.headers.get("Upgrade"):
            self._tunnel(u, path, headers)
            return
        body = self._read_body()
        try:
            conn = upstream_connection(u.scheme, u.hostname, u.port, 3600)
            conn.request(self.command, path, body=body, headers=headers)
            resp = conn.getresponse()
        except OSError as e:
            self._error(502, f"Trustant is not answering at {upstream}: {e}")
            return
        try:
            self._relay_response(resp)
        finally:
            conn.close()

    def _read_body(self):
        if "chunked" in self.headers.get("Transfer-Encoding", "").lower():
            chunks = []
            while True:
                size = int(self.rfile.readline().split(b";")[0].strip() or b"0", 16)
                if size == 0:
                    while self.rfile.readline() not in (b"\r\n", b"\n", b""):
                        pass
                    break
                chunks.append(self.rfile.read(size))
                self.rfile.readline()
            return b"".join(chunks)
        length = int(self.headers.get("Content-Length") or 0)
        return self.rfile.read(length) if length else None

    def _relay_response(self, resp):
        r = self.router
        self.send_response_only(resp.status, resp.reason)
        length = None
        is_html = (resp.getheader("Content-Type") or "").lower().startswith("text/html")
        for k, v in resp.getheaders():
            lk = k.lower()
            if lk in HOP_BY_HOP or (lk == "cache-control" and is_html):
                continue
            if lk == "content-length":
                length = v
            elif lk == "location":
                v = r.rewrite_location(v)
            elif lk == "set-cookie":
                v = strip_cookie_domain(v)
            self.send_header(k, v)
        if is_html:
            # The same URL switches between the app list and the Vite app.
            self.send_header("Cache-Control", "no-store")
        bodyless = self.command == "HEAD" or resp.status in (204, 304) or 100 <= resp.status < 200
        chunked = length is None and not bodyless
        if chunked:
            self.send_header("Transfer-Encoding", "chunked")
        self.end_headers()
        if bodyless:
            return
        # Stream unbuffered: /mcp answers with server-sent events.
        while True:
            data = resp.read1(65536)
            if not data:
                break
            if chunked:
                self.wfile.write(b"%x\r\n%s\r\n" % (len(data), data))
            else:
                self.wfile.write(data)
            self.wfile.flush()
        if chunked:
            self.wfile.write(b"0\r\n\r\n")
            self.wfile.flush()

    def _tunnel(self, u, path, headers):
        """WebSocket (Vite HMR, terminal): forward the handshake, then relay bytes."""
        try:
            sock = socket.create_connection((u.hostname, u.port or (443 if u.scheme == "https" else 80)), timeout=10)
            if u.scheme == "https":
                sock = ssl.create_default_context().wrap_socket(sock, server_hostname=u.hostname)
        except OSError as e:
            self._error(502, f"upstream not answering: {e}")
            return
        sock.settimeout(None)
        headers["Connection"] = "Upgrade"
        headers["Upgrade"] = self.headers["Upgrade"]
        head = f"{self.command} {path} HTTP/1.1\r\n" + "".join(f"{k}: {v}\r\n" for k, v in headers.items()) + "\r\n"
        sock.sendall(head.encode("latin-1"))
        self.close_connection = True

        def upstream_to_client():
            try:
                while True:
                    data = sock.recv(65536)
                    if not data:
                        break
                    self.connection.sendall(data)
            except OSError:
                pass
            finally:
                try:
                    self.connection.shutdown(socket.SHUT_WR)
                except OSError:
                    pass

        t = threading.Thread(target=upstream_to_client, daemon=True)
        t.start()
        try:
            while True:
                data = self.rfile.read1(65536)
                if not data:
                    break
                sock.sendall(data)
        except OSError:
            pass
        finally:
            try:
                sock.shutdown(socket.SHUT_WR)
            except OSError:
                pass
        t.join()
        sock.close()

    do_GET = do_POST = do_PUT = do_DELETE = do_PATCH = do_HEAD = do_OPTIONS = _proxy


def serve(router):
    handler = type("Handler", (ProxyHandler,), {"router": router})
    httpd = ThreadingHTTPServer(("127.0.0.1", router.port), handler)
    httpd.daemon_threads = True
    return httpd


# --- A previous proxy on the same port ----------------------------------------

ADDR_IN_USE = {errno.EADDRINUSE, getattr(errno, "WSAEADDRINUSE", errno.EADDRINUSE)}


def pid_file():
    return os.path.join(support_dir(), "mcp.pid")


def read_pid_file():
    """(pid, port) of the proxy that last bound, or (None, None)."""
    try:
        with open(pid_file()) as f:
            d = json.load(f)
        return int(d["pid"]), int(d["port"])
    except (OSError, ValueError, KeyError, TypeError):
        return None, None


def write_pid_file(port):
    os.makedirs(support_dir(), exist_ok=True)
    with open(pid_file(), "w") as f:
        json.dump({"pid": os.getpid(), "port": port}, f)


def clear_pid_file():
    if read_pid_file()[0] == os.getpid():
        try:
            os.remove(pid_file())
        except OSError:
            pass


def process_command(pid):
    """Command line of pid ('' when gone). Windows only reports the image name."""
    if os.name == "nt":
        cmd = ["tasklist", "/FI", f"PID eq {pid}", "/FO", "CSV", "/NH"]
    else:
        cmd = ["ps", "-p", str(pid), "-o", "stat=", "-o", "command="]
    try:
        out = subprocess.run(cmd, capture_output=True, text=True, timeout=5).stdout.strip()
    except (OSError, subprocess.SubprocessError):
        return ""
    if os.name == "nt":
        return out if f'"{pid}"' in out else ""
    stat, _, command = out.partition(" ")
    return "" if not stat or stat.startswith("Z") else command.strip()  # a zombie has exited


def is_proxy(cmd):
    return "mcp.py" in cmd or (os.name == "nt" and "python" in cmd.lower())


def is_vscode(cmd):
    """VS Code's extension host, which listens for the ports a remote window forwards."""
    return any(s in cmd for s in ("Code Helper", "Visual Studio Code", "vscode", "Code.exe", "/code "))


def short_command(cmd, limit=100):
    return cmd if len(cmd) <= limit else cmd[:limit] + "…"


def port_holder(port):
    """(pid, command) listening on 127.0.0.1:port, via lsof; (None, '') if unknown."""
    if not shutil.which("lsof"):
        return None, ""
    try:
        out = subprocess.run(["lsof", "-nP", f"-iTCP:{port}", "-sTCP:LISTEN", "-t"],
                             capture_output=True, text=True, timeout=5).stdout.split()
    except (OSError, subprocess.SubprocessError):
        return None, ""
    if not out or not out[0].isdigit():
        return None, ""
    pid = int(out[0])
    return pid, process_command(pid)


def previous_proxy(port):
    """pid of an mcp.py proxy serving port: the pidfile, else the listening process."""
    pid, p = read_pid_file()
    if pid and p == port and pid != os.getpid() and is_proxy(process_command(pid)):
        return pid
    pid, cmd = port_holder(port)
    if pid and pid != os.getpid() and "mcp.py" in cmd:
        return pid
    return None


def terminate(pid, wait=20.0):
    """SIGTERM pid and wait for it to exit; True when it is gone."""
    try:
        os.kill(pid, signal.SIGTERM)
    except ProcessLookupError:
        return True
    except OSError as e:
        raise Fail(f"cannot stop the proxy (pid {pid}): {e}")
    deadline = time.monotonic() + wait
    while time.monotonic() < deadline:
        if not process_command(pid):
            return True
        time.sleep(0.1)
    return False


def bind(router, wait=20.0):
    """Listen on router.port, replacing a previous mcp.py proxy that holds it.

    Called before anything is changed, so a busy port leaves the token and
    the agent configs untouched."""
    port = router.port
    try:
        return serve(router)
    except OSError as e:
        if e.errno not in ADDR_IN_USE:
            raise Fail(f"cannot listen on 127.0.0.1:{port} ({e})")
    pid = previous_proxy(port)
    if not pid:
        holder, cmd = port_holder(port)
        if is_vscode(cmd):
            # A remote window (SSH/WSL/Lima) forwards the port; killing VS Code is not an option.
            raise Fail(f"127.0.0.1:{port} is held by a VS Code port forward (pid {holder}): in the remote "
                       f"window's Ports view stop forwarding {port}, or use --port")
        who = f" by pid {holder} ({short_command(cmd)})" if holder else ""
        raise Fail(f"127.0.0.1:{port} is already in use{who}; stop it or use --port")
    terminate(pid, wait)
    deadline = time.monotonic() + wait
    while True:
        try:
            httpd = serve(router)
        except OSError as e:
            if e.errno not in ADDR_IN_USE or time.monotonic() > deadline:
                raise Fail(f"the running proxy (pid {pid}) did not release 127.0.0.1:{port} ({e})")
            time.sleep(0.1)
            continue
        ok(f"replaced the running proxy (pid {pid})")
        return httpd


def _sigterm(signum, frame):
    raise KeyboardInterrupt


# --- Commands -----------------------------------------------------------------

def parse_args(argv):
    p = argparse.ArgumentParser(
        prog="util/mcp.py",
        description="Local Trustant MCP proxy: configures Claude Code, Claude Desktop and Codex "
                    f"against http://127.0.0.1:{DEFAULT_PORT}/mcp and serves it.")
    p.add_argument("command", nargs="?", default="start",
                   choices=["start", "stop", "remove", "refresh", "show"],
                   help="start (default): push the token, configure the agents, run the proxy "
                        "(replacing a running one); stop: stop the running proxy; "
                        "remove: un-configure the agents; refresh: rotate the token; show: print the state")
    t = p.add_argument_group("targets (start and remove need at least one)")
    t.add_argument("-c", "--claude-code", dest="claude", action="store_true", help="Claude Code (user scope)")
    t.add_argument("-d", "--claude-desktop", action="store_true", help="Claude Desktop (via mcp-remote)")
    t.add_argument("-x", "--codex", action="store_true", help="Codex (~/.codex/config.toml)")
    t.add_argument("-m", "--dotmcp", action="store_true", help=".mcp.json in the current directory")
    t.add_argument("--all", action="store_true", help="all of the above")
    p.add_argument("--url", default="", help="Trustant base URL (default: http://trustant.<vm-ip>.nip.io:8910)")
    p.add_argument("--token", default="", help="use and save this token instead of the stored/generated one")
    p.add_argument("--port", type=int, default=DEFAULT_PORT, help=f"local port (default {DEFAULT_PORT})")
    p.add_argument("--no-configure", action="store_true",
                   help="start: run the proxy only, no target needed and none touched")
    p.add_argument("--dry-run", action="store_true", help="print what would be done, change nothing")
    a = p.parse_args(argv)
    needs_target = a.command == "remove" or (a.command == "start" and not a.no_configure)
    if needs_target and not any(wanted_agents(a)):
        p.error("pick the targets: -c|--claude-code, -d|--claude-desktop, -x|--codex, -m|--dotmcp or --all")
    return a


def wanted_agents(a):
    """(claude, desktop, codex, dotmcp): only what was asked for, never auto-detected."""
    if a.all:
        return True, True, True, True
    return a.claude, a.claude_desktop, a.codex, a.dotmcp


def configure(a, mcp_url):
    claude, desktop, codex, dotmcp = wanted_agents(a)
    if claude:
        claude_add(mcp_url, a.dry_run)
    if desktop:
        desktop_add(mcp_url, a.dry_run)
    if codex:
        codex_add(mcp_url, a.dry_run)
    if dotmcp:
        dotmcp_add(mcp_url, a.dry_run)


def unconfigure(a):
    claude, desktop, codex, dotmcp = wanted_agents(a)
    for on, fn in ((claude, claude_remove), (desktop, desktop_remove), (codex, codex_remove),
                   (dotmcp, dotmcp_remove)):
        if on:
            try:
                fn(a.dry_run)
            except (OSError, ValueError) as e:
                warn(f"cleanup: {e}")


def wait_for_stop():
    """Block until Enter, Ctrl-C or SIGTERM (raised as KeyboardInterrupt)."""
    try:
        if sys.stdin and sys.stdin.isatty():
            input()
            return
    except EOFError:
        pass
    while True:  # no terminal: only a signal stops it
        time.sleep(1)


def main(argv):
    a = parse_args(argv)
    base = base_url(a.url)
    local = f"http://127.0.0.1:{a.port}"
    mcp_url = local + "/mcp"

    if a.command == "remove":
        unconfigure(a)
        return 0

    if a.command == "show":
        tok = read_token()
        print(f"Trustant:     {base}")
        print(f"MCP URL:      {mcp_url} (local proxy)")
        print(f"Token file:   {token_file()}")
        print(f"Fingerprint:  {fingerprint(tok) + ' (local)' if tok else '- (no local token: run start)'}")
        try:
            _, body = http_request("GET", base + "/api/v1/token", timeout=5)
            server = json.loads(body).get("fingerprint", "?")
        except (OSError, ValueError):
            server = f"not answering at {base}"
        print(f"Server:       {server}")
        pid = previous_proxy(a.port)
        print(f"Proxy:        {f'running (pid {pid})' if pid else 'not running'} on 127.0.0.1:{a.port}")
        if has_claude():
            st = run(["claude", "mcp", "get", NAME], False, quiet=True)
            print(f"Claude Code:  {'configured' if st == 0 else 'not configured'}")
        if os.path.exists(desktop_config()):
            try:
                with open(desktop_config()) as f:
                    on = NAME in json.load(f).get("mcpServers", {})
            except (OSError, ValueError):
                on = False
            print(f"Claude Desktop: {'configured' if on else 'not configured'}")
        if os.path.exists(codex_config()):
            with open(codex_config()) as f:
                on = f"[mcp_servers.{NAME}]" in f.read()
            print(f"Codex:        {'configured' if on else 'not configured'}")
        if os.path.exists(dotmcp_path()):
            try:
                with open(dotmcp_path()) as f:
                    on = NAME in json.load(f).get("mcpServers", {})
            except (OSError, ValueError):
                on = False
            print(f".mcp.json:    {'configured' if on else 'not configured'} ({dotmcp_path()})")
        return 0

    if a.command == "refresh":
        old = read_token()
        tok = a.token or new_token()
        if not valid_token(tok):
            raise Fail("token must be 32-256 characters of [A-Za-z0-9_-]")
        put_token(base, tok, old or tok, a.dry_run)
        save_token(tok, a.dry_run)
        ok("token rotated; agents need no change (they use the local proxy). "
           "Rerun util/mcp.py: it replaces the running proxy.")
        return 0

    if a.command == "stop":
        pid = previous_proxy(a.port)
        if not pid:
            ok(f"no proxy running on 127.0.0.1:{a.port}")
        elif a.dry_run:
            print(f"[dry-run] stop the proxy (pid {pid})")
        elif terminate(pid):
            ok(f"stopped the proxy (pid {pid})")
        else:
            raise Fail(f"the proxy (pid {pid}) is still running")
        return 0

    # start
    tok = a.token or read_token()
    if not tok:
        tok = new_token()
        ok(f"generated a new token in {token_file()}")
    if not valid_token(tok):
        raise Fail("token must be 32-256 characters of [A-Za-z0-9_-]")
    router = Router(base, tok, a.port)
    if a.dry_run:
        save_token(tok, True)
        put_token(base, tok, tok, True)
        if not a.no_configure:
            configure(a, mcp_url)
        print(f"[dry-run] serve {local}: /mcp -> {base}/mcp, / -> {router.vite} or {base}/applist.html")
        print("[dry-run] on Enter / Ctrl-C / stop: remove the configured targets")
        return 0
    # Bind first: a busy port must fail before the token or any agent changes.
    httpd = bind(router)
    write_pid_file(a.port)
    signal.signal(signal.SIGTERM, _sigterm)  # `stop` and a takeover clean up like Ctrl-C
    configured = False
    server = None
    try:
        save_token(tok, False)
        put_token(base, tok, tok, False)
        if not a.no_configure:
            configured = True  # a partial configure is cleaned up too
            configure(a, mcp_url)
        server = threading.Thread(target=httpd.serve_forever, daemon=True)
        server.start()
        ok(f"proxy on {local}")
        print(f"  MCP:  {mcp_url} -> {base}/mcp")
        print(f"  App:  {local}/  -> {router.vite} when an app is active, else the app list")
        what = "stop the proxy" + ("" if a.no_configure else " and remove the configuration")
        print(f"  Press Enter or Ctrl-C to {what}.", flush=True)
        try:
            wait_for_stop()
        except KeyboardInterrupt:
            print()
    except KeyboardInterrupt:
        print()
    finally:
        # A second Ctrl-C must not leave the configs half removed.
        signal.signal(signal.SIGINT, signal.SIG_IGN)
        signal.signal(signal.SIGTERM, signal.SIG_IGN)
        if server:
            httpd.shutdown()
        httpd.server_close()
        if configured:
            unconfigure(a)
        clear_pid_file()
        ok("proxy stopped")
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main(sys.argv[1:]))
    except Fail as e:
        print(f"\033[0;31m✗ {e}\033[0m", file=sys.stderr)
        sys.exit(1)
