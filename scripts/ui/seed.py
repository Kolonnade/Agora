#!/usr/bin/env python3
"""Seed a local Agora for the UI tests and print what was made, as JSON.

Signs up a mock account with a password (through the embedded provider,
reading the sign-in code from Agora's log, as scripts/e2e.py does), then
makes rooms with enough messages that the message list has to scroll.

  AGORA=http://localhost:8097 PORTIKO_LOG=/path/to/agora.log scripts/ui/seed.py > seed.json

Output: {"email", "password", "cookies": [{name, value}],
         "rooms": [{"name", "slug"}], "share_room": {"name", "slug"},
         "member": {"handle", "cookies"}, "outsider": {"handle", "cookies"},
         "runner": the name of a runner that has reported in}.
The first room is the busy one. "member" is a second account in
share_room; "outsider" is a third, in no room of the first's (0076).
"""
import json, os, secrets, sys

# Importing e2e must not leave scripts/__pycache__ behind: it makes the
# checkout dirty, and a dirty build cannot be deployed.
sys.dont_write_bytecode = True

sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), ".."))
import e2e  # noqa: E402  (helpers only; e2e runs its suite only as a script)


def main():
    run = secrets.token_hex(3)
    email = f"ui-{run}@example.test"
    password = "correct horse battery staple " + run
    b = e2e.signup(email, password)
    rooms = []
    for name in (f"Phone UI {run}", f"Quiet {run}"):
        s, v, _ = e2e.api(b, "POST", "/api/v1/rooms", {"name": name, "topic": "UI test room"})
        if s != 201:
            sys.exit(f"room not created: {s} {v}")
        rooms.append({"name": name, "slug": v["room"]["slug"]})
    busy = rooms[0]["slug"]
    for i in range(1, 41):
        body = f"Message {i}." + (" A longer one that wraps over several lines on a phone, so the list has to scroll." * (i % 3))
        s, v, _ = e2e.api(b, "POST", f"/api/v1/rooms/{busy}/messages", {"body": body})
        if s != 201:
            sys.exit(f"message not posted: {s} {v}")
    # Sharing artifacts (0076): a room the account shares an artifact with,
    # a second account in it, and a third that is not.
    others = {}
    for who in ("member", "outsider"):
        ob = e2e.signup(f"ui-{who}-{run}@example.test", password)
        s, v, _ = e2e.api(ob, "GET", "/api/v1/me")
        if s != 200:
            sys.exit(f"{who} not signed up: {s} {v}")
        others[who] = {"handle": v["member"]["handle"], "cookies": [{"name": c.name, "value": c.value} for c in ob.jar]}
    s, v, _ = e2e.api(b, "POST", "/api/v1/rooms", {"name": f"Shared {run}", "topic": "Artifacts shared with this room"})
    if s != 201:
        sys.exit(f"room not created: {s} {v}")
    share_room = {"name": f"Shared {run}", "slug": v["room"]["slug"]}
    s, v, _ = e2e.api(b, "POST", f"/api/v1/rooms/{share_room['slug']}/members", {"member": others["member"]["handle"]})
    if s != 200:
        sys.exit(f"member not added: {s} {v}")
    # A runner that has reported in (0088): Run your agents shows it with
    # Remove and Revoke.
    s, v, _ = e2e.api(b, "POST", "/api/v1/keys", {"label": f"runner-{run}", "preset": "runner"})
    if s != 201:
        sys.exit(f"runner key not created: {s} {v}")
    runner_secret = v["secret"]
    s, v, _ = e2e.api(b, "POST", "/api/v1/runner/heartbeat", {"name": f"uibox-{run}", "hostname": f"uibox-{run}.lan", "version": "kolo ui",
                                                            "runtimes": {"claude": {"version": "2"}}}, key=runner_secret)
    if s != 200:
        sys.exit(f"runner heartbeat: {s} {v}")
    # A failed run (0159): its status entry is dismissed and must stay
    # dismissed after a reload.
    s, v, _ = e2e.api(b, "POST", "/api/v1/rooms", {"name": f"Alerts {run}"})
    if s != 201:
        sys.exit(f"alerts room not created: {s} {v}")
    alerts_room = {"name": f"Alerts {run}", "slug": v["room"]["slug"]}
    agent = f"failer{run}"
    s, v, _ = e2e.api(b, "POST", "/api/v1/agents", {"handle": agent, "name": "Failer", "runtime": "claude", "mention_policy": "room"})
    if s != 201:
        sys.exit(f"agent not created: {s} {v}")
    s, v, _ = e2e.api(b, "POST", f"/api/v1/rooms/{alerts_room['slug']}/members", {"member": agent})
    if s != 200:
        sys.exit(f"agent not added: {s} {v}")
    s, v, _ = e2e.api(b, "POST", f"/api/v1/rooms/{alerts_room['slug']}/messages", {"body": f"@{agent} fail please"})
    if s != 201:
        sys.exit(f"mention not posted: {s} {v}")
    s, v, _ = e2e.api(b, "POST", "/api/v1/runner/claim", {"wait": 0}, key=runner_secret)
    if s != 200:
        sys.exit(f"run not claimed: {s} {v}")
    s, v, _ = e2e.api(b, "POST", f"/api/v1/runner/runs/{v['run']['id']}/finish", {"status": "failed", "error": "claude failed: seeded failure"}, key=runner_secret)
    if s not in (200, 204):
        sys.exit(f"run not finished: {s} {v}")
    json.dump({
        "email": email,
        "password": password,
        "cookies": [{"name": c.name, "value": c.value} for c in b.jar],
        "rooms": rooms,
        "share_room": share_room,
        "member": others["member"],
        "outsider": others["outsider"],
        "runner": f"uibox-{run}",
        "alerts_room": alerts_room,
        "agent": agent,
        "runner_key": runner_secret,
    }, sys.stdout)
    print()


if __name__ == "__main__":
    main()
