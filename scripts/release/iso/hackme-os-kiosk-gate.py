#!/usr/bin/env python3
"""Local boot gate: splash wait, ZK phrase, then the dashboard."""
from __future__ import annotations

import html
import hmac
import json
import os
import urllib.error
import urllib.request
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from urllib.parse import parse_qs, urlparse

RUN = Path("/run/hackme-os")
ZK = RUN / "zk-wallet.json"
ACK = RUN / "zk-ack"
INIT_DONE = RUN / "init-done"
TOKEN = RUN / "gate.token"
DASH = "http://127.0.0.1:8080/"
DATA_DIR = Path(os.environ.get("HACKME_DATA_DIR") or "/var/lib/hackme/node")
BOOT_FILE = DATA_DIR / "desktop_bootstrap.secret"


def dashboard_url() -> str:
    try:
        boot = BOOT_FILE.read_text(encoding="utf-8").strip()
    except OSError:
        boot = ""
    if boot and all(c in "0123456789abcdefABCDEF" for c in boot) and len(boot) >= 32:
        return DASH + "#hm_boot=" + boot
    return DASH


def node_ready() -> bool:
    try:
        with urllib.request.urlopen("http://127.0.0.1:8080/", timeout=1) as resp:
            return 200 <= resp.status < 500
    except (urllib.error.URLError, TimeoutError, OSError):
        return False


def gate_token() -> str:
    try:
        return TOKEN.read_text(encoding="utf-8").strip()
    except OSError:
        return ""


def request_token(handler: BaseHTTPRequestHandler) -> str:
    query = parse_qs(urlparse(handler.path).query)
    if query.get("k"):
        return str(query["k"][0])
    cookie = handler.headers.get("Cookie") or ""
    for part in cookie.split(";"):
        name, _, value = part.strip().partition("=")
        if name == "hackme_gate":
            return value
    return ""


def authorized(handler: BaseHTTPRequestHandler) -> bool:
    expected = gate_token()
    got = request_token(handler)
    if not expected or not got:
        return False
    return hmac.compare_digest(expected, got)


def zk_payload() -> tuple[str, str]:
    if not ZK.is_file():
        return "", ""
    try:
        data = json.loads(ZK.read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError):
        return "", ""
    return str(data.get("wallet") or ""), str(data.get("recovery_phrase") or "")


def page(title: str, body: str) -> bytes:
    return f"""<!doctype html>
<html lang="en"><head>
<meta charset="utf-8"/>
<meta name="viewport" content="width=device-width, initial-scale=1"/>
<title>{html.escape(title)}</title>
<style>
html,body{{margin:0;height:100%;background:#030306;color:#d5dee6;font-family:"JetBrains Mono",ui-monospace,monospace}}
.wrap{{min-height:100%;display:flex;align-items:center;justify-content:center;padding:28px;
background:radial-gradient(ellipse at 50% 42%,rgba(0,209,255,.10),transparent 46%),#030306}}
.card{{width:min(860px,94vw);border:1px solid rgba(0,209,255,.32);background:linear-gradient(145deg,rgba(16,22,34,.96),rgba(8,12,18,.98));
padding:32px 36px;box-shadow:0 0 48px rgba(0,209,255,.14)}}
h1{{margin:0 0 8px;color:#00d1ff;letter-spacing:.18em;font-size:22px}}
p{{color:#9aa8b5;line-height:1.55}}
.warn{{color:#ffb020}}
.wallet{{color:#39ff14;font-size:20px;margin:14px 0 18px;word-break:break-all}}
ol{{list-style:none;padding:0;display:grid;grid-template-columns:repeat(3,1fr);gap:8px}}
li{{border:1px solid rgba(255,255,255,.08);padding:8px 10px}}
li span{{color:#00d1ff;margin-right:8px}}
.bar{{height:8px;background:#10161f;border:1px solid rgba(0,209,255,.25);margin-top:22px;overflow:hidden}}
.bar>i{{display:block;height:100%;width:36%;background:linear-gradient(90deg,#00d1ff,#39ff14);animation:load 1.3s ease-in-out infinite}}
@keyframes load{{0%{{transform:translateX(-50%)}}100%{{transform:translateX(300%)}}}}
a.btn,button{{display:inline-block;margin-top:18px;background:#00d1ff;color:#030306;border:0;padding:11px 16px;font-weight:700;text-decoration:none;cursor:pointer}}
</style></head><body><div class="wrap"><div class="card">{body}</div></div></body></html>""".encode()


class Handler(BaseHTTPRequestHandler):
    def log_message(self, fmt: str, *args) -> None:
        return

    def _send(self, code: int, body: bytes, content_type: str = "text/html; charset=utf-8") -> None:
        self.send_response(code)
        self.send_header("Content-Type", content_type)
        self.send_header("Cache-Control", "no-store")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_GET(self) -> None:  # noqa: N802
        path = self.path.split("?", 1)[0]
        if path == "/health":
            self._send(200, b"ok", "text/plain")
            return
        if not authorized(self):
            self._send(403, b"forbidden", "text/plain")
            return
        if path == "/ack":
            RUN.mkdir(parents=True, exist_ok=True)
            ACK.write_text("1\n", encoding="utf-8")
            os.chmod(ACK, 0o600)
            self.send_response(302)
            self.send_header("Location", dashboard_url())
            self.end_headers()
            return
        query = parse_qs(urlparse(self.path).query)
        if query.get("k"):
            self.send_response(302)
            self.send_header("Set-Cookie", "hackme_gate=" + gate_token() + "; HttpOnly; SameSite=Strict; Path=/")
            self.send_header("Location", "/")
            self.end_headers()
            return
        if not INIT_DONE.exists() or not node_ready():
            self._send(200, page("HackMe OS", """
<h1>HACKME OS</h1>
<p>Starting the local dashboard on 127.0.0.1:8080</p>
<div class="bar"><i></i></div>
<script>setTimeout(()=>location.reload(), 900)</script>
"""))
            return
        wallet, phrase = zk_payload()
        if wallet and not ACK.exists():
            words = "".join(
                f"<li><span>{i:02d}</span>{html.escape(word)}</li>"
                for i, word in enumerate(phrase.split(), 1)
            )
            self._send(200, page("HackMe OS wallet", f"""
<h1>ZERO-KNOWLEDGE START</h1>
<p class="warn">Write the recovery phrase on paper. Anyone with the phrase owns this payout wallet.</p>
<div class="wallet">{html.escape(wallet)}</div>
<ol>{words}</ol>
<a class="btn" href="/ack">I wrote the phrase down</a>
"""))
            return
        self.send_response(302)
        self.send_header("Location", dashboard_url())
        self.end_headers()


def main() -> None:
    RUN.mkdir(parents=True, exist_ok=True)
    ThreadingHTTPServer(("127.0.0.1", 18090), Handler).serve_forever()


if __name__ == "__main__":
    main()
