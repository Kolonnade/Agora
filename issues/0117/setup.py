#!/usr/bin/env python3
"""#0117 experiment setup on a localhost Agora: owner account, keys, five agents,
one room per scenario, and a demo git repo for the task scenario."""
import json, os, subprocess, sys
E = os.path.dirname(os.path.abspath(__file__))
os.environ.setdefault("AGORA", "http://localhost:8117")
os.environ.setdefault("PORTIKO_LOG", E + "/agora.log")
sys.path.insert(0, os.environ["WT"] + "/scripts")
import e2e  # noqa: E402

AGENTS = [
    ("claude", "claude", "claude-opus-5-5"),
    ("codex", "codex", "gpt-5.4-mini"),
    ("deepseek", "opencode", "openrouter/deepseek/deepseek-v4.1-flash"),
    ("ornith9", "opencode", "mlx/ornith-1.5-9b"),
    ("ornith35", "opencode", "mlx/ornith-1.5-35b-a3b"),
]
SCOPES = ["rooms:read", "messages:write", "tasks:write", "assets:read", "assets:write",
          "artifacts:read", "artifacts:write", "artifacts:share"]
REMOTE = "github.com/exp0117/demo"

def must(res, *ok):
    s, v, _ = res
    if s not in ok:
        raise SystemExit(f"HTTP {s}: {v}")
    return v

def main():
    b = e2e.signup("exper@example.test", "correct horse battery staple 0117")
    api = lambda m, p, body=None: e2e.api(b, m, p, body)
    owner_key = must(api("POST", "/api/v1/keys", {"label": "exp-owner", "scopes": [
        "rooms:read", "rooms:create", "rooms:manage", "messages:write", "tasks:write", "teams:manage",
        "assets:read", "assets:write", "artifacts:read", "artifacts:write", "agents:manage"]}), 200, 201)
    runner_key = must(api("POST", "/api/v1/keys", {"label": "exp-runner", "scopes": ["agents:run"]}), 200, 201)
    st = {"owner_key": owner_key.get("secret") or owner_key.get("key"), "runner_key": runner_key.get("secret") or runner_key.get("key")}
    if not st["owner_key"] or not st["runner_key"]:
        raise SystemExit(f"no key secret in {owner_key}")
    k = st["owner_key"]
    call = lambda m, p, body=None: must(e2e.api(b, m, p, body, key=k), 200, 201)
    for h, rt, model in AGENTS:
        call("POST", "/api/v1/agents", {"handle": h, "name": h.capitalize(), "runtime": rt, "model": model,
             "access": "workspace", "scopes": SCOPES, "mention_policy": "owner",
             "instructions": "You are a test agent in an experiment. Do exactly what you are asked, then answer briefly."})
    # A team, so tasks have a home.
    team = call("POST", "/api/v1/teams", {"name": "Exp"})
    t = team.get("team") or team
    st["team"] = t.get("slug") or t["id"]
    rooms = {}
    for i in range(1, 6):
        r = call("POST", "/api/v1/rooms", {"name": f"s{i}", "topic": f"#0117 scenario {i}"})
        slug = (r.get("room") or r)["slug"]
        rooms[i] = slug
        for h, _, _ in AGENTS:
            call("POST", f"/api/v1/rooms/{slug}/members", {"member": h})
    call("PATCH", f"/api/v1/rooms/{rooms[4]}", {"team": st["team"], "repo": {"remote": REMOTE, "branch": "main", "name": "demo"}})
    st["rooms"] = rooms
    # The demo repository: a bare "remote" and the owner's checkout in the
    # runner's workspace, whose origin names the room's remote.
    ws = E + "/ws"
    if not os.path.isdir(ws + "/demo"):
        os.makedirs(ws, exist_ok=True)
        sh = lambda *a, cwd=None: subprocess.run(a, cwd=cwd, check=True, capture_output=True)
        sh("git", "init", "-q", "--bare", "-b", "main", E + "/remote/demo.git")
        sh("git", "clone", "-q", E + "/remote/demo.git", ws + "/demo")
        open(ws + "/demo/README.md", "w").write("# Demo\n\nA repository for the #0117 experiment.\n")
        sh("git", "add", "README.md", cwd=ws + "/demo")
        sh("git", "-c", "user.name=Exp", "-c", "user.email=exp@example.test", "commit", "-q", "-m", "Initial", cwd=ws + "/demo")
        sh("git", "push", "-q", "origin", "main", cwd=ws + "/demo")
        sh("git", "remote", "set-url", "origin", "https://" + REMOTE + ".git", cwd=ws + "/demo")
    json.dump(st, open(E + "/state.json", "w"), indent=2)
    os.chmod(E + "/state.json", 0o600)
    print("rooms", rooms)

main()
