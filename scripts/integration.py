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
MAVIS_HEADERS = {
    "X-Mavis-Session-Id": "mvs_test",
    "X-Mavis-Turn-Id": "turn_test",
    "X-Mavis-Turn-Phase": "test",
    "X-Mavis-Agent-Id": "worker",
    "X-Mavis-Timezone-Offset": "-18000",
}


class MiniMax(BaseHTTPRequestHandler):
    started = threading.Event()
    disconnected = threading.Event()
    hold_started = threading.Event()
    hold_release = threading.Event()
    lock = threading.Lock()
    calls: ClassVar[list[str]] = []

    def log_message(self, *args):
        pass

    def do_GET(self):
        url = urlsplit(self.path)
        if url.hostname != "minimax.invalid":
            self.send_error(403)
            return
        path = url.path
        with self.lock:
            self.calls.append(path)
        data = self.rfile.read(int(self.headers.get("Content-Length", 0)))
        if b"mavis-context" in data:
            assert all(self.headers.get(k) == v for k, v in MAVIS_HEADERS.items())
            assert not self.headers.get("X-Mavis-Unknown")
            assert self.headers.get("X-Api-Key") == "sk-xxx"
        elif path.endswith("/messages"):
            assert not self.headers.get("X-Mavis-Session-Id") and not self.headers.get("X-Mavis-Turn-Id")
        if path.endswith("/models"):
            if self.server.fallback:
                return self.reply({}, 503)
            models = {
                MODEL: {}, EXCLUSIVE: {},
                "Disabled-Model": {"enabled": False},
                "Nontext-Model": {"modalities": {"output": ["video"]}},
            }
            return self.reply({"providers": [{"providerId": "minimax", "config": {"models": models}}]})
        if path.endswith("/messages/count_tokens"):
            token = self.headers.get("Authorization")
            if token not in ("Bearer fake", "Bearer renewed"):
                return self.reply({}, 403)
            with self.lock:
                self.server.count_payloads.append(json.loads(data))
            if b"count-fail" in data:
                return self.reply({"error": {"message": "unavailable"}}, 500)
            return self.reply({"input_tokens": 199})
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
            if b"hold" in data:
                self.hold_started.set()
                self.hold_release.wait(8)
            if b"queued" in data:
                with self.lock:
                    self.server.queued_seen = True
            if b"flaky" in data:
                with self.lock:
                    self.server.flaky_calls += 1
                    attempt = self.server.flaky_calls
                if attempt == 1:
                    return self.reply({"error": {"message": "overloaded"}}, 503)
            if b"refresh" in data and token == "Bearer fake":
                return self.reply({"error": {"type": "authentication_error", "message": "expired"}}, 401)
            if b"quota-exhausted" in data:
                return self.reply({"base_resp": {"status_code": 2053}}, 429)
            if b"busy" in data:
                return self.reply({"error": {"type": "rate_limit_error", "message": "slow down"}}, 429)
            if b"invalid" in data:
                return self.reply({"error": {"message": "bad input"}}, 400)
            msg = {"model": json.loads(data)["model"], "role": "assistant", "id": "msg_test", "type": "message", "content": []}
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
        if path.endswith("/v1/api/user/info"):
            return self.reply(
                {
                    "statusInfo": {"code": 0},
                    "data": {"userInfo": {"realUserID": "uid_test", "subUserName": "demo"}},
                }
            )
        if path.endswith("/matrix/api/v1/user/get_user_extra_info"):
            return self.reply(
                {
                    "statusInfo": {"code": 0},
                    "data": {
                        "workspaces": [
                            {
                                "workspace_type": 0,
                                "workspace_id": 1001,
                                "has_token_plan": True,
                                "op_group_id": "grp_test",
                                "subscription_type": "mplan",
                                "token_plan_tier": "Pro",
                                "token_plan_combo_id": "pro",
                            }
                        ]
                    },
                }
            )
        if path.endswith("/matrix/api/v1/commerce/get_membership_info"):
            return self.reply(
                {
                    "statusInfo": {"code": 0},
                    "data": {
                        "has_token_plan": True,
                        "op_group_id": "grp_test",
                        "subscription_type": "mplan",
                        "token_plan_tier": "Pro",
                        "token_plan_combo_id": "pro",
                        "token_plan_expires_at": 2145000000000,
                        "op_credit_summary": {
                            "total_remaining_amount": 12,
                            "free_remaining_amount": 9,
                            "purchased_remaining_amount": 3,
                        },
                    },
                }
            )
        if path.endswith("/v1/api/openplatform/coding_plan/remains"):
            weekly_status = 2 if self.server.weekly_exhausted else 1
            weekly_pct = 0 if self.server.weekly_exhausted else 60
            return self.reply(
                {
                    "base_resp": {"status_code": 0},
                    "model_remains": [
                        {
                            "model_name": "general",
                            "current_interval_status": 1,
                            "current_interval_remaining_percent": 80,
                            "remains_time": 1800000,
                            "current_weekly_status": weekly_status,
                            "current_weekly_remaining_percent": weekly_pct,
                            "weekly_remains_time": 3600000,
                        }
                    ],
                }
            )
        if path.endswith("/backend/account/reset_card/list"):
            now_ms = int(time.time() * 1000)
            return self.reply(
                {
                    "base_resp": {"status_code": 0},
                    "data": {
                        "total": 3,
                        "cards": [
                            {
                                "card_id": "c_later",
                                "source_type": "ACTIVITY",
                                "out_biz_no": "later_biz",
                                "expire_time": now_ms + 7200_000,
                                "create_time": now_ms - 1000,
                            },
                            {
                                "card_id": "c_soon",
                                "source_type": "ACTIVITY",
                                "out_biz_no": "soon_biz",
                                "expire_time": now_ms + 3600_000,
                                "create_time": now_ms - 2000,
                            },
                            {
                                "card_id": "c_expired",
                                "source_type": "ACTIVITY",
                                "out_biz_no": "expired_biz",
                                "expire_time": now_ms - 60_000,
                                "create_time": now_ms - 90_000,
                            },
                        ],
                    },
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
        if self.path.endswith("/messages"):
            self.send_header("X-Session-Id", "upstream-session")
            if session := self.headers.get("X-Mavis-Session-Id"):
                self.send_header("X-Mavis-Session-Id", session)
            self.send_header("X-Future-Field", "first")
            self.send_header("X-Future-Field", "second")
            self.send_header("Authorization", "Bearer test")
            self.send_header("X-Api-Key", "test")
            self.send_header("Set-Cookie", "test=value")
            self.send_header("Connection", "X-Local-Test")
            self.send_header("X-Local-Test", "local")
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


def exercise(port, admin, key, log, proxy):
    fallback = proxy.fallback

    def request(path, body=None, expected=200, method=None):
        conn = http.client.HTTPConnection("127.0.0.1", port, timeout=10)
        headers = {
            "Authorization": "Bearer " + (admin if path.startswith("/v8/") else key),
            "Content-Type": "application/json",
        }
        if body and b"mavis-context" in body:
            headers.update(MAVIS_HEADERS)
            headers["X-Mavis-Unknown"] = "private"
        conn.request(method or ("POST" if body is not None else "GET"), path, body, headers)
        if body and b"cancel" in body:
            assert MiniMax.started.wait(5), "upstream did not receive request"
            conn.close()
            assert MiniMax.disconnected.wait(5), "upstream operation was not cancelled"
            return
        resp = conn.getresponse()
        if body and b"mavis-context" in body:
            assert resp.getheader("X-Session-Id") == "upstream-session", resp.getheaders()
            assert resp.getheader("X-Mavis-Session-Id") == "mvs_test"
            assert resp.getheader("X-Future-Field") == "first, second"
            for name in ("Authorization", "X-Api-Key", "Set-Cookie", "X-Local-Test"):
                assert not resp.getheader(name), name
        data = resp.read()
        conn.close()
        assert resp.status == expected, (path, resp.status, data[:300])
        return data

    def management(path, payload=None, expected=200, method=None):
        body = json.dumps(payload).encode() if payload is not None else None
        return json.loads(request("/v8/management/" + path, body, expected, method))

    def message_body(text, stream=False, extra=None):
        payload = {
            "model": MODEL,
            "stream": stream,
            "max_tokens": 5,
            "messages": [{"role": "user", "content": text}],
        }
        if extra:
            payload.update(extra)
        return json.dumps(payload).encode()

    def message(text, stream=False, status=200, suffix="", extra=None):
        return request("/v1/messages" + suffix, message_body(text, stream, extra), status)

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
    models = management("credentials/models?name=test.json")["models"]
    assert models and all(m["type"] == "minimax" for m in models), models
    if fallback:
        quota = management("plugins/cpa-minimax-oauth/quota?auth_index=" + files[0]["auth_index"])
        assert quota["subscription"]["plan"] == "M Plan Pro"
        assert all(g["displayName"] != "积分" for g in quota["groups"])
        assert all(m.get("unit") != "credits" for m in quota["summary"])
        assert any(m["key"] == "reset_cards" for m in quota["summary"])
        assert not any(path.endswith("/credit/details") for path in MiniMax.calls)
        assert "MiniMax-M3" in ids and EXCLUSIVE not in ids, ids
        assert "minimax catalog fallback region=cn status=503 reason=http_status" in log.read_text()
        assert json.loads(message("refresh"))["id"] == "msg_test"
        message("busy", True, 429)
        assert not management("credentials")["files"][0].get("cooldowns")
        saved = json.loads((log.parent / "auth/test.json").read_text())
        assert saved["access_token"] == "renewed" and saved["disable_cooling"] is True
        return
    assert not {"Disabled-Model", "Nontext-Model"} & ids, ids
    (plugin,) = management("plugins")["plugins"]
    assert plugin["id"] == "cpa-minimax-oauth" and plugin["effective_enabled"]
    assert plugin["metadata"]["name"] == "MiniMax OAuth"
    assert not plugin.get("management_routes")
    for name in ("minimax", "minimax-code", "minimax-code-global"):
        assert MODEL in json.dumps(management("routing/model-definitions/" + name))
    auth_index = files[0]["auth_index"]
    quota = management("plugins/cpa-minimax-oauth/quota?auth_index=" + auth_index)
    groups = {g["displayName"]: g for g in quota["groups"]}
    assert quota["subscription"]["plan"] == "M Plan Pro"
    assert "积分" not in groups
    balances = {m["key"]: m["value"] for m in quota["summary"] if m["key"].startswith("credits")}
    assert balances == {"credits_free": 9, "credits_paid": 3}, balances
    assert "重置卡" not in groups, groups
    assert any(m["key"] == "reset_cards" and m["value"] == 2 for m in quota["summary"])

    assert json.loads(message("hello", suffix="/count_tokens", extra={"system": "be brief"}))["input_tokens"] == 199
    assert any(p.endswith("/messages/count_tokens") for p in MiniMax.calls)
    first_count = proxy.count_payloads[0]
    assert first_count["stream"] is False and "max_tokens" not in first_count
    assert first_count["system"] == [{"type": "text", "text": "be brief"}]
    assert json.loads(message("count-fail", suffix="/count_tokens"))["input_tokens"] == 0

    for stream in (False, True):
        message("mavis-context", stream)
        request("/v1/chat/completions", message_body("mavis-context", stream))
        MiniMax.started.clear()
        MiniMax.disconnected.clear()
        message("cancel", stream)
        message("invalid", stream, 400)
        message("fallback-model", stream, 400)
    assert json.loads(message("hello"))["content"][0]["text"] == "ok"
    assert b"message_stop" in message("hello", True)
    assert json.loads(message("flaky"))["content"][0]["text"] == "ok"
    assert proxy.flaky_calls == 2
    assert json.loads(message("refresh"))["id"] == "msg_test"
    assert sum(p.endswith("/oauth2/token") for p in MiniMax.calls) == 1

    # max-concurrency: 1 — second request queues and cancels cleanly on disconnect.
    MiniMax.hold_started.clear()
    MiniMax.hold_release.clear()
    holder_out = {}

    def run_holder():
        holder_out["resp"] = json.loads(message("hold"))

    holder = threading.Thread(target=run_holder)
    holder.start()
    assert MiniMax.hold_started.wait(5), "hold request did not reach upstream"
    queued = http.client.HTTPConnection("127.0.0.1", port, timeout=10)
    queued.request(
        "POST",
        "/v1/messages",
        message_body("queued"),
        {"Authorization": "Bearer " + key, "Content-Type": "application/json"},
    )
    time.sleep(0.2)
    queued.close()
    time.sleep(0.8)
    MiniMax.hold_release.set()
    holder.join(timeout=8)
    assert holder_out["resp"]["content"][0]["text"] == "ok"
    assert not proxy.queued_seen, "queued request bypassed concurrency limit"

    # Exhausted weekly quota must still allow upstream credit use.
    proxy.weekly_exhausted = True
    management("plugins/cpa-minimax-oauth/quota?auth_index=" + auth_index)
    messages_before = sum(p.endswith("/messages") for p in MiniMax.calls)
    assert json.loads(message("hello"))["content"][0]["text"] == "ok"
    assert sum(p.endswith("/messages") for p in MiniMax.calls) == messages_before + 1
    proxy.weekly_exhausted = False
    assert json.loads(message("hello"))["content"][0]["text"] == "ok"

    message("busy", True, 429)
    assert json.loads(message("hello", extra={"model": EXCLUSIVE}))["model"] == EXCLUSIVE
    (cooldown,) = management("credentials")["files"][0]["cooldowns"]
    assert cooldown["scope"] == "model" and cooldown["model_key"] == MODEL, cooldown
    assert cooldown["reason"] == "transient_rate_limit" and 0 < cooldown["remaining_seconds"] <= 40
    message("quota-exhausted", status=429, extra={"model": EXCLUSIVE})
    cooldowns = management("credentials")["files"][0]["cooldowns"]
    assert {c["model_key"] for c in cooldowns if c["scope"] == "model"} == {MODEL, EXCLUSIVE}, cooldowns
    for _ in range(250):
        if "minimax checkin claimed=1 already=0 failed=0 points=25 attempt=1/4 done" in log.read_text():
            break
        time.sleep(0.1)
    else:
        raise AssertionError("missing check-in result")
    quota_after = management("plugins/cpa-minimax-oauth/quota?auth_index=" + auth_index)
    assert all(g["displayName"] != "自动签到" for g in quota_after["groups"])
    checkin = [m for m in quota_after["summary"] if m["key"].startswith("checkin_")]
    assert len(checkin) == 1 and checkin[0]["key"] == "checkin_points" and checkin[0]["value"] == 25


def main(binary, work, proxy):
    (work / "auth").mkdir()
    (work / "plugins").mkdir()
    build(work)
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        port = sock.getsockname()[1]
    admin, key = secrets.token_hex(20), secrets.token_hex(20)
    config = work / "config.yaml"
    credit_config = """      show-credit-bar: true
      show-credit-details: true
""" if proxy.fallback else "      show-credits: true\n"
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
  passthrough-headers: true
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
      max-concurrency: 1
{credit_config}""")
    (work / "auth/test.json").write_text(
        json.dumps(
            {
                "type": "minimax",
                **({"disable_cooling": True} if proxy.fallback else {}),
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
            exercise(port, admin, key, log, proxy)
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
            server.flaky_calls = 0
            server.queued_seen = False
            server.weekly_exhausted = False
            server.count_payloads = []
            main(Path(sys.argv[1]).resolve(), Path(tmp), server)
