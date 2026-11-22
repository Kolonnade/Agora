#!/usr/bin/env python3
"""Phone layout check against a running local Agora (0072).

Signs up a mock account, makes a room with enough messages to scroll, and
runs scripts/mobile.mjs in headless Chromium as an iPhone-sized touch
screen with a stand-in on-screen keyboard. Same setup as scripts/e2e.py:

  AGORA=http://localhost:8096 PORTIKO_LOG=/path/to/agora.log scripts/mobile.py

Chromium comes from CHROME, or else the newest Playwright
chromium_headless_shell or chromium in its cache. Needs Node 22 or later.
"""
import glob, json, os, secrets, shutil, subprocess, sys, tempfile

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
import e2e  # noqa: E402  (helpers only; e2e runs its suite only as a script)


def find_chrome():
    if os.environ.get("CHROME"):
        return os.environ["CHROME"]
    caches = [os.path.expanduser("~/Library/Caches/ms-playwright"), os.path.expanduser("~/.cache/ms-playwright")]
    names = [
        "chromium_headless_shell-*/chrome-*/chrome-headless-shell",
        "chromium_headless_shell-*/chrome-*/headless_shell",
        "chromium-*/chrome-mac*/Chromium.app/Contents/MacOS/Chromium",
        "chromium-*/chrome-mac*/Google Chrome for Testing.app/Contents/MacOS/Google Chrome for Testing",
        "chromium-*/chrome-linux*/chrome",
    ]
    for name in names:
        found = []
        for c in caches:
            found += glob.glob(os.path.join(c, name))
        if found:
            # The newest build: the highest revision in its folder name.
            rev = lambda p: int(next(x for x in p.split(os.sep) if x.startswith("chromium")).rsplit("-", 1)[1])
            return max(found, key=rev)
    for exe in ("chromium", "google-chrome", "chrome"):
        if shutil.which(exe):
            return shutil.which(exe)
    sys.exit("no Chromium found: set CHROME, or run `npx playwright install chromium-headless-shell`")


def main():
    chrome = find_chrome()
    run = secrets.token_hex(3)
    b = e2e.signup(f"phone-{run}@example.test", "correct horse battery staple " + run)
    s, v, _ = e2e.api(b, "POST", "/api/v1/rooms", {"name": f"Phone {run}", "topic": "phone layout check"})
    if s != 201:
        sys.exit(f"room not created: {s} {v}")
    room = v["room"]["slug"]
    for i in range(1, 41):
        body = f"Message {i}." + (" A longer one that wraps over several lines on a phone, so the list has to scroll." * (i % 3))
        s, v, _ = e2e.api(b, "POST", f"/api/v1/rooms/{room}/messages", {"body": body})
        if s != 201:
            sys.exit(f"message not posted: {s} {v}")
    with tempfile.NamedTemporaryFile("w", suffix=".json", delete=False) as f:
        json.dump([{"name": c.name, "value": c.value} for c in b.jar], f)
        cookies = f.name
    try:
        r = subprocess.run(["node", os.path.join(HERE, "mobile.mjs"), chrome, e2e.AGORA, cookies, room])
    finally:
        os.unlink(cookies)
    sys.exit(r.returncode)


if __name__ == "__main__":
    main()
