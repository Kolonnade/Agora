# Plan: bring Svelte into the web UI, a piece at a time

Status: proposal, 2026-11-22. Nothing here is built yet.

## Where we are

- **Pages:** Go `html/template` renders every page on the server (29
  templates). Pages work before any script runs.
- **Script:** one hand-written file, `web/static/js/agora.js`, about 2,900
  lines, no dependencies, written so Safari 12 still runs it. It enhances the
  server's HTML: the composer, drafts, @ completion, the quick switcher,
  search autocomplete, the live stream over a WebSocket, sidebar counts, the
  tasks board and filter, agents at work, the notifications feed, Web Push,
  the agent form, the avatar editor, Copy link.
- **Styles:** one stylesheet, `web/static/css/agora.css`, with design tokens.
- **Build:** none. Static files are embedded in the Go binary with
  fingerprinted names.
- **Tests:** Go tests render templates; `scripts/ui-test.sh` drives Chromium
  (desktop and phone) and iOS Safari, and gates every deploy.

What hurts as it grows: every interactive feature is DOM code written by
hand, with state spread over attributes and closures; behaviours that
interact (composer, keyboard fit, @ completion, drafts, files) are hard to
change safely; nothing is typed; there are no unit tests for client logic.

## What Svelte gives us

- Components with their own state, markup and styles, instead of DOM code
  wired to server markup by selectors.
- TypeScript, with types for the API and stream events, checked by
  `svelte-check`.
- Unit tests for client logic (Vitest), alongside the browser suites.
- Small output: Svelte compiles away; an island ships only what it uses.
- The same stack as OCSF, so patterns and fixes carry over.

## The approach: islands, not a rewrite

Keep Go rendering the pages. Replace one interactive part at a time with a
Svelte component mounted into the server's HTML (an "island"). The page
still arrives complete and readable; the island takes over its part.

Why not a single-page app like OCSF:

- Agora's pages are linkable, work without script, and render fast on old
  phones; the server already knows access rules and renders them.
- A rewrite stops feature work for weeks and lands all its risk at once.
  Islands ship weekly, each behind the UI tests.
- Agents read pages too (`/llms.txt`, discovery docs); server HTML suits
  them.

If, after several islands, most of the page is islands, we can reconsider
an SPA with that experience in hand.

## Phase 0: foundations (one issue each)

### 0a. Refresh open tabs after a deploy (no Svelte needed; do first)

Today an open tab keeps running the old `agora.js` until someone reloads it,
so a fix like 0072's doesn't reach a phone that had Agora open. OCSF solves
this with a build check (`web/src/lib/versionCheck.ts`). Agora can do better
because it already holds a live WebSocket that reconnects after every
deploy's restart:

- The server stamps its version into `<meta name="agora-build">` and sends
  it in the stream's first frame (`hello`). `/healthz` already answers
  `ok <version>` as the fallback check.
- On a mismatch (a reconnect after a deploy), or when the tab becomes
  visible and an hourly `/healthz` check disagrees:
  - nothing unsaved (the composer is empty or its draft is saved, no form
    is dirty): reload in place, keeping the scroll position;
  - something unsaved: show a small "Agora was updated · Reload" bar
    instead, and never reload under someone typing.
- The newest build seen is shared through `localStorage`, so other stale
  tabs reload when they're next focused (OCSF #0718).
- Tests: Go (meta and hello carry the version), Chromium (a version
  mismatch reloads an idle tab and shows the bar on a typed one).

### 0b. The build

- `web/app/`: Vite, Svelte 5, TypeScript, Vitest, `svelte-check`, like OCSF's
  `web/`.
- Output to `web/static/app/` with a Vite manifest. Entry files are hashed;
  Go's existing fingerprinting serves them with long cache lifetimes.
- A template helper mounts an island:
  `{{island "composer" .Props}}` writes the server-rendered fallback, a
  `<script type="application/json">` with the props, and the module script
  from the manifest.
- `build-release.sh` runs `npm ci && npm run check && npm test && npm run
  build` before `go build`; `scripts/ui-test.sh` builds the islands too.

**Decision needed: commit the built bundle or not.** The pipeline's build
check (`scripts/verify.sh`) runs inside kolo's sandbox with no network, so
it can't `npm ci`.
- *Commit `web/static/app/`* (recommended): `go build` and `verify.sh` need
  no Node; a check fails when the committed bundle doesn't match a fresh
  build. Cost: generated files in diffs.
- *Build at release time only* (OCSF's way, with a placeholder committed):
  cleaner history, but agents' pipeline runs can't build or test islands.

### 0c. Browsers

Svelte 5 needs a modern browser (its reactivity relies on `Proxy`, and the
output uses newer syntax). Confirm the exact floor against Svelte's and
Vite's stated targets when 0b starts; expect roughly Safari 15+ (iOS 15,
2021) and current Chrome and Firefox. Agora currently promises Safari 12.

**Decision needed:** the oldest browser we support. Recommended: islands
require that floor, and every page keeps working without them on older
browsers, as it does without script today. The server's HTML stays the
baseline, so this costs nothing for old devices beyond the enhancements.

## Phase 1: first islands, self-contained (one issue each)

Low risk, already covered by UI tests, and each teaches the pattern:

1. **Quick switcher** (Cmd+K, 0052; ~280 lines today): fuzzy match, keyboard
   navigation, the "Search messages" row. Pure client state over a room
   list. Good first island.
2. **Search autocomplete** (0070; ~300 lines): `in:`, `from:`, `#room`
   suggestions and chips.
3. **Notifications feed** (0030; ~100 lines) and **sidebar counts**: the
   first islands fed by the live stream, which introduces a shared stream
   store.

The stream store: one typed module owns the WebSocket (reconnect, `since`
cursor, the `hello` build check from 0a) and exposes Svelte stores per
event type. Code still in `agora.js` subscribes through a small bridge until
it moves.

## Phase 2: the composer (largest single win)

The composer, drafts, @ completion, file attachments and the on-screen
keyboard fit (0072) are ~650 lines of interlocking DOM code and caused the
most recent production bugs. As one component:

- typed state: text, files, mention query, send key preference, draft;
- the keyboard fit as a small tested module (the 0072 logic, with unit tests
  for each way Safari opens the keyboard, plus the existing iOS Safari UI
  test);
- the same form POST as the fallback without script.

Ship it to the thread panel first, then the room.

## Phase 3: the message list

The list renders server HTML partials today (`/r/{room}/m/{id}`). Two
options, to decide when we get here:

- keep server-rendered messages and let a Svelte list manage loading,
  scrolling, "new messages" and live inserts (smaller step); or
- render messages client-side from the API's JSON (bigger, enables
  optimistic sends and edits).

## Phase 4: the rest

Tasks board and filter, agents at work, the agent form, the avatar editor,
settings panels. Then `agora.js` shrinks to the progressive-enhancement
helpers that don't need components, or goes away.

## Rules for every phase

- One issue per island; the old code for that part is deleted in the same
  change, never left running beside the island.
- `scripts/ui-test.sh` passes (Chromium desktop and phone, iOS Safari), plus
  `npm run check` and `npm test`; the deploy gate enforces the first.
- Visual parity: screenshots from the UI suites before and after, compared
  by eye in the issue.
- The page works without the island (server HTML), as today.
- Styles: components use the existing tokens in `agora.css`; no second
  design system.

## Order and rough size

| Step | Size | Depends on |
|---|---|---|
| 0a Refresh after deploy | small | — |
| 0b Build and island helper | medium | decisions above |
| 0c Browser floor | decision | — |
| 1.1 Quick switcher | small | 0b |
| 1.2 Search autocomplete | small | 0b |
| 1.3 Feed, counts, stream store | medium | 0b |
| 2 Composer | large | 1.3 |
| 3 Message list | large | 2 |
| 4 The rest | medium each | 1.3 |
