#!/usr/bin/env python3
"""End-to-end test against a running local Agora and its Portiko (password branch).

Creates a mock account with a password through Portiko, signs in to Agora,
creates API keys, and exercises rooms, messages, mentions, tasks, files, MCP,
the stream and room deletion. Standard library only.

Agora with its own provider (PORTIKO_EMBEDDED=1) serves Portiko at AGORA/id
and logs the sign-in codes itself:

  AGORA=http://localhost:8096 PORTIKO_LOG=/path/to/agora.log scripts/e2e.py

With a separate Portiko, PORTIKO is its issuer (default http://localhost:8081)
and PORTIKO_LOG is its log. PORTIKO defaults to AGORA/id when Agora serves
discovery there.
"""
import base64, http.cookiejar, json, os, re, secrets, sys, time, urllib.error, urllib.parse, urllib.request

AGORA = os.environ.get("AGORA", "http://localhost:8090").rstrip("/")

def _embedded():
    try:
        with urllib.request.urlopen(AGORA + "/id/.well-known/openid-configuration", timeout=5) as r:
            return json.loads(r.read()).get("issuer") == AGORA + "/id"
    except Exception:
        return False

PORTIKO = (os.environ.get("PORTIKO") or (AGORA + "/id" if _embedded() else "http://localhost:8081")).rstrip("/")
# Portiko checks the Origin of its API calls: scheme and host, never a path.
PORTIKO_ORIGIN = "{0.scheme}://{0.netloc}".format(urllib.parse.urlparse(PORTIKO))
LOG = os.environ["PORTIKO_LOG"]
failures = 0

def check(cond, what):
    global failures
    print(("  ok   " if cond else "  FAIL ") + what)
    if not cond:
        failures += 1

class Browser:
    def __init__(self):
        self.jar = http.cookiejar.CookieJar()
        self.op = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(self.jar))
        self.last_url = None

    def req(self, method, url, body=None, headers=None, raw=False):
        h = dict(headers or {})
        data = None
        if body is not None:
            if isinstance(body, (bytes, bytearray)):
                data = bytes(body)
            else:
                data = json.dumps(body).encode()
                h.setdefault("Content-Type", "application/json")
        r = urllib.request.Request(url, data=data, method=method, headers=h)
        try:
            resp = self.op.open(r)
            self.last_url = resp.geturl()
            b = resp.read()
            return resp.status, b if raw else _j(b), resp.headers
        except urllib.error.HTTPError as e:
            b = e.read()
            return e.code, b if raw else _j(b), e.headers

def _j(b):
    try:
        return json.loads(b)
    except Exception:
        return b.decode(errors="replace")

def code_for(email, after):
    for _ in range(50):
        with open(LOG) as f:
            lines = [l for l in f.read().splitlines()[after:] if "to=" + email in l and "code=" in l]
        if lines:
            return re.search(r"code=(\d+)", lines[-1]).group(1)
        time.sleep(0.2)
    raise SystemExit("no code in Portiko log for " + email)

def auth_request_id(b):
    b.req("GET", AGORA + "/auth/login", raw=True)
    q = urllib.parse.parse_qs(urllib.parse.urlparse(b.last_url).query)
    return q["authRequestID"][0]

def signup(email, password):
    b = Browser()
    rid = auth_request_id(b)
    with open(LOG) as f:
        n = len(f.read().splitlines())
    o = {"Origin": PORTIKO_ORIGIN}
    s, _, _ = b.req("POST", f"{PORTIKO}/accounts/v1/register/start?authRequestID={rid}", {"email": email}, o)
    assert s == 202, s
    code = code_for(email, n)
    s, v, _ = b.req("POST", f"{PORTIKO}/accounts/v1/register/verify?authRequestID={rid}", {"email": email, "code": code}, o)
    assert s == 200, (s, v)
    s, v, _ = b.req("POST", f"{PORTIKO}/accounts/v1/register/password?authRequestID={rid}", {"token": v["password_token"], "password": password}, o)
    assert s == 200, (s, v)
    b.req("GET", v["redirect"], raw=True)
    # New people choose their name and handle first (0046).
    local = email.split("@")[0].lower()
    handle = "".join(c for c in local if c.isalnum() or c in "-_")[:24]
    form = urllib.parse.urlencode({"name": local.capitalize(), "handle": handle, "return_to": "/"}).encode()
    s, _, _ = b.req("POST", AGORA + "/welcome", form, {"Origin": AGORA, "Content-Type": "application/x-www-form-urlencoded"}, raw=True)
    assert s == 200, s
    return b

def signin(email, password):
    b = Browser()
    rid = auth_request_id(b)
    s, v, _ = b.req("POST", f"{PORTIKO}/accounts/v1/login/password?authRequestID={rid}", {"email": email, "password": password}, {"Origin": PORTIKO_ORIGIN})
    assert s == 200, (s, v)
    b.req("GET", v["redirect"], raw=True)
    return b

def api(b, method, path, body=None, key=None, headers=None, raw=False):
    h = dict(headers or {})
    if key:
        h["Authorization"] = "Bearer " + key
    elif method not in ("GET", "HEAD"):
        h["Origin"] = AGORA
    return b.req(method, AGORA + path, body, h, raw=raw)

def mcp(b, key, method, params=None, id=1):
    body = {"jsonrpc": "2.0", "id": id, "method": method, "params": params or {}}
    h = {"Authorization": "Bearer " + key, "Accept": "application/json, text/event-stream", "MCP-Protocol-Version": "2025-06-18"}
    s, v, _ = b.req("POST", AGORA + "/mcp", body, h)
    return s, v

def tool(b, key, name, args):
    s, v = mcp(b, key, "tools/call", {"name": name, "arguments": args})
    return v.get("result", v) if isinstance(v, dict) else v

def main():
    run = secrets.token_hex(3)
    pw = "correct horse battery staple " + run
    alex_email, bo_email = f"alex{run}@example.test", f"bo{run}@example.test"

    print("sign-up and sign-in with a password")
    alex = signup(alex_email, pw)
    s, me, _ = api(alex, "GET", "/api/v1/me")
    check(s == 200 and me["member"]["email"] == alex_email, "Alex signed up through Portiko and is signed in to Agora")
    handle = me["member"]["handle"]
    alex = signin(alex_email, pw)
    s, me, _ = api(alex, "GET", "/api/v1/me")
    check(s == 200, "Alex signs in again with email + password")
    bo = signup(bo_email, pw)
    s, bome, _ = api(bo, "GET", "/api/v1/me")
    bo_handle = bome["member"]["handle"]

    print("web pages")
    s, html, _ = api(alex, "GET", "/", raw=True)
    check(s == 200, "home page renders when signed in")
    s, html, _ = Browser().req("GET", AGORA + "/", raw=True)
    check(s == 200 and b"/auth/login" in html, "signed-out landing links to sign-in")

    print("CSRF")
    s, _, _ = alex.req("POST", AGORA + "/api/v1/rooms", {"name": "x"}, {"Origin": "https://evil.example"})
    check(s == 403, "cross-origin session POST refused")

    print("rooms and keys")
    s, v, _ = api(alex, "POST", "/api/v1/rooms", {"name": f"E2E {run}", "topic": "end to end"})
    check(s == 201, f"room created ({s})")
    room = v["room"]["slug"]
    s, v, _ = api(alex, "POST", "/api/v1/keys", {"label": "fizz", "preset": "agent"})
    check(s == 201 and v["secret"].startswith("agora_"), "agent key created")
    key = v["secret"]
    s, v, _ = api(alex, "POST", "/api/v1/keys", {"label": "reader", "preset": "read-only"})
    ro = v["secret"]
    s, v, _ = api(alex, "GET", "/api/v1/keys", key=key)
    check(s == 403, "a key cannot list or create keys")
    s, v, _ = api(alex, "GET", "/api/v1/me", key=key)
    check(s == 200 and v["key"]["mention"] == f"@{handle}/fizz", "key acts as Alex, mention @handle/fizz")
    s, v, _ = api(alex, "POST", "/api/v1/rooms", {"name": "nope"}, key=key)
    check(s == 403 and v["error"]["scope"] == "rooms:create", "agent preset cannot create rooms (missing_scope)")
    s, v, _ = api(alex, "POST", f"/api/v1/rooms/{room}/members", {"member": bo_handle})
    check(s == 200, "Bo added to the room")

    print("messages, mentions, inbox")
    s, v, _ = api(alex, "POST", f"/api/v1/rooms/{room}/messages", {"body": f"hello @{bo_handle} and @{handle}/fizz please look"})
    check(s == 201 and len(v["message"]["mentions"]) == 2, "Alex posts with two mentions")
    root = v["message"]["id"]
    s, v, _ = api(alex, "GET", "/api/v1/inbox", key=key)
    check(s == 200 and len(v["items"]) == 1 and v["items"][0]["reason"] == "mention", "the key's inbox has the mention")
    item = v["items"][0]["id"] if v.get("items") else 0
    s, v, _ = api(bo, "GET", "/api/v1/inbox")
    check(len(v["items"]) == 1, "Bo's inbox has the mention")
    s, v, _ = api(bo, "POST", f"/api/v1/rooms/{room}/messages", {"body": f"@{handle}/fizz from Bo"})
    s, v, _ = api(alex, "GET", "/api/v1/inbox", key=key)
    check(len(v["items"]) == 1, "Bo cannot page Alex's key (mention policy: owner)")
    s, v, _ = api(alex, "POST", f"/api/v1/rooms/{room}/messages", {"body": "on it", "thread_id": root}, key=key)
    check(s == 201 and v["message"]["via"]["label"] == "fizz", "the agent replies in the thread, marked via fizz")
    s, _, _ = api(alex, "POST", f"/api/v1/inbox/{item}/ack", key=key)
    check(s == 204, "the agent acks its inbox item")
    s, v, _ = api(alex, "GET", f"/api/v1/messages/{root}/thread", key=ro)
    check(s == 200 and len(v["replies"]) == 1, "read-only key reads the thread")
    s, v, _ = api(alex, "POST", f"/api/v1/rooms/{room}/messages", {"body": "x"}, key=ro)
    check(s == 403, "read-only key cannot post")

    print("teams and tasks")
    s, v, _ = api(alex, "POST", "/api/v1/tasks", {"room": room, "title": "Too early"})
    check(s == 400 and v["error"]["code"] == "no_team", "a room with no team has no tasks")
    s, v, _ = api(alex, "POST", "/api/v1/teams", {"room": room})
    check(s == 201 and v["team"]["member_count"] == 2 and v["team"]["rooms"][0]["slug"] == room, "a team made of the room's members, linked to the room")
    team = v["team"]["slug"]
    s, v, _ = api(alex, "GET", "/api/v1/teams", key=key)
    check(s == 200 and [t["slug"] for t in v["teams"]] == [team], "the key lists Alex's team")
    s, v, _ = api(alex, "POST", "/api/v1/tasks", {"room": room, "title": "Write the summary", "assignee": f"@{handle}/fizz"})
    check(s == 201, "task created and assigned to the agent")
    tid = v["task"]["id"]
    s, v, _ = api(alex, "POST", f"/api/v1/tasks/{tid}/claim", key=key)
    check(s == 200 and v["task"]["status"] == "claimed", "agent claims the task")
    s, v, _ = api(bo, "POST", f"/api/v1/tasks/{tid}/claim")
    check(s == 409, "a second claim gets 409")
    s, v, _ = api(alex, "PATCH", f"/api/v1/tasks/{tid}", {"status": "needs_review", "note": "draft attached"}, key=key)
    check(s == 200 and v["task"]["status"] == "needs_review", "agent moves the task to needs_review")

    print("files")
    md = f"# Report {run}\n\nAll good.\n".encode()
    s, v, _ = api(alex, "POST", f"/api/v1/rooms/{room}/assets", {"filename": "report.md", "content_type": "text/markdown", "size": len(md)}, key=key)
    check(s == 201, "upload started")
    aid = v["asset"]["id"]
    s, v, _ = api(alex, "PUT", f"/api/v1/assets/{aid}/content", md, key=key, headers={"Content-Type": "text/plain"})
    check(s == 400, "mismatched Content-Type refused")
    s, v, _ = api(alex, "POST", f"/api/v1/rooms/{room}/assets", {"filename": "report.md", "content_type": "text/markdown", "size": len(md)}, key=key)
    aid = v["asset"]["id"]
    s, v, _ = api(alex, "PUT", f"/api/v1/assets/{aid}/content", md, key=key, headers={"Content-Type": "text/markdown"})
    check(s == 200 and v["asset"]["status"] == "ready", "markdown file stored in the room's bucket")
    s, body, h = api(alex, "GET", f"/api/v1/assets/{aid}/content", key=key, raw=True)
    check(s == 200 and body == md and h["Content-Disposition"].startswith("attachment") and h["X-Content-Type-Options"] == "nosniff",
          "downloaded as an attachment, bytes unchanged, nosniff")
    png = base64.b64decode("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==")
    s, v, _ = api(alex, "POST", f"/api/v1/rooms/{room}/assets", {"filename": "dot.png", "content_type": "image/png", "size": len(png)}, key=key)
    iid = v["asset"]["id"]
    s, v, _ = api(alex, "PUT", f"/api/v1/assets/{iid}/content", png, key=key, headers={"Content-Type": "image/png"})
    check(s == 200 and v["asset"]["kind"] == "image" and len(v["asset"]["variants"]) >= 1, "image stored with variants")
    s, body, h = api(alex, "GET", f"/api/v1/assets/{iid}/content/thumb", raw=True)
    check(s == 200 and h["Content-Disposition"].startswith("inline"), "thumbnail served inline to the browser")
    fake = b"not really a png"
    s, v, _ = api(alex, "POST", f"/api/v1/rooms/{room}/assets", {"filename": "x.png", "content_type": "image/png", "size": len(fake)}, key=key)
    s, v, _ = api(alex, "PUT", f"/api/v1/assets/{v['asset']['id']}/content", fake, key=key, headers={"Content-Type": "image/png"})
    check(s == 422, "declared image with non-image bytes refused")
    s, v, _ = api(alex, "POST", f"/api/v1/rooms/{room}/messages", {"body": "report attached", "attachments": [aid, iid]}, key=key)
    check(s == 201 and len(v["message"]["attachments"]) == 2, "message with two attachments")
    s, v, _ = api(bo, "GET", f"/api/v1/assets/{aid}/content", raw=True)
    check(s == 200, "Bo (room member) can download")
    carol = signup(f"carol{run}@example.test", pw)
    s, v, _ = api(carol, "GET", f"/api/v1/assets/{aid}", raw=True)
    check(s == 404, "a non-member gets 404 for the file")
    s, v, _ = api(carol, "GET", f"/api/v1/rooms/{room}/messages", raw=True)
    check(s == 404, "a non-member gets 404 for the room")

    print("MCP")
    s, v = mcp(alex, key, "initialize", {"protocolVersion": "2025-06-18", "capabilities": {}, "clientInfo": {"name": "e2e", "version": "1"}})
    check(s == 200 and "instructions" in v.get("result", {}), "MCP initialize with instructions")
    s, v = mcp(alex, key, "tools/list")
    names = {t["name"] for t in v["result"]["tools"]}
    check("post_message" in names and "create_room" not in names, f"agent key sees {len(names)} tools, not create_room")
    s, v = mcp(alex, ro, "tools/list")
    rnames = {t["name"] for t in v["result"]["tools"]}
    check("post_message" not in rnames and "read_room" in rnames, "read-only key sees no write tools")
    r = tool(alex, key, "post_message", {"room": room, "body": "hello from MCP"})
    check(not r.get("isError"), "post_message via MCP")
    r = tool(alex, key, "upload_asset", {"room": room, "filename": "notes.json", "content_type": "application/json", "content": "{\"a\": 1}"})
    check(not r.get("isError"), "upload_asset via MCP")
    nid = json.loads(r["content"][0]["text"])["asset"]["id"]
    r = tool(alex, key, "get_asset", {"asset_id": nid})
    check(any(c.get("text") == "{\"a\": 1}" for c in r["content"]), "get_asset returns the JSON inline")
    r = tool(alex, key, "claim_task", {"task_id": tid})
    check(r.get("isError") is True, "claim of a claimed task is a tool error")
    s, _ = mcp(alex, "agora_" + "x" * 43, "tools/list")
    check(s == 401, "invalid key gets 401 from /mcp")

    print("web UI pages")
    for path, want in [(f"/r/{room}", b"report attached"), (f"/r/{room}/t/{root}", b"on it"), (f"/r/{room}/tasks", b"Write the summary"),
                       (f"/r/{room}/settings", b"Danger"), ("/settings/keys", b"fizz"), ("/settings/activity", b""), ("/rooms/new", b"")]:
        s, html, _ = api(alex, "GET", path, raw=True)
        check(s == 200 and want in html, f"GET {path} renders")
    s, html, _ = api(carol, "GET", f"/r/{room}", raw=True)
    check(s == 404, "a non-member gets 404 for the room page")
    s, html, _ = alex.req("POST", AGORA + f"/r/{room}/messages", urllib.parse.urlencode({"body": "posted from the no-JS form"}).encode(),
                          {"Origin": AGORA, "Content-Type": "application/x-www-form-urlencoded"}, raw=True)
    s, v, _ = api(alex, "GET", f"/api/v1/rooms/{room}/messages")
    check(any(m["body"] == "posted from the no-JS form" for m in v["messages"]), "the no-JS composer posts")
    s, html, _ = alex.req("POST", AGORA + f"/r/{room}/messages", urllib.parse.urlencode({"body": "csrf"}).encode(),
                          {"Origin": "https://evil.example", "Content-Type": "application/x-www-form-urlencoded"}, raw=True)
    check(s == 403, "a cross-origin form post is refused")
    s, body, h = api(alex, "GET", "/static/css/agora.css", raw=True)
    check(s == 200 and "text/css" in h["Content-Type"], "static CSS served")

    print("disabling a member kills their keys")
    s, ms, _ = api(alex, "GET", "/api/v1/admin/members")
    if s == 200:
        s, _, _ = api(alex, "POST", f"/api/v1/admin/members/{bome['member']['id']}/status", {"status": "disabled"})
        check(s == 204, "admin disables Bo")
        s, _, _ = api(bo, "GET", "/api/v1/me")
        check(s == 401, "Bo's session no longer works")
        api(alex, "POST", f"/api/v1/admin/members/{bome['member']['id']}/status", {"status": "active"})
    else:
        print("  skip (Alex is not the instance admin in this database)")

    print("revoking a key")
    s, ks, _ = api(alex, "GET", "/api/v1/keys")
    rid = [k["id"] for k in ks["keys"] if k["label"] == "reader"][0]
    api(alex, "DELETE", f"/api/v1/keys/{rid}")
    s, _, _ = api(alex, "GET", "/api/v1/me", key=ro)
    check(s == 401, "revoked key gets 401")

    print("room deletion removes its bucket")
    s, v, _ = api(alex, "DELETE", f"/api/v1/rooms/{room}")
    check(s == 400, "delete without confirm refused")
    s, v, _ = api(alex, "DELETE", f"/api/v1/rooms/{room}?confirm={room}")
    check(s == 202, "room deletion accepted")
    s, _, _ = api(alex, "GET", f"/api/v1/rooms/{room}")
    check(s == 404, "the room is gone at once")
    print(json.dumps({"room": room, "asset": aid}))
    print("FAILURES:", failures)
    sys.exit(1 if failures else 0)

if __name__ == "__main__":
    main()
