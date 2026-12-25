"""A stand-in for Earshot (0120) and Mouthpiece (0272), so the UI tests never reach the minis.

POST /earshot/v1/transcribe with the bearer key answers a fixed Korean
transcript, the way Earshot's CONTRACT.md does, in the language the request
named (ko when it named none, as if detected); anything else is 401 or 404.

POST /earshot/_next {"status": 422, "code": "no_speech"} makes the next
transcription answer that error instead, so the composer's errors can be
tested. GET /earshot/_last answers the language field of the last request.

POST /mouthpiece/v1/speak answers a short tone; GET /earshot/_said lists what it
was asked to say, as [language, text], and {"speak": 503} to _next makes the
next one fail.
Usage: python3 earshot.py <port> <key>
"""
import json
import pathlib
import re
import sys
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

PORT, KEY = int(sys.argv[1]), sys.argv[2]
lock = threading.Lock()
state = {"next": None, "last": None, "mute": None, "said": []}
TONE = pathlib.Path(__file__).with_name("tone.mp3").read_bytes()


class Handler(BaseHTTPRequestHandler):
    def do_GET(self):
        if self.path == "/earshot/healthz":
            self.reply(200, b"ok uitest\n", "text/plain")
        elif self.path == "/earshot/_last":
            with lock:
                self.reply(200, json.dumps({"language": state["last"]}).encode())
        elif self.path == "/earshot/_said":
            with lock:
                self.reply(200, json.dumps(state["said"], ensure_ascii=False).encode())
        elif self.path == "/mouthpiece/v1/info" and self.headers.get("Authorization") == "Bearer " + KEY:
            self.reply(200, b'{"languages":["en","ko"]}')
        else:
            self.reply(404, b'{"error":{"code":"not_found","message":"not found"}}')

    def do_POST(self):
        n = int(self.headers.get("Content-Length") or 0)
        body = self.rfile.read(n)
        if self.path == "/earshot/_next":
            with lock:
                nxt = json.loads(body or b"null")
                if nxt and "speak" in nxt:
                    state["mute"] = nxt["speak"]
                else:
                    state["next"] = nxt
            return self.reply(204, b"")
        if self.headers.get("Authorization") != "Bearer " + KEY:
            return self.reply(401, b'{"error":{"code":"unauthorized","message":"bad token"}}')
        if self.path == "/mouthpiece/v1/speak":
            say = json.loads(body)
            with lock:
                mute, state["mute"] = state["mute"], None
                if not mute:
                    state["said"].append([say["language"], say["text"]])
            if mute:
                return self.reply(mute, b'{"error":{"code":"unavailable","message":"stand-in error"}}')
            return self.reply(200, TONE, "audio/mpeg")
        if self.path != "/earshot/v1/transcribe" or b'name="file"' not in body:
            return self.reply(400, b'{"error":{"code":"bad_request","message":"no file"}}')
        m = re.search(rb'name="language"\r\n\r\n([a-z]{2})\r\n', body)
        lang = m.group(1).decode() if m else ""
        with lock:
            state["last"] = lang
            nxt, state["next"] = state["next"], None
        if nxt:
            err = {"error": {"code": nxt.get("code", "unavailable"), "message": "stand-in error"}}
            return self.reply(int(nxt.get("status", 503)), json.dumps(err).encode())
        out = {"text": "안녕하세요, 오늘 날씨가 좋네요.", "language": lang or "ko", "language_probability": None,
               "duration_s": 1.5, "segments": [], "model": "fake", "engine": "uitest", "elapsed_ms": 5}
        self.reply(200, json.dumps(out, ensure_ascii=False).encode())

    def reply(self, status, body, ctype="application/json"):
        self.send_response(status)
        if status != 204:
            self.send_header("Content-Type", ctype)
            self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        if status != 204:
            self.wfile.write(body)

    def log_message(self, *args):
        pass


ThreadingHTTPServer(("127.0.0.1", PORT), Handler).serve_forever()
