#!/usr/bin/env python3
"""Seed a local Agora for the UI tests and print what was made, as JSON.

Signs up a mock account with a password (through the embedded provider,
reading the sign-in code from Agora's log, as scripts/e2e.py does), then
makes rooms with enough messages that the message list has to scroll.

  AGORA=http://localhost:8097 PORTIKO_LOG=/path/to/agora.log scripts/ui/seed.py > seed.json

Output: {"email", "password", "cookies": [{name, value}],
         "rooms": [{"name", "slug"}]}. The first room is the busy one.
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
    json.dump({
        "email": email,
        "password": password,
        "cookies": [{"name": c.name, "value": c.value} for c in b.jar],
        "rooms": rooms,
    }, sys.stdout)
    print()


if __name__ == "__main__":
    main()
