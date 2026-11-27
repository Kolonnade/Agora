#!/usr/bin/env python3
"""Summarize #0117 rounds as Markdown: summarize.py <round> [<round> ...]"""
import json, os, subprocess, sys
from datetime import datetime

E = os.path.dirname(os.path.abspath(__file__))
AGENTS = ["claude", "codex", "deepseek", "ornith9", "ornith35"]


def ts(s):
    if not s:
        return None
    import re
    s = re.sub(r"\.(\d+)", lambda m: "." + m.group(1).ljust(6, "0")[:6], s)
    return datetime.fromisoformat(s)


def sql(q):
    return subprocess.run(["psql", "-h", "/tmp", "agora_0117", "-AtX", "-c", q], capture_output=True, text=True, check=True).stdout.strip()


def artifact_ok(agent, since):
    aid = sql(f"SELECT id FROM members WHERE handle = '{agent}'")
    return int(sql(f"SELECT count(*) FROM artifacts WHERE created_by = '{aid}' AND created_at >= '{since}'")) > 0


def rows(rnd):
    res = json.load(open(f"{E}/results-{rnd}.json"))
    # A rerun of an agent's scenario replaces the earlier entry.
    last = {}
    for r in res:
        last[(r["scenario"], r["agent"])] = r
    out = []
    for (scn, agent), r in sorted(last.items()):
        runs = [x for x in r["runs"] if x.get("status")]
        ok = r["ok"]
        if scn == 3 and not ok and runs:
            ok = artifact_ok(agent, r.get("since") or runs[0]["created_at"])
        inp = sum(x["input_tokens"] + x["cache_read_tokens"] + x["cache_write_tokens"] for x in runs)
        fresh = sum(x["input_tokens"] + x["cache_write_tokens"] for x in runs)
        outp = sum(x["output_tokens"] for x in runs)
        turns = sum(x["model_turns"] for x in runs)
        tools = sum(x["tool_calls"] for x in runs)
        cost = sum(float(x["cost_usd"] or 0) for x in runs)
        first = runs[0] if runs else None
        ttfr = tot = None
        if first and first.get("first_reply_at"):
            ttfr = (ts(first["first_reply_at"]) - ts(first["created_at"])).total_seconds()
        if runs and runs[-1].get("finished_at"):
            tot = (ts(runs[-1]["finished_at"]) - ts(runs[0]["created_at"])).total_seconds()
        out.append(dict(scn=scn, agent=agent, ok=ok, runs=len(runs), inp=inp, fresh=fresh, outp=outp, turns=turns, tools=tools,
                        cost=cost, ttfr=ttfr, tot=tot, first_turn=(inp // turns if turns else 0)))
    return out


def fmt(v, kind):
    if v is None:
        return "–"
    if kind == "s":
        return f"{v:.0f}s"
    if kind == "k":
        return f"{v/1000:.1f}k"
    if kind == "$":
        return f"${v:.3f}" if v else "–"
    return str(v)


def main():
    for rnd in sys.argv[1:]:
        rs = rows(rnd)
        print(f"\n### Round: {rnd}\n")
        print("| Scn | Agent | OK | Runs | Input (all) | Input/turn | Output | Turns | Tool calls | 1st reply | Total | Cost |")
        print("|---|---|---|---|---|---|---|---|---|---|---|---|")
        for r in rs:
            print(f"| {r['scn']} | {r['agent']} | {'✅' if r['ok'] else '❌'} | {r['runs']} | {fmt(r['inp'],'k')} | {fmt(r['first_turn'],'k')} | {r['outp']} | {r['turns']} | {r['tools']} | {fmt(r['ttfr'],'s')} | {fmt(r['tot'],'s')} | {fmt(r['cost'],'$')} |")
        print("\nPer agent (all scenarios):\n")
        print("| Agent | Passed | Input (all) | Input/turn | Turns | Time | Cost |")
        print("|---|---|---|---|---|---|---|")
        for a in AGENTS:
            xs = [r for r in rs if r["agent"] == a]
            if not xs:
                continue
            inp = sum(r["inp"] for r in xs)
            turns = sum(r["turns"] for r in xs)
            print(f"| {a} | {sum(r['ok'] for r in xs)}/{len(xs)} | {fmt(inp,'k')} | {fmt(inp // turns if turns else 0,'k')} | {turns} | {fmt(sum(r['tot'] or 0 for r in xs),'s')} | {fmt(sum(r['cost'] for r in xs),'$')} |")


main()
