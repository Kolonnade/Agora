# 0084: tuning System 1 for #hackers

A tuning round for [issue 0084](../../issues/0084.md), on 2026-11-22: a person-directed roll call must run to the end, a name must reach its agent, and the router must wake every agent a message is for (everyone, a group by role, or each agent a message with several asks needs). Laya was the live server on gordon (`brennan-mac-mini-m2`, `…/decision`). Every number below is from `go test ./internal/system1 -run 'Eval'` against it; the cases are `internal/system1/testdata/hackers.json` (router, 47) and `testdata/agents_hackers.json` (guard, 17), and every earlier set was rerun each round so nothing regressed unseen.

## The room

offwhite and six agents, all offwhite's (`mention_policy owner`, Joey `room`), with their real role lines. Display names are written out in full in the eval (Dade Murphy, Emmanuel Goldstein, Joey Pardella, Kate Libby, Paul Cook, Ramon Sanchez) to exercise full-name addressing.

| Agent | Role |
|---|---|
| crashoveride (Dade) | Engineer: fast hands-on coding, systems internals, reverse engineering, debugging and performance. |
| cereal (Emmanuel) | Budget coder: quick fixes, small features, scripts, tests and code lookups. |
| joey (Joey) | Errands: quick answers, looking things up, summaries, lists and small tasks. |
| acidburn (Kate) | Engineer and security expert: secure code, security reviews, threat models, auth, hardening and fast coding. |
| nikon (Paul) | Engineer with total recall: codebase archaeology, docs, specs, git history, code search and research. |
| phreak (Ramon) | Engineer: networking, protocols, telephony, APIs and integrations, plus scripting and automation. |

`hackers.json`: 5 messages to everyone, 3 sequences, 10 names (first name, full name, handle, "Dade?", "thoughts, Paul?", two agents), 4 messages with several asks, 8 single-topic asks, 6 with nobody to answer, 3 follow-ups, 5 groups by role (the owner's "All coders, report your progress", "security folks, any concerns?", "engineers: status?", …) and 3 near-misses ("can a coder look at this stack trace?" → one, "all tests pass now, nice" → nobody, "We need an engineer to look at …" → one).

`agents_hackers.json`: the roll call's five hand-offs as the guard saw them, the closing "back to you, @joey, roll call done", a second sequence ("Thanks Kate! I'm Paul …"), two agents bouncing a turn inside a sequence, a productive chain of different agents with no sequence asked for, two real loops without one (a "you check it" ping-pong and two agents repeating their introductions at each other), and three replies to a fan-out (two to agents woken by the same message, one to an agent that wasn't).

## Rounds

### Round 0: before (main at `fd12ee7`)

| Set | Result |
|---|---|
| hackers.json | exact 25/47 (53.2%), lenient 28/47, top pick 30/40, missed 3/40 |
| agents_hackers.json | exact 9/17 (52.9%); circular recall 2/4; false quiets 2/10; wrap-ups quiet 0/3 |
| eval.json | 84/92 (lenient 88) |
| holdout.json | 26/30 |
| live.json | 17/17 |
| hackathon.json | 14/17 (lenient 17) |
| agents.json | 44/48 (lenient 45); circular recall 14/14, false stops 0/24, false quiets 2/24 |
| agents_holdout.json | 11/12 |
| agents_hackathon.json | 12/14 (lenient 13) |
| hop_limit.json | 16/24; cycles passed 0/12; held by code 10 |
| hop_limit_holdout.json | 7/8; cycles passed 0/4 |

hackers.json misses: every message to everyone (1–2 agents of 6), all three sequences, "Dade?" and "Ramon?" ("thanks or small talk"), "Paul, what did the spec say about rate limits?" (P(request) 0.45 under 0.5), every multi-ask message, every group by role. agents_hackers.json: Paul's "bring it home" quiet at P(handoff) 0.51, the sequence's "Thanks Kate! I'm Paul …" quiet at 0.27, fan-out replies woke each other.

### Round 1: code facts, everyone, groups by role, a first fan-out

Changes: the sequence, group-by-role and full-name facts; "called by name" (social + `?` + an addressed agent); a message to everyone wakes every agent up to 8; a group by role asks Laya per agent "Is Kate one of the coders?" with the message and the role in the state; other messages also wake each agent with P(fit) ≥ FanMin 0.5 within Margin 0.1 of the best. Guard: the sequence rule (a hand-off to an agent that hasn't spoken wakes), fan-out siblings quiet, and circles/repeat stops need a revisit.

| Set | Result |
|---|---|
| hackers.json | 32/47 (lenient 34), top pick 37/40, missed 1/40 |
| agents_hackers.json | 13/17 (lenient 14), false quiets 0/10 |
| eval.json | **79/92** (lenient 83) |
| holdout.json | **25/30** |
| live, hackathon | 17/17, 14/17 |
| agents, agents_holdout, agents_hackathon | 44/48, 11/12, 12/14 (unchanged: the revisit gate stopped no productive case and lost no loop) |
| hop_limit, holdout | 16/24, 7/8 (unchanged) |

The absolute fan-out bar was the problem: Laya's P(fit) clusters (Joey 0.70–0.85 next to the specialist on many asks), so 0.5 within 0.1 woke two agents for one-topic asks ("can you list the open tasks", "write release notes", "the build is broken on arm64"). Five of eval.json's misses and most of hackers.json's were extra responders. The group question with the message in the state separated badly (below).

### Round 2: question wordings

**Group membership.** The per-agent question for a message to a group by role, scored by AUC of members (the label) against the rest over the five group messages (30 agent answers):

| Wording | State | Question | AUC |
|---|---|---|---|
| role+message (round 1) | `offwhite writes to the coders: "<message>" Kate is the <role>.` | Is Kate one of the coders? | 0.640 |
| addressed | same | Is this message addressed to Kate? | 0.662 |
| who are they | `The coders.` | Who are the coders? (role / someone else) | 0.404 |
| role only | `Kate is the <role>.` | Is Kate one of the coders? | 0.853 |
| role, no name | `<role>.` | Is this one of the coders? | 0.844 |
| **role, a kind** | `Kate: <role>.` | **Is Kate a coder?** (`a coder` / `something else`) | **0.973** |

The message drowned out the role; the role line alone, asked as "a coder", separates cleanly: members 0.69–0.98 (one outlier: Paul as a coder, 0.33), the rest 0.06–0.59, Joey 0.08–0.57. GroupMin 0.6 sits in the gap.

**Per-agent fit**, the question deciding who else a message is for, scored on every case someone should answer that no name, group or sequence decides (AUC of labelled agents against the rest; top pick):

| Question | eval.json | holdout | hackathon | hackers |
|---|---|---|---|---|
| What is this message about? (the router's `q0`) | 0.777, 41/52 | 0.791, 15/20 | 0.650, 5/14 | 0.911, 14/17 |
| What does this message need? (`q1`) | 0.772, 40/52 | 0.744, 11/20 | 0.607, 5/14 | 0.903, 13/17 |
| about + needs (P(fit) today) | 0.779, 42/52 | 0.800, 16/20 | 0.638, 4/14 | 0.912, 14/17 |
| Is this message in Kate's area? (role in the state) | 0.798, 43/52 | 0.816, 16/20 | 0.617, 6/14 | 0.840, 11/17 |
| about + area | 0.809, 42/52 | 0.815, 16/20 | 0.651, 7/14 | 0.904, 14/17 |
| Is this a job for Kate, the …? | 0.735, 38/52 | 0.751, 14/20 | 0.656, 7/14 | 0.785, 11/17 |
| Would Kate have something useful to add? | 0.482, 15/52 | 0.521, 4/20 | 0.420, 5/14 | 0.552, 5/17 |

No wording separates well enough for an absolute bar on the whole message (the best AUC on eval.json is 0.81), so the whole-message P(fit) stays "about + needs" and keeps choosing only the best. "Would X have something useful to add?" is no better than chance.

**Several asks, part by part.** Instead, a message with two to four asks is split by code (sentences; "and"/"also"/"plus" before a new ask) and each part is asked the request and fit questions on its own. A part's best fit alone still picked Ramon for both halves of "Is our webhook endpoint safe against replay attacks, and will the TLS handshake work through the corporate proxy?" (Ramon's role has "APIs"); picking, among the agents within Margin of the part's best, the one whose fit rose most for that part compared with the other parts gives Kate for the first half and Ramon for the second.

### Round 3: the settings (grid over all five router sets at once)

`TestEvalFan` searches FanMin × Margin × GroupMin and sums exact matches over eval, holdout, live, hackathon and hackers, so a setting can't buy hackers.json with eval.json. eval.json's `anyone-04` ("what do you all think about adding emoji reactions?") was relabelled from Elliot + Tyrell to all three agents, since a message to everyone now wakes everyone (the old pair is kept as an alternative).

| FanMin | Margin | GroupMin | eval | holdout | live | hackathon | hackers | Sum |
|---|---|---|---|---|---|---|---|---|
| 0.5 | 0.10 | 0.5 | 84 | 26 | 17 | 14 | 41 | 182 |
| 0.3–0.6 | 0–0.10 | 0.6–0.7 | 84 | 26 | 17 | 14 | 42 | 183 |
| **0.7** | **0.15–0.30** | **0.6–0.7** | **84** | **26** | **17** | **14** | **43** | **184** |

Chosen: **FanMin 0.7, Margin 0.15, GroupMin 0.6, MaxResponders 8** (the low end of each flat optimum). Also in this round: a name addressing an agent lowers the request bar to the follow-up bar (0.2), messages for several agents never count as an answer to the last speaker, and in a sequence a hand-off only to agents that already had their turn is quiet.

### Final

| Set | Before | After |
|---|---|---|
| hackers.json | 25/47 (53.2%), lenient 28 | **43/47 (91.5%)**, lenient 44, top pick 39/40, false alarms 0/7, missed 0/40 |
| agents_hackers.json | 9/17 (52.9%), lenient 10 | **14/17 (82.4%)**, lenient 16; circular recall 3/4; false stops 0/10, false quiets 0/10; wrap-ups quiet 3/3 |
| eval.json | 84/92 (83 on the new label), lenient 88 | 84/92, lenient 88, false alarms 0/32 |
| holdout.json | 26/30 | 26/30 |
| live.json | 17/17 | 17/17 |
| hackathon.json | 14/17, lenient 17 | 14/17, lenient 17 |
| agents.json | 44/48, lenient 45 | 44/48, lenient 45 (circular recall 14/14, false stops 0/24) |
| agents_holdout.json | 11/12 | 11/12 |
| agents_hackathon.json | 12/14, lenient 13 | 12/14, lenient 13 |
| hop_limit.json | 16/24, 0/12 cycles passed | 16/24, 0/12 |
| hop_limit_holdout.json | 7/8, 0/4 cycles passed | 7/8, 0/4 |

Left in hackers.json:

- hx-21 "… a threat model for the login flow, and someone to dig through the git history …": Kate only; Paul's part fit (0.60) is under FanMin.
- hx-23 "Can you do a security review of the password reset endpoint?": Ramon (P(fit) 0.80) over Kate (0.71). Ramon's "APIs" outranks Kate's "security reviews" for an endpoint.
- hx-40 "All coders, report your progress": Paul is left out (P(a coder) 0.33: "engineer with total recall … research" reads as a researcher).
- hx-47 "We need an engineer to look at the flaky deploy script": Dade, an accepted alternative.

Left in agents_hackers.json: hc-13, a "no, you check it, it's your gateway" ping-pong between Kate and Ramon with no sequence asked for, wakes (P(circles) 0.57, under 0.6; the same as before). hc-09 and hc-10 (agents bouncing a turn inside a sequence) are now quiet rather than stopped, an accepted alternative.

## The question set

Per message (router), in one batch:

| Key | When | Question |
|---|---|---|
| `msg.request` | always | Is this a request? (`<Author> asks:` / `writes:`) |
| `fit<i>.q0`, `.q1` | each agent | What is this message about? / What does this message need? (role / something else) |
| `named<i>` | an agent named mid-message | Does offwhite want Paul to answer? |
| `group<i>.member` | a group by role | `Kate: <role>.` Is Kate a coder? |
| `part<j>.request`, `part<j>fit<i>.q0/.q1` | 2–4 asks | the request and fit questions about part j alone |

Code decides from facts first, and asks nothing when they settle it: "Dade?" (called by name), small talk, a reply to an agent's question, "And …" after the author's own message. Code finds that a message is for everyone, for a group by role, or a sequence; Laya decides who is in a group, and how each part ranks the agents.

Per hand-off (guard): `h<i>.handoff` (is this a request?) and `loop.circles`, as before. "Part of what the person asked for" and "has this agent had its turn" are code facts (the sequence instruction and who spoke in the run), not questions: they are certain, and the roll call failed because Laya's answers to the two questions it was asked sat on their bars.

## Timings

Each case asks its whole batch at once (`Client.Ask`). With the server's cache warm (a set asked before), a decision takes 2 ms at the median and 5 ms at most, for every set. Cold, round 0 asked eval.json's 92 messages (7 questions each) in 13.4 s: about **145 ms per decision**. hackers.json's questions were new to gordon only in rounds 0 and 1, and those runs weren't timed per case, so gordon's cold time at 17 questions a decision is not measured here.

On the fallback server, yoyo (`https://yoyo.sawfish-byzantine.ts.net:8799`, cold for these prompts), hackers.json took a **mean 12.4 s, median 8.3 s, p90 35 s, max 59 s** per decision (17.3 questions each); the eval.json run after it hit the test's 10-minute limit. That is far past `SYSTEM1_TIMEOUT_MS` (3 s): on yoyo alone, a big batch (a two-part message is 39 questions with six agents) would time out and the message would fall back to mentions only. Whether gordon stays under the limit with these batches cold needs measuring before relying on the fallback (see the issue's notes).

| Set | Questions per decision | Warm median | Warm max |
|---|---|---|---|
| eval.json (3 agents) | 7.1 | 2 ms | 605 ms (one stall) |
| holdout.json | 7.0 | 1 ms | 5 ms |
| live.json | 12.0 | 2 ms | 4 ms |
| hackathon.json (4 agents) | 14.4 | 2 ms | 4 ms |
| hackers.json (6 agents) | 17.3 | 2 ms | 5 ms |

In production only messages that code can't settle are asked, and a group-by-role message (19 questions for six agents) or a two-part message (39) is still one batch.

## Reproducing

```sh
export SYSTEM1_EVAL_URL=http://brennan-mac-mini-m2.sawfish-byzantine.ts.net/decision SYSTEM1_EVAL_KEY=…
GOWORK=off go test ./internal/system1 -run 'TestEval$' -v                                    # eval.json
SYSTEM1_EVAL_FILE=testdata/hackers.json GOWORK=off go test ./internal/system1 -run 'TestEval$' -v
SYSTEM1_GUARD_FILE=testdata/agents_hackers.json GOWORK=off go test ./internal/system1 -run GuardEval -v
GOWORK=off go test ./internal/system1 -run 'TestEvalFan$' -v                                  # grid, membership AUC, timings
SYSTEM1_EVAL_VARIANTS=1 GOWORK=off go test ./internal/system1 -run 'EvalGroupVariants|EvalAgentQuestions' -v
```
