"""A stand-in for Earshot (0120), so the UI tests never reach the minis.

POST /earshot/v1/transcribe with the bearer key answers a fixed Korean
transcript, the way Earshot's CONTRACT.md does; anything else is 401 or 404.
Usage: python3 earshot.py <port> <key>
"""
import json
import sys
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

PORT, KEY = int(sys.argv[1]), sys.argv[2]


class Handler(BaseHTTPRequestHandler):
    def do_GET(self):
        if self.path == "/earshot/healthz":
            self.reply(200, b"ok uitest\n", "text/plain")
        else:
            self.reply(404, b'{"error":{"code":"not_found","message":"not found"}}')

    def do_POST(self):
        n = int(self.headers.get("Content-Length") or 0)
        body = self.rfile.read(n)
        if self.headers.get("Authorization") != "Bearer " + KEY:
            return self.reply(401, b'{"error":{"code":"unauthorized","message":"bad token"}}')
        if self.path != "/earshot/v1/transcribe" or b'name="file"' not in body:
            return self.reply(400, b'{"error":{"code":"bad_request","message":"no file"}}')
        out = {"text": "안녕하세요, 오늘 날씨가 좋네요.", "language": "ko", "language_probability": None,
               "duration_s": 1.5, "segments": [], "model": "fake", "engine": "uitest", "elapsed_ms": 5}
        self.reply(200, json.dumps(out, ensure_ascii=False).encode())

    def reply(self, status, body, ctype="application/json"):
        self.send_response(status)
        self.send_header("Content-Type", ctype)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *args):
        pass


ThreadingHTTPServer(("127.0.0.1", PORT), Handler).serve_forever()
