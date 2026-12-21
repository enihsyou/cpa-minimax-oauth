"""Run an isolated CPA against a local HTTP proxy that emulates MiniMax."""

import http.client
import json
import re
import secrets
import socket
import subprocess
import sys
import tempfile
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from typing import ClassVar
from urllib.parse import urlsplit

ROOT = Path(__file__).resolve().parents[1]
MODEL = "MiniMax-M4"
EXCLUSIVE = "Catalog-Only"


class MiniMax(BaseHTTPRequestHandler):
    started = threading.Event()
    disconnected = threading.Event()
    calls: ClassVar[list[str]] = []

    def log_message(self, *args):
        pass

    def do_GET(self):
        url = urlsplit(self.path)
        if url.hostname != "minimax.invalid":
            self.send_error(403)
            return
        path = url.path
        self.calls.append(path)
        data = self.rfile.read(int(self.headers.get("Content-Length", 0)))
        if path.endswith("/models"):
            if self.server.fallback:
                return self.reply({}, 503)
            models = {
                MODEL: {}, EXCLUSIVE: {},
                "Disabled-Model": {"enabled": False},
                "Nontext-Model": {"modalities": {"output": ["video"]}},
            }
            return self.reply({"providers": [{"providerId": "minimax", "config": {"models": models}}]})
        if path.endswith("/messages"):
            token = self.headers.get("Authorization")
            if token not in ("Bearer fake", "Bearer renewed"):
                return self.reply({}, 403)
            if b"cancel" in data:
                self.started.set()
                self.connection.settimeout(8)
                if not self.connection.recv(1):
                    self.disconnected.set()
                return
            if b"refresh" in data and token == "Bearer fake":
                return self.reply({"error": {"type": "authentication_error", "message": "expired"}}, 401)
            if b"busy" in data:
                return self.reply({"error": {"type": "rate_limit_error", "message": "slow down"}}, 429)
            if b"invalid" in data:
                return self.reply({"error": {"message": "bad input"}}, 400)
            msg = {"model": MODEL, "role": "assistant", "id": "msg_test", "type": "message", "content": []}
            if b"fallback-model" in data:
                msg["model"] = "Unexpected-Model"
            if json.loads(data).get("stream"):
                start = json.dumps({"type": "message_start", "message": msg})
                return self.reply(
                    f"event: message_start\ndata: {start}\n\n"
                    'event: message_stop\ndata: {"type":"message_stop"}\n\n'
                )
            msg.update(
                content=[{"type": "text", "text": "ok"}],
                stop_reason="end_turn",
                usage={"input_tokens": 1, "output_tokens": 1},
            )
            return self.reply(msg)
        if path.endswith("/oauth2/token"):
            return self.reply({"access_token": "renewed", "refresh_token": "rotated", "expires_in": 3600})
        if path.endswith("/claim"):
            return self.reply({"data": {"claim_result": 1, "points": 25}})
        if path.endswith("/details"):
            return self.reply(
                {
                    "total_count": 1,
                    "details": [
                        {
                            "remaining_amount": "12",
                            "granted_amount": "20",
                            "consumed_amount": "8",
                            "expire_at_ms": 2145000000000,
                        }
                    ],
                }
            )
        self.reply({})

    do_POST = do_GET

    def reply(self, data, code=200):
        stream = isinstance(data, str)
        body = (data if stream else json.dumps(data)).encode()
        self.send_response(code)
        self.send_header("Content-Type", "text/event-stream" if stream else "application/json")
        self.send_header("Content-Length", str(len(body)))
        if code == 429:
            self.send_header("Retry-After", "40")
        self.end_headers()
        self.wfile.write(body)


def build(work):
    # Only test builds use HTTP and a reserved domain. Without CPA's proxy they fail.
    replacements = {}
    for name in ("upstream.go", "subscription.go"):
        src = ROOT / "cmd" / "cpa-minimax-oauth" / name
        dst = work / name
        dst.write_text(re.sub(r"https://[a-zA-Z0-9.-]+", "http://minimax.invalid", src.read_text()))
        replacements[str(src)] = str(dst)
    overlay = work / "overlay.json"
    overlay.write_text(json.dumps({"Replace": replacements}))
    suffix = "dylib" if sys.platform == "darwin" else "so"
    lib = work / "plugins" / f"cpa-minimax-oauth.{suffix}"
    subprocess.run(
        ["go", "build", "-overlay", overlay, "-buildmode=c-shared", "-o", lib, "./cmd/cpa-minimax-oauth"], cwd=ROOT, check=True
    )


def exercise(port, admin, key, log, fallback):
    def request(path, body=None, expected=200):
        conn = http.client.HTTPConnection("127.0.0.1", port, timeout=10)
        headers = {
            "Authorization": "Bearer " + (admin if path.startswith("/v8/") else key),
            "Content-Type": "application/json",
        }
        conn.request("POST" if body else "GET", path, body, headers)
        if body and b"cancel" in body:
            assert MiniMax.started.wait(5), "upstream did not receive request"
            conn.close()
            assert MiniMax.disconnected.wait(5), "upstream operation was not cancelled"
            return
        resp = conn.getresponse()
        data = resp.read()
        conn.close()
        assert resp.status == expected, (path, resp.status, data[:300])
        return data

    def management(path):
        return json.loads(request("/v8/management/" + path))

    for _ in range(100):
        try:
            files = management("credentials")["files"]
            ids = {m["id"] for m in json.loads(request("/v1/models"))["data"]}
            if files and MODEL in ids and (fallback or EXCLUSIVE in ids):
                break
        except ConnectionRefusedError:
            pass
        time.sleep(0.1)
    else:
        raise RuntimeError("CPA credentials or models not ready")
    assert any(p.endswith("/models") for p in MiniMax.calls)
    if fallback:
        assert "MiniMax-M3" in ids and EXCLUSIVE not in ids, ids
        return
    assert not {"Disabled-Model", "Nontext-Model"} & ids, ids
    (plugin,) = management("plugins")["plugins"]
    assert plugin["id"] == "cpa-minimax-oauth" and plugin["effective_enabled"]
    assert plugin["metadata"]["name"] == "MiniMax OAuth"
    assert not plugin.get("management_routes")
    for name in ("minimax", "minimax-code", "minimax-code-global"):
        assert MODEL in json.dumps(management("routing/model-definitions/" + name))
    quota = management("plugins/cpa-minimax-oauth/quota?auth_index=" + files[0]["auth_index"])
    bucket = quota["groups"][0]["buckets"][0]
    assert bucket["remainingFraction"] == 0.6 and "12 积分" in bucket["description"]

    def message(text, stream=False, status=200, suffix=""):
        body = json.dumps(
            {
                "model": MODEL,
                "stream": stream,
                "max_tokens": 5,
                "messages": [{"role": "user", "content": text}],
            }
        ).encode()
        return request("/v1/messages" + suffix, body, status)

    assert json.loads(message("hello", suffix="/count_tokens"))["input_tokens"] == 5
    assert not any(p.endswith("/count_tokens") for p in MiniMax.calls)
    for stream in (False, True):
        MiniMax.started.clear()
        MiniMax.disconnected.clear()
        message("cancel", stream)
        message("invalid", stream, 400)
        message("fallback-model", stream, 400)
    assert json.loads(message("hello"))["content"][0]["text"] == "ok"
    assert b"message_stop" in message("hello", True)
    assert json.loads(message("refresh"))["id"] == "msg_test"
    assert sum(p.endswith("/oauth2/token") for p in MiniMax.calls) == 1
    message("busy", True, 429)
    for _ in range(250):
        if "minimax checkin claimed=1 already=0 failed=0 points=25 attempt=1/4 done" in log.read_text():
            return
        time.sleep(0.1)
    raise AssertionError("missing check-in result")


def main(binary, work, proxy):
    (work / "auth").mkdir()
    (work / "plugins").mkdir()
    build(work)
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        port = sock.getsockname()[1]
    admin, key = secrets.token_hex(20), secrets.token_hex(20)
    config = work / "config.yaml"
    config.write_text(f"""config-version: 8
server:
  host: "127.0.0.1"
  port: {port}
management:
  secret-key: "{admin}"
  disable-control-panel: true
access:
  api-keys: ["{key}"]
requests:
  proxy-url: "http://127.0.0.1:{proxy.server_port}"
oauth:
  auth-dir: "{work}/auth"
plugins:
  enabled: true
  dir: "{work}/plugins"
  configs:
    cpa-minimax-oauth:
      enabled: true
      auto-checkin: true
      checkin-time: "00:00"
""")
    (work / "auth/test.json").write_text(
        json.dumps(
            {
                "type": "minimax",
                "access_token": "fake",
                "refresh_token": "fake",
                "expires_at": int(time.time()) + 7200,
            }
        )
    )
    log = work / "cpa.log"
    threading.Thread(target=proxy.serve_forever, daemon=True).start()
    with log.open("w") as output:
        proc = subprocess.Popen(
            [binary, "-local-model", "-config", config],
            cwd=work,
            env={"HOME": str(work), "TMPDIR": str(work), "PATH": "/usr/bin:/bin"},
            stdout=output,
            stderr=subprocess.STDOUT,
        )
        try:
            exercise(port, admin, key, log, proxy.fallback)
        except Exception:
            print(MiniMax.calls, log.read_text()[-1800:])
            raise
        finally:
            proc.terminate()
            proc.wait(timeout=10)
            proxy.shutdown()
    print("CPA integration passed")


if __name__ == "__main__":
    if not __debug__ or len(sys.argv) != 2:
        sys.exit("Usage: python3 scripts/integration.py /path/to/cli-proxy-api")
    (ROOT / "dist").mkdir(exist_ok=True)
    for fallback in (True, False):
        MiniMax.calls.clear()
        with (
            tempfile.TemporaryDirectory(prefix=".integration-", dir=ROOT / "dist") as tmp,
            ThreadingHTTPServer(("127.0.0.1", 0), MiniMax) as server,
        ):
            server.fallback = fallback
            main(Path(sys.argv[1]).resolve(), Path(tmp), server)
