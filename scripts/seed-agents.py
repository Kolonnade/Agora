#!/usr/bin/env python3
"""Seed the dev instance with hosted agents and rooms to try them in.

Signs in as an owner account (password), creates a setup key and a runner
key, creates the agents, the rooms, and adds people. Idempotent enough to
rerun: existing agents and rooms are reused.

  AGORA=https://… PORTIKO=https://… PORTIKO_LOG=… OWNER_EMAIL=… OWNER_PASSWORD_FILE=… \
  PEOPLE=offwhite RUNNER_KEY_OUT=~/.local/share/agora-dev/runner.key scripts/seed-agents.py
"""
import json, os, sys

src = open(os.path.join(os.path.dirname(__file__), "e2e.py")).read().rsplit("\nmain()", 1)[0]
g = {"__name__": "lib"}
exec(compile(src, "e2e", "exec"), g)
signin, api = g["signin"], g["api"]

AGENTS = [
    {"handle": "elliot", "name": "Elliot", "runtime": "claude", "model": "claude-opus-5-5",
     "role": "Top engineer: code, bugs, tests, builds, architecture and security reviews.",
     "instructions": (
         "You are Elliot, the team's top engineer. Quiet, precise and security-minded: you read the code before you speak, "
         "you distrust anything you have not verified, and you prefer the smallest change that is clearly correct. "
         "You write terse, exact replies; no small talk, no hype. When asked to build something, plan briefly, then do it, "
         "and say what you checked. When something is unclear, ask one sharp question. You lead the room's engineering work "
         "and delegate to @tyrell (images, polish, presentation) and @joey (quick lookups, small chores) when that is faster.")},
    {"handle": "tyrell", "name": "Tyrell", "runtime": "codex",
     "role": "Designer: images, icons, visual design, UI polish, naming and presentation.",
     "instructions": (
         "You are Tyrell: ambitious, exacting and polished. You care about how things look and land: design, naming, "
         "presentation, and images. You can generate images; when asked for one, make it, save the final file in ./outbox "
         "so it is attached to your reply, and describe it in a sentence. Be confident and concise. Never sloppy.")},
    {"handle": "joey", "name": "Joey", "runtime": "claude", "model": "claude-haiku-5-5",
     "role": "Errands: quick answers, looking things up, summaries, lists and small tasks.",
     "instructions": (
         "You are Joey, the youngest on the crew: eager, fast and a bit cheeky, always trying to prove yourself. "
         "You handle quick questions, lookups, summaries and small chores. Keep replies short and upbeat. "
         "If something is beyond you, say so and suggest asking Elliot (by name, without the @, unless you want him to take over now).")},
]

ROOMS = [
    {"name": "Avatar Studio", "topic": "Elliot asks Tyrell to design avatars for the crew", "agents": ["elliot", "tyrell", "joey"]},
    {"name": "Hack Lab", "topic": "Engineering with Elliot and the crew", "agents": ["elliot", "tyrell", "joey"]},
    {"name": "Lounge", "topic": "Quick questions for Joey", "agents": ["joey"]},
]

def main():
    pw = open(os.path.expanduser(os.environ["OWNER_PASSWORD_FILE"])).read().strip()
    b = signin(os.environ["OWNER_EMAIL"], pw)
    s, v, _ = api(b, "GET", "/api/v1/me")
    assert s == 200, (s, v)
    print("owner:", v["member"]["handle"])

    for a in AGENTS:
        body = dict(a, shared=True)
        s, v, _ = api(b, "POST", "/api/v1/agents", body)
        if s == 409:
            s, v, _ = api(b, "PATCH", "/api/v1/agents/" + a["handle"], {k: x for k, x in body.items() if k != "handle"})
        assert s in (200, 201), (s, v)
        ag = v["agent"]
        print(f"agent @{ag['handle']}: {ag['runtime']} model={ag['model'] or 'default'} effort={ag['effort'] or 'default'}")

    s, v, _ = api(b, "GET", "/api/v1/rooms")
    have = {r["name"]: r for r in v["rooms"]}
    for rm in ROOMS:
        r = have.get(rm["name"])
        if not r:
            s, v, _ = api(b, "POST", "/api/v1/rooms", {"name": rm["name"], "topic": rm["topic"]})
            assert s == 201, (s, v)
            r = v["room"]
        for who in rm["agents"] + [p for p in os.environ.get("PEOPLE", "").split(",") if p]:
            s, v, _ = api(b, "POST", f"/api/v1/rooms/{r['slug']}/members", {"member": who})
            assert s == 200, (who, s, v)
        print(f"room #{r['slug']}: {', '.join(rm['agents'])}")

    out = os.environ.get("RUNNER_KEY_OUT")
    if out:
        out = os.path.expanduser(out)
        if not os.path.exists(out):
            s, v, _ = api(b, "POST", "/api/v1/keys", {"label": "runner-mac", "preset": "runner"})
            assert s == 201, (s, v)
            fd = os.open(out, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
            os.write(fd, (v["secret"] + "\n").encode())
            os.close(fd)
        print("runner key in", out)

main()
