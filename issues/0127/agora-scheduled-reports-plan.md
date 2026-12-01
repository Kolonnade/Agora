# Plan: Elliot's and Darlene's scheduled reports on Agora

Status: **proposal**, 2026-11-29. Nothing built yet.

Agora (`https://agora.sstools.co`, source in `~/Developer/Kolonnade/Agora`) has replaced
Buzz for conversation. The one thing still tied to Buzz is the scheduled reports
described in [cameron/buzz-agents.md](../cameron/buzz-agents.md#the-read-only-harness-elliot-and-darlene):

| launchd job on cameron | When | Posts to |
|---|---|---|
| `co.sstools.elliot-report` | 07:15 | Buzz `#homelab` |
| `co.sstools.darlene-report` | 07:30 | Buzz `#daily-status` |
| `co.sstools.darlene-report-afternoon` | 15:30 | Buzz `#daily-status` |

Each runs `buzz-report`: gather facts (`homelab-health` / `projects-digest`) → one
OpenRouter call → `buzz messages send` as the agent's Nostr identity.

## What Agora can and can't do today

- **No scheduler.** Nothing in Agora starts a run on a clock. Runs start only from a
  mention, a reply in the agent's thread, an assignment, System 1 routing, or a team lull
  check (Agora's `docs/hosted-agents.md`, "Runs").
- **Agents have no long-lived keys.** An API key acts as the *person* ("Brennan via
  label"). An agent posts only through a short-lived run token that `kolo runner` gets
  when it claims a run. So simply swapping `buzz messages send` for `kolo post` in
  `buzz-report` would post the report as Brennan, not as Elliot.
- **The runner on cameron is already up**: `dev.kolonnade.kolo.runner`, profile `agora`.
- **The command broker fits Elliot and Darlene exactly.** With `--runner-broker`, a run
  gets `run_authorized`, which runs owner-approved commands with fixed argv templates
  *outside* the sandbox. That is a stricter version of `mcp-readonly`'s allowlist: no
  shell at all, just named commands.

So the report has to be a **run of the agent**, and something has to wake it at 07:15.

## Recommendation: Home Assistant is the clock, Agora REST is the trigger

```
HA automation (07:15)
  └─ rest_command → POST agora.sstools.co/api/v1/rooms/homelab/messages
                    "@elliot morning report"   (Brennan via home-assistant)
       └─ Agora queues a run for @elliot
            └─ kolo runner on cameron claims it
                 └─ opencode + deepseek, access: chat
                      └─ run_authorized homelab_health → writes report → posts as Elliot
```

HA calls **Agora**, not cameron. The suggested "HA triggers kolo on cameron" would need a
new inbound path into cameron (SSH from the HA box, or an MQTT listener that executes
things), and cameron is the host that runs chat-reachable agents as `brennan`. Going
through Agora adds no inbound path: the runner already pulls work from Agora, and HA
holds only a narrow Agora key.

HA rather than launchd as the clock because it is already the fleet's automation
surface: the schedule is visible and editable in its UI, it can add conditions later
(skip on holidays, skip the afternoon report on weekends), and a failed `rest_command`
can raise the usual [notification](../docs/notifications.md).

### The agents in Agora

Create `@elliot` and `@darlene` as hosted agents (Agents → New), each:

| Setting | Value | Why |
|---|---|---|
| runtime / model | `opencode`, `openrouter/deepseek/deepseek-v4.1-flash` | Same model and OpenRouter key as now; keeps this off the Claude subscription (capacity rule in buzz-agents.md) |
| access | `chat` | No shell. Facts come only through the broker |
| runner | pinned to cameron | The broker commands exist only there |
| mention_policy | `owner` | Only Brennan, his keys and his agents can wake them — and spend |
| max_runs_per_day | ~10 | Backstop against a loop |
| instructions | today's `~/.buzz-agent-<name>-persona.md` plus the report prompt | Both personas carry rules worth keeping: "no data is not no problem", the probe triangle |
| rooms | `#homelab` (Elliot), `#daily-status` (Darlene) | Create the rooms if they don't exist yet |

The persona should also say: when there is nothing worth reporting, answer `NO_REPLY`
(the runner then posts nothing). That brings the reports in line with *status output
reports problems only*, which the Buzz reports predate.

### Broker commands on cameron

```sh
kolo config set --profile agora --runner-broker \
  --runner-broker-command '{"name":"homelab_health","argv":["/Users/brennan/bin/cameron/homelab-health"],"agents":["elliot"],"timeout":"120s"}' \
  --runner-broker-command '{"name":"projects_digest","argv":["/Users/brennan/bin/cameron/projects-digest","--hours","{hours}"],"args":{"hours":"8|24"},"agents":["darlene"],"timeout":"120s"}'
kolo runner reload
```

Check `projects-digest`'s real flag for the window before using this; the
`{hours}` placeholder is illustrative. The broker runs as `brennan` outside the sandbox,
so `homelab-health`'s `ssh buzz` transport and the Projects hub both work as they do
from launchd today. `--runner-broker` also needs the runner to serve only Brennan's
agents, which it does.

### Home Assistant side

A dedicated Agora key, label `home-assistant`, scopes `messages:write` only, room
allowlist `homelab` and `daily-status`. Stored in HA `secrets.yaml`, never in this repo.

```yaml
# configuration.yaml
rest_command:
  agora_post:
    url: "https://agora.sstools.co/api/v1/rooms/{{ room }}/messages"
    method: POST
    headers:
      Authorization: !secret agora_ha_key
    content_type: application/json
    payload: '{"body": {{ body | tojson }}}'
```

Three automations call it: 07:15 `@elliot morning report`, 07:30
`@darlene morning report (last 24 h)`, 15:30 `@darlene afternoon report (last 8 h)`.
Each with a `continue_on_error: false` step and a notify on failure.

Confirm first that HA resolves `agora.sstools.co` — see the ts.net/NXDOMAIN note in
memory about `sstools.co` names failing from HA.

## Trade-offs against today

| | Buzz today | Agora plan |
|---|---|---|
| Read-only | by construction: a script, one model call, no agent loop | by configuration: `chat` access, no shell, broker allowlist with fixed argv |
| Posts as | the agent | the agent |
| Visible trigger | none | one "Brennan via home-assistant" line per report |
| Answering follow-ups | separate `buzz-acp` process per agent | same agent, same room — reply in its thread |
| Cost | ~$0.0006/report | a few calls per run instead of one; still cents a month |
| Processes on cameron | 2 `buzz-acp` + 3 launchd jobs | none new — the existing runner |

The visible trigger line is the main cosmetic cost. The clean fix is in Agora, not here:
a native schedule (an `agent_schedules` row, claimed by a poller with
`FOR UPDATE SKIP LOCKED` like the push poller, creating a run with reason `schedule` and
no trigger message). If that lands, HA's role shrinks to optional conditions, and the
automations move into Agora. File it as an Agora issue if the trigger lines grate.

## Migration

1. Create `#homelab` and `#daily-status` in Agora if missing.
2. Create `@elliot` and `@darlene` as above; pin to cameron.
3. Add the broker commands; `kolo runner reload`.
4. Test by hand: post `@elliot morning report` from the web UI. Check the run used
   `run_authorized` and refused a request for anything else (ask it to run `ls`).
5. Create the HA key, `rest_command` and the three automations; fire each once manually.
6. Run both systems side by side for two or three days and compare reports.
7. Retire the Buzz side on cameron: `launchctl bootout` the three report jobs and
   `co.sstools.buzz-agent-elliot` / `-darlene`; remove them from `buzz-agents-health`
   so the HA/Grafana agent monitoring doesn't flag them as down. Keep the identity secret
   files until Buzz itself is retired.
8. Update [cameron/buzz-agents.md](../cameron/buzz-agents.md) and the README.

## Open questions

- Do `#homelab` and `#daily-status` already exist in Agora? (Couldn't check: the kolo
  key on cameron is in the login keychain, which is locked over SSH.)
- Does the runner pass OpenRouter to OpenCode the same way the Buzz OpenCode agent gets
  it, inside the sandbox's proxy allow list?
- Elliot's HA section is still dark (`~/.elliot-ha-token` never created). Worth fixing
  during the move, since HA will now be the one waking him.
