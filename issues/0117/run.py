#!/usr/bin/env python3
"""#0117: run the five scenarios on the five agents for one round, and record
per-run usage from agent_runs. Usage: run.py <round> [scenario ...] [--agents a,b]"""
import json, os, subprocess, sys, time, urllib.request

E = os.path.dirname(os.path.abspath(__file__))
AGORA = "http://localhost:8117"
ST = json.load(open(E + "/state.json"))
KEY = ST["owner_key"]
CLOUD = ["claude", "codex", "deepseek"]
LOCAL = ["ornith9", "ornith35"]
TIMEOUT = 15 * 60


def api(method, path, body=None):
    data = json.dumps(body).encode() if body is not None else None
    r = urllib.request.Request(AGORA + path, data=data, method=method,
                               headers={"Authorization": "Bearer " + KEY, "Content-Type": "application/json"})
    with urllib.request.urlopen(r) as resp:
        return json.loads(resp.read() or b"{}")


def sql(q, *args):
    out = subprocess.run(["psql", "-h", "/tmp", "agora_0117", "-AtX", "-v", "ON_ERROR_STOP=1", "-c", q], capture_output=True, text=True, check=True)
    return out.stdout.strip()


def rooms_for(rnd):
    """The round's own rooms, so every run starts a fresh CLI session."""
    rooms = ST.setdefault("round_rooms", {}).get(rnd)
    if rooms:
        return rooms
    rooms = {}
    for i in range(1, 6):
        r = api("POST", "/api/v1/rooms", {"name": f"{rnd}-s{i}", "topic": f"#0117 {rnd} scenario {i}"})
        slug = (r.get("room") or r)["slug"]
        rooms[str(i)] = slug
        for h in CLOUD + LOCAL:
            api("POST", f"/api/v1/rooms/{slug}/members", {"member": h})
    api("PATCH", f"/api/v1/rooms/{rooms['4']}", {"team": ST["team"], "repo": {"remote": "github.com/exp0117/demo", "branch": "main", "name": "demo"}})
    ST["round_rooms"][rnd] = rooms
    json.dump(ST, open(E + "/state.json", "w"), indent=2)
    return rooms


def agent_id(h):
    return sql(f"SELECT id FROM members WHERE handle = '{h}'")


def prompt(scn, h):
    return {
        1: f"@{h} What is 17 times 23? Answer in one line.",
        2: f"@{h} Write a file named notes-{h}.md with three short bullet points about why teams use chat rooms, and attach it to your reply.",
        3: f"@{h} Publish a small HTML page as an artifact titled \"Hello from {h}\" that says hello in one heading, and share it in this room. Reply with its link.",
        5: f"@{h} How much did the agents' runs in this room cost today? Answer with the dollar amount.",
    }[scn]


def task_body(h, rnd):
    return (f"In the demo repository, add the line `Hello from {h}.` to the end of README.md. Work in a worktree of your own on a "
            f"branch named agent/{h}/hello-{rnd}, commit the change, then move this task to needs_review with a one-line note.")


def start(scn, h, rnd):
    """Trigger one run; returns (since, trigger time)."""
    since = sql("SELECT now()")
    room = ROOMS[str(scn)]
    if scn == 4:
        api("POST", "/api/v1/tasks", {"room": room, "title": f"[{rnd}] {h}: hello line in README", "body": task_body(h, rnd), "assignee": h})
    else:
        api("POST", f"/api/v1/rooms/{room}/messages", {"body": prompt(scn, h)})
    return since


def runs_since(h, since):
    q = f"""SELECT json_agg(r ORDER BY r.created_at) FROM (
        SELECT x.id, x.status, x.reason, x.error, x.created_at, x.started_at, x.finished_at,
          (SELECT min(m.created_at) FROM messages m WHERE m.author_id = x.agent_id AND m.room_id = x.room_id AND m.created_at > x.created_at) AS first_reply_at,
          x.input_tokens, x.output_tokens, x.reasoning_tokens, x.cache_read_tokens, x.cache_write_tokens, x.cost_usd, x.cost_kind,
          x.model_turns, x.tool_calls, x.prompt_chars, x.cli_ms, x.usage_model
        FROM agent_runs x WHERE x.agent_id = '{agent_id(h)}' AND x.created_at >= '{since}') r"""
    return json.loads(sql(q) or "null") or []


def wait(h, since):
    deadline = time.time() + TIMEOUT
    while time.time() < deadline:
        rs = runs_since(h, since)
        if rs and all(r["status"] not in ("queued", "running") for r in rs):
            # A task run may hand off to a follow-up run; give it a moment.
            time.sleep(3)
            rs2 = runs_since(h, since)
            if len(rs2) == len(rs):
                return rs
        time.sleep(3)
    # Past the limit: stop it, so one slow run doesn't hold the agent's
    # next ones (a hosted agent runs one at a time).
    sql(f"UPDATE agent_runs SET status = 'cancelled', finished_at = now(), error = 'experiment time limit' "
        f"WHERE agent_id = '{agent_id(h)}' AND status IN ('queued', 'running') AND created_at >= '{since}'")
    return runs_since(h, since)


def check(scn, h, since, rnd):
    aid = agent_id(h)
    room = ROOMS[str(scn)]
    rid = sql(f"SELECT id FROM rooms WHERE slug = '{room}'")
    msgs = sql(f"SELECT coalesce(string_agg(body, ' ‖ ' ORDER BY created_at), '') FROM messages WHERE author_id = '{aid}' AND room_id = '{rid}' AND created_at >= '{since}'")
    if scn == 1:
        return "391" in msgs, msgs[:200]
    if scn == 2:
        n = sql(f"SELECT count(*) FROM message_assets ma JOIN messages m ON m.id = ma.message_id WHERE m.author_id = '{aid}' AND m.room_id = '{rid}' AND m.created_at >= '{since}'")
        return int(n) > 0, f"{n} attachment(s); {msgs[:150]}"
    if scn == 3:
        n = sql(f"SELECT count(*) FROM artifacts WHERE created_by = '{aid}' AND created_at >= '{since}'")
        return int(n) > 0, f"{n} artifact(s); {msgs[:150]}"
    if scn == 4:
        st = sql(f"SELECT status FROM tasks WHERE assignee_member_id = '{aid}' AND created_at >= '{since}' ORDER BY created_at DESC LIMIT 1")
        demo = E + "/ws/demo"
        br = subprocess.run(["git", "-C", demo, "log", "--oneline", "main..agent/" + h + "/hello-" + rnd], capture_output=True, text=True)
        commits = br.stdout.strip()
        readme = subprocess.run(["git", "-C", demo, "show", "agent/" + h + "/hello-" + rnd + ":README.md"], capture_output=True, text=True).stdout
        ok = st == "needs_review" and bool(commits) and f"Hello from {h}." in readme
        return ok, f"task {st}; branch commits: {commits[:80] or 'none'}"
    if scn == 5:
        return "$" in msgs or "0.0" in msgs, msgs[:200]


def main():
    rnd = sys.argv[1]
    args = sys.argv[2:]
    agents = CLOUD + LOCAL
    if "--agents" in args:
        i = args.index("--agents")
        agents = args[i + 1].split(",")
        args = args[:i] + args[i + 2:]
    scns = [int(a) for a in args] or [1, 2, 3, 4, 5]
    global ROOMS
    ROOMS = rooms_for(rnd)
    out_path = f"{E}/results-{rnd}.json"
    results = json.load(open(out_path)) if os.path.exists(out_path) else []
    for scn in scns:
        cloud = [h for h in agents if h in CLOUD]
        local = [h for h in agents if h in LOCAL]
        started = {h: start(scn, h, rnd) for h in cloud}
        # Local models share one mlx server: one at a time.
        for h in local:
            since = start(scn, h, rnd)
            rs = wait(h, since)
            ok, note = check(scn, h, since, rnd)
            results.append({"round": rnd, "scenario": scn, "agent": h, "since": since, "ok": ok, "note": note, "runs": rs})
            print(f"s{scn} {h:9} {'PASS' if ok else 'FAIL'} {note[:100]}", flush=True)
        for h, since in started.items():
            rs = wait(h, since)
            ok, note = check(scn, h, since, rnd)
            results.append({"round": rnd, "scenario": scn, "agent": h, "since": since, "ok": ok, "note": note, "runs": rs})
            print(f"s{scn} {h:9} {'PASS' if ok else 'FAIL'} {note[:100]}", flush=True)
        json.dump(results, open(out_path, "w"), indent=1, default=str)


main()
