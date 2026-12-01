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

"""Tests for util/mcp.py. Run: python3 -m unittest util/mcp_test.py"""

import http.client
import json
import os
import socket
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import mcp  # noqa: E402

BASE = "http://trustant.10.0.0.5.nip.io:8910"
TOKEN = "t" * 40


def free_port():
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


class RouterTest(unittest.TestCase):
    def router(self, active):
        return mcp.Router(BASE, TOKEN, 8912, current=lambda: {"app": "a", "active": active})

    def test_vite_base(self):
        self.assertEqual(mcp.vite_base(BASE), "http://vite.10.0.0.5.nip.io:8910")
        with self.assertRaises(mcp.Fail):
            mcp.vite_base("http://example.com")

    def test_base_url_strips_mcp(self):
        self.assertEqual(mcp.base_url("http://trustant.x.nip.io:8910/mcp/"), "http://trustant.x.nip.io:8910")

    def test_mcp_always_to_trustant_with_bearer(self):
        for active in (True, False):
            self.assertEqual(self.router(active).route("/mcp"), (BASE, "/mcp", True))

    def test_active_app_goes_to_vite(self):
        r = self.router(True)
        self.assertEqual(r.route("/"), ("http://vite.10.0.0.5.nip.io:8910", "/", False))
        self.assertEqual(r.route("/api/x?y=1")[0], "http://vite.10.0.0.5.nip.io:8910")

    def test_no_app_goes_to_app_list(self):
        r = self.router(False)
        self.assertEqual(r.route("/"), (BASE, "/applist.html", False))
        self.assertEqual(r.route("/?a=1"), (BASE, "/applist.html?a=1", False))
        self.assertEqual(r.route("/api/repo"), (BASE, "/api/repo", False))

    def test_host_guard(self):
        r = self.router(False)
        self.assertTrue(r.allowed_host("127.0.0.1:8912"))
        self.assertTrue(r.allowed_host("LOCALHOST:8912"))
        for bad in ("evil.com", "127.0.0.1", "127.0.0.1:80", "", None):
            self.assertFalse(r.allowed_host(bad), bad)

    def test_location_and_origin_rewrite(self):
        r = self.router(False)
        self.assertEqual(r.rewrite_location(BASE + "/app.html?a=1"), "http://127.0.0.1:8912/app.html?a=1")
        self.assertEqual(r.rewrite_location("http://vite.10.0.0.5.nip.io:8910/x"), "http://127.0.0.1:8912/x")
        self.assertEqual(r.rewrite_location("https://github.com/login"), "https://github.com/login")
        self.assertEqual(r.rewrite_origin("http://127.0.0.1:8912", BASE), BASE)
        self.assertEqual(r.rewrite_origin("http://localhost:8912/applist.html", BASE), BASE + "/applist.html")

    def test_cookie_domain_stripped(self):
        self.assertEqual(mcp.strip_cookie_domain("s=1; Domain=trustant.x; Path=/; HttpOnly"), "s=1; Path=/; HttpOnly")

    def test_token_validation(self):
        self.assertTrue(mcp.valid_token(mcp.new_token()))
        self.assertFalse(mcp.valid_token("short"))
        self.assertFalse(mcp.valid_token("x" * 40 + " "))


class CodexConfigTest(unittest.TestCase):
    def test_strip_and_add_is_idempotent(self):
        with tempfile.TemporaryDirectory() as d:
            os.environ["CODEX_HOME"] = d
            try:
                path = mcp.codex_config()
                with open(path, "w") as f:
                    f.write('model = "x"\n\n[mcp_servers.trustant]\nurl = "old"\nhttp_headers = { A = "b" }\n'
                            '\n[mcp_servers.other]\nurl = "keep"\n')
                mcp.codex_add("http://127.0.0.1:8912/mcp", False)
                mcp.codex_add("http://127.0.0.1:8912/mcp", False)
                with open(path) as f:
                    text = f.read()
                self.assertEqual(text.count("[mcp_servers.trustant]"), 1)
                self.assertNotIn("old", text)
                self.assertNotIn("Bearer", text)
                self.assertIn('[mcp_servers.other]\nurl = "keep"', text)
                self.assertIn('model = "x"', text)
                mcp.codex_remove(False)
                with open(path) as f:
                    self.assertNotIn("trustant", f.read())
            finally:
                del os.environ["CODEX_HOME"]


class Upstream(BaseHTTPRequestHandler):
    """Fake Trustant + Vite: echoes what it received."""
    protocol_version = "HTTP/1.1"
    name = "?"

    def log_message(self, *a):
        pass

    def do_GET(self):
        if self.path == "/redirect":
            self.send_response(302)
            self.send_header("Location", self.server.base + "/app.html")
            self.send_header("Content-Length", "0")
            self.end_headers()
            return
        if self.path == "/sse":
            self.send_response(200)
            self.send_header("Content-Type", "text/event-stream")
            self.end_headers()  # no length: close-delimited stream
            self.wfile.write(b"data: one\n\ndata: two\n\n")
            self.close_connection = True
            return
        self.reply()

    def do_POST(self):
        self.reply(self.rfile.read(int(self.headers.get("Content-Length") or 0)).decode())

    def reply(self, body=""):
        data = json.dumps({"server": self.server.name, "path": self.path, "host": self.headers.get("Host"),
                           "auth": self.headers.get("Authorization"), "body": body}).encode()
        self.send_response(200)
        self.send_header("Content-Type", "text/html")
        self.send_header("Cache-Control", "max-age=600")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)


class ProxyEndToEndTest(unittest.TestCase):
    def setUp(self):
        self.servers = []
        self.trustant = self.upstream("trustant")
        self.vite = self.upstream("vite")
        self.state = {"app": "", "active": False}
        self.port = free_port()
        router = mcp.Router(self.trustant, TOKEN, self.port, current=lambda: self.state, ttl=0, vite=self.vite)
        self.proxy = mcp.serve(router)
        threading.Thread(target=self.proxy.serve_forever, daemon=True).start()

    def tearDown(self):
        self.proxy.shutdown()
        self.proxy.server_close()
        for s in self.servers:
            s.shutdown()
            s.server_close()

    def upstream(self, name):
        s = ThreadingHTTPServer(("127.0.0.1", 0), Upstream)
        s.daemon_threads = True
        s.name = name
        s.base = f"http://127.0.0.1:{s.server_address[1]}"
        threading.Thread(target=s.serve_forever, daemon=True).start()
        self.servers.append(s)
        return s.base

    def request(self, method, path, body=None, host=None, headers=None):
        c = http.client.HTTPConnection("127.0.0.1", self.port, timeout=5)
        h = dict(headers or {})
        if host is not None:
            c.putrequest(method, path, skip_host=True)
            c.putheader("Host", host)
            for k, v in h.items():
                c.putheader(k, v)
            c.endheaders()
        else:
            c.request(method, path, body=body, headers=h)
        r = c.getresponse()
        data = r.read().decode()
        c.close()
        return r, data

    def test_mcp_gets_bearer(self):
        r, data = self.request("POST", "/mcp", body='{"x":1}', headers={"Authorization": "Bearer forged"})
        got = json.loads(data)
        self.assertEqual((got["server"], got["auth"], got["body"]), ("trustant", f"Bearer {TOKEN}", '{"x":1}'))

    def test_no_bearer_outside_mcp(self):
        _, data = self.request("GET", "/api/repo")
        self.assertIsNone(json.loads(data)["auth"])

    def test_switches_between_app_list_and_vite(self):
        r, data = self.request("GET", "/")
        got = json.loads(data)
        self.assertEqual((got["server"], got["path"]), ("trustant", "/applist.html"))
        self.assertEqual(r.getheader("Cache-Control"), "no-store")
        self.state = {"app": "a", "active": True}
        _, data = self.request("GET", "/")
        got = json.loads(data)
        self.assertEqual((got["server"], got["path"]), ("vite", "/"))
        self.assertEqual(got["host"], self.vite[len("http://"):])

    def test_redirect_rewritten(self):
        r, _ = self.request("GET", "/redirect")
        self.assertEqual(r.getheader("Location"), f"http://127.0.0.1:{self.port}/app.html")

    def test_streams_close_delimited_response(self):
        r, data = self.request("GET", "/sse")
        self.assertEqual(data, "data: one\n\ndata: two\n\n")

    def test_websocket_tunnel(self):
        # Raw upstream: answers the upgrade with 101, then echoes bytes.
        srv = socket.socket()
        srv.bind(("127.0.0.1", 0))
        srv.listen(1)
        seen = {}

        def serve_one():
            conn, _ = srv.accept()
            buf = b""
            while b"\r\n\r\n" not in buf:
                buf += conn.recv(4096)
            seen["head"] = buf.decode()
            conn.sendall(b"HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
            data = conn.recv(4096)
            conn.sendall(b"echo:" + data)
            conn.close()

        threading.Thread(target=serve_one, daemon=True).start()
        self.proxy.RequestHandlerClass.router.vite = "http://127.0.0.1:%d" % srv.getsockname()[1]
        self.state = {"app": "a", "active": True}
        c = socket.create_connection(("127.0.0.1", self.port), timeout=5)
        c.sendall(("GET /hmr HTTP/1.1\r\nHost: 127.0.0.1:%d\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n" % self.port).encode())
        buf = b""
        while b"\r\n\r\n" not in buf:
            buf += c.recv(4096)
        self.assertTrue(buf.startswith(b"HTTP/1.1 101"), buf)
        c.sendall(b"ping")
        rest = buf.split(b"\r\n\r\n", 1)[1]
        while len(rest) < len(b"echo:ping"):
            rest += c.recv(4096)
        self.assertEqual(rest, b"echo:ping")
        self.assertIn("GET /hmr HTTP/1.1", seen["head"])
        self.assertIn("Upgrade: websocket", seen["head"])
        c.close()
        srv.close()

    def test_foreign_host_refused(self):
        r, _ = self.request("GET", "/mcp", host="evil.example.com")
        self.assertEqual(r.status, 403)


# A stand-in for an earlier proxy: a process whose command line says mcp.py.
OLD_PROXY = """import socket, sys, time
s = socket.socket(); s.bind(("127.0.0.1", int(sys.argv[1]))); s.listen()
time.sleep(60)
"""


class PortTakeoverTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.orig_support = mcp.support_dir
        mcp.support_dir = lambda: self.tmp.name
        self.port = free_port()
        self.router = mcp.Router(BASE, TOKEN, self.port, current=lambda: {}, vite="http://x")
        self.child = None

    def tearDown(self):
        mcp.support_dir = self.orig_support
        if self.child and self.child.poll() is None:
            self.child.kill()
            self.child.wait()
        self.tmp.cleanup()

    def start_old_proxy(self):
        script = os.path.join(self.tmp.name, "mcp.py")
        with open(script, "w") as f:
            f.write(OLD_PROXY)
        self.child = subprocess.Popen([sys.executable, script, str(self.port)])
        for _ in range(100):
            try:
                socket.create_connection(("127.0.0.1", self.port), timeout=0.2).close()
                return
            except OSError:
                time.sleep(0.05)
        self.fail("old proxy did not listen")

    def test_replaces_previous_proxy_from_pidfile(self):
        self.start_old_proxy()
        with open(mcp.pid_file(), "w") as f:
            json.dump({"pid": self.child.pid, "port": self.port}, f)
        self.assertEqual(mcp.previous_proxy(self.port), self.child.pid)
        httpd = mcp.bind(self.router)
        try:
            self.assertIsNotNone(self.child.poll())  # terminated
            self.assertEqual(httpd.server_address[1], self.port)
        finally:
            httpd.server_close()

    def test_stop_command(self):
        self.start_old_proxy()
        with open(mcp.pid_file(), "w") as f:
            json.dump({"pid": self.child.pid, "port": self.port}, f)
        self.assertEqual(mcp.main(["stop", "--port", str(self.port), "--url", BASE]), 0)
        self.assertIsNotNone(self.child.poll())

    def test_foreign_holder_changes_nothing(self):
        holder = socket.socket()
        holder.bind(("127.0.0.1", self.port))
        holder.listen()
        calls = []
        saved = {n: getattr(mcp, n) for n in ("save_token", "put_token", "configure")}
        for n in saved:
            setattr(mcp, n, lambda *a, n=n: calls.append(n))
        try:
            with self.assertRaises(mcp.Fail) as cm:
                mcp.main(["--all", "--url", BASE, "--port", str(self.port), "--token", TOKEN])
            self.assertIn("already in use", str(cm.exception))
            self.assertEqual(calls, [])
        finally:
            for n, fn in saved.items():
                setattr(mcp, n, fn)
            holder.close()

    def test_vscode_holder_and_short_command(self):
        self.assertTrue(mcp.is_vscode("/Applications/Visual Studio Code.app/Contents/Frameworks/"
                                      "Code Helper (Plugin).app/Contents/MacOS/Code Helper (Plugin) --type=utility"))
        self.assertFalse(mcp.is_vscode("python3 ./util/mcp.py"))
        self.assertEqual(mcp.short_command("x" * 150), "x" * 100 + "…")
        self.assertEqual(mcp.short_command("nc -l 8912"), "nc -l 8912")

    def test_pid_file_cleared_only_by_owner(self):
        mcp.write_pid_file(self.port)
        self.assertEqual(mcp.read_pid_file(), (os.getpid(), self.port))
        mcp.clear_pid_file()
        self.assertEqual(mcp.read_pid_file(), (None, None))
        with open(mcp.pid_file(), "w") as f:
            json.dump({"pid": 1, "port": self.port}, f)
        mcp.clear_pid_file()
        self.assertEqual(mcp.read_pid_file(), (1, self.port))


class TargetsTest(unittest.TestCase):
    def parse(self, *argv):
        with open(os.devnull, "w") as null:
            err, sys.stderr = sys.stderr, null
            try:
                return mcp.parse_args(list(argv))
            finally:
                sys.stderr = err

    def test_start_and_remove_need_a_target(self):
        for argv in ([], ["start"], ["remove"]):
            with self.assertRaises(SystemExit) as cm:
                self.parse(*argv)
            self.assertEqual(cm.exception.code, 2)
        for argv in (["--no-configure"], ["show"], ["stop"], ["refresh"]):
            self.parse(*argv)

    def test_flags(self):
        self.assertEqual(mcp.wanted_agents(self.parse("--all")), (True, True, True, True))
        self.assertEqual(mcp.wanted_agents(self.parse("-c")), (True, False, False, False))
        self.assertEqual(mcp.wanted_agents(self.parse("-d", "-x")), (False, True, True, False))
        self.assertEqual(mcp.wanted_agents(self.parse("remove", "--dotmcp")), (False, False, False, True))
        self.assertEqual(mcp.wanted_agents(self.parse("--claude-code", "-m")), (True, False, False, True))


class DotMcpTest(unittest.TestCase):
    URL = "http://127.0.0.1:8912/mcp"

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.cwd = os.getcwd()
        os.chdir(self.tmp.name)

    def tearDown(self):
        os.chdir(self.cwd)
        self.tmp.cleanup()

    def load(self):
        with open(".mcp.json") as f:
            return json.load(f)

    def test_add_remove_alone_deletes_file(self):
        mcp.dotmcp_add(self.URL, False)
        mcp.dotmcp_add(self.URL, False)  # idempotent
        self.assertEqual(self.load(), {"mcpServers": {"trustant": {"type": "http", "url": self.URL}}})
        self.assertNotIn(TOKEN[:8], json.dumps(self.load()))
        mcp.dotmcp_remove(False)
        self.assertFalse(os.path.exists(".mcp.json"))

    def test_other_servers_kept(self):
        with open(".mcp.json", "w") as f:
            json.dump({"mcpServers": {"other": {"command": "x"}}}, f)
        mcp.dotmcp_add(self.URL, False)
        self.assertEqual(set(self.load()["mcpServers"]), {"other", "trustant"})
        mcp.dotmcp_remove(False)
        self.assertEqual(self.load(), {"mcpServers": {"other": {"command": "x"}}})


class OK(BaseHTTPRequestHandler):
    def _ok(self):
        self.rfile.read(int(self.headers.get("Content-Length") or 0))
        body = b'{"fingerprint": "x", "app": "", "active": false}'
        self.send_response(200)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    do_GET = do_PUT = _ok

    def log_message(self, *a):
        pass


class LifecycleTest(unittest.TestCase):
    """start -m writes .mcp.json; stop (SIGTERM) removes it, like Enter or Ctrl-C."""

    def test_stop_removes_configuration(self):
        up = ThreadingHTTPServer(("127.0.0.1", 0), OK)
        threading.Thread(target=up.serve_forever, daemon=True).start()
        tmp = tempfile.TemporaryDirectory()
        port = free_port()
        env = dict(os.environ, XDG_CONFIG_HOME=tmp.name)
        url = f"http://trustant.127.0.0.1.nip.io:{up.server_address[1]}"
        script = os.path.join(os.path.dirname(os.path.abspath(__file__)), "mcp.py")
        proc = subprocess.Popen([sys.executable, script, "-m", "--url", url, "--port", str(port)],
                                cwd=tmp.name, env=env, stdin=subprocess.PIPE,
                                stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
        try:
            dotmcp = os.path.join(tmp.name, ".mcp.json")
            for _ in range(100):
                if os.path.exists(dotmcp):
                    break
                time.sleep(0.05)
            with open(dotmcp) as f:
                self.assertIn("trustant", json.load(f)["mcpServers"])
            proc.terminate()
            out, _ = proc.communicate(timeout=10)
            self.assertEqual(proc.returncode, 0, out)
            self.assertFalse(os.path.exists(dotmcp), out)
            self.assertIn("proxy stopped", out)
        finally:
            if proc.poll() is None:
                proc.kill()
            up.shutdown()
            up.server_close()
            tmp.cleanup()


if __name__ == "__main__":
    unittest.main()
