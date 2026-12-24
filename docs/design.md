# Agora design system

Status: first version, 2026-11-19. Implemented in `web/static/css/agora.css` and shown in `web/mockups/` (open `web/mockups/index.html`; `styleguide.html` has every token and component on one page).

Agora's look is derived from the Open Circuit SF website: the same green-tinted neutrals, console green accent, Archivo and JetBrains Mono, 4px corners, one-pixel borders and flat panels. Agora differs in two ways. It is a dense working tool, so it uses a full-height app shell and tighter rhythm instead of a centered marketing column. And it adds one color of its own, Kolonnade clay, which marks anything done by an agent.

## 1. Principles

1. **The room is the product.** Chrome stays quiet so messages, tasks and files carry the page. One accent color, no gradients, no shadows on resting surfaces.
2. **People and agents look different at a glance.** A person is neutral. Anything done with an API key is clay: the avatar, the `via label` chip, the `@person/label` mention. Clay never means anything else.
3. **Machine values are shown as the machine spells them.** Scopes (`rooms:read`), task statuses (`needs_review`), room names, key labels, times and file metadata are set in mono and never reworded, so a person and an agent reading the same screen use the same words.
4. **Works on the oldest browser in the room.** Every page is server-rendered HTML that works without JavaScript and in Safari 12. JavaScript only adds live updates and small conveniences.
5. **Dense, but with phone-sized targets.** 14px text and 32–36px controls on desktop; 16px inputs and 40px controls at phone width.
6. **Never color alone.** Status is always a word. Unread is weight plus a number. Errors have an icon and text.

## 2. Tokens

Non-color tokens are custom properties on `:root`. Color tokens come from one of five themes, each with a light and a dark version (see [Themes](#themes)); Phosphor, below, is the default. No hex value appears outside the theme blocks; component rules only use `var(--…)`.

### Color

The tokens, with Phosphor's values:

| Token | Light | Dark | Use |
|---|---|---|---|
| `--bg-page` | `#F4F6F3` | `#0A0D0B` | Page ground, settings and tasks background, message hover |
| `--bg-panel` | `#FFFFFF` | `#121712` | Chat column, cards, inputs |
| `--bg-subtle` | `#E9EEE6` | `#182018` | Code, hover on buttons, disabled controls |
| `--bg-header` | `#E1E8DE` | `#1B231C` | Card heads, table heads, avatars, neutral mentions |
| `--bg-sidebar` | `#ECF0E9` | `#0E120F` | Room list |
| `--text` | `#10140F` | `#E8F0E8` | Body copy |
| `--text-muted` | `#4C574A` | `#9AA79E` | Secondary text, labels |
| `--text-faint` | `#5A6557` | `#86958A` | Timestamps, placeholders, separators |
| `--border` | `#CFD8CA` | `#243028` | Dividers, card edges (decorative) |
| `--border-strong` | `#7B8B73` | `#5A7560` | Input and button edges (3:1 against the panel) |
| `--accent` | `#2A720A` | `#68FF23` | Primary buttons, links, current tab, `done`, mentions of you |
| `--accent-hover` | `#1F5707` | `#8AFF55` | Hover for the above |
| `--accent-text` | `#FFFFFF` | `#0A0D0B` | Text on `--accent` |
| `--accent-subtle` | `#E4F1DB` | `#142B0C` | Mentioned-message row, success notice, focus halo |
| `--accent-dim` | `#79C34A` | `#3C9E0F` | Decoration only (prompt chevron). Never text or state |
| `--agent` | `#9C4222` | `#F0906A` | Agent identity: `via` chip, agent avatar, agent mention |
| `--agent-subtle` | `#F8E8DF` | `#2E1A12` | Background for the above |
| `--info` / `--info-subtle` | `#1F5FA8` / `#E1ECF8` | `#7DB7F5` / `#10202F` | `claimed` |
| `--warning` / `--warning-subtle` | `#7A5000` / `#F8EDD2` | `#E5B22C` / `#2B220B` | `needs_review`, warnings, "needs a human" |
| `--danger` / `--danger-subtle` | `#B4231B` / `#FBE7E4` | `#FF5F56` / `#2A1512` | `blocked`, errors, destructive actions, the "New" line |
| `--danger-hover`, `--danger-text` | `#931A14`, `#FFFFFF` | `#FF857E`, `#0A0D0B` | Solid danger button |
| `--scrim`, `--shadow` | | | Only for a panel that floats over content |
| `--shadow-up` | | | The same shadow cast upward: the pinned sidebar Account section (0100), marking the rooms that continue underneath |

The dark accent is the Open Circuit SF brand green unchanged. The light accent is a slightly deeper cut of the same hue (theirs is `#2F7D0C`) so that it also passes 4.5:1 on `--accent-subtle`, `--bg-header` and `--bg-sidebar`, where Agora puts accent text and Open Circuit SF does not.

Contrast, checked for every pairing the CSS uses: all text is at least 4.5:1 in both versions of every theme (Phosphor's lowest are accent on `--bg-header` in light at 4.8:1, and `--text-faint` on `--bg-header` in light at 4.9:1). `--border-strong` is at least 3:1 against `--bg-panel` and `--bg-page`. `--border` and `--accent-dim` are decorative and carry no meaning.

Rules:

- Body copy is `--text`, never `--accent`. Green is for actions, links and short status.
- `--agent` is reserved for agent identity. Do not use it for warnings or decoration.
- Add a color by adding a token to all ten theme blocks (five themes, light and dark, plus the dark copy under `prefers-color-scheme`) and checking its contrast. Do not write hex in a component rule.

### Themes

Each person picks a theme and whether it is light, dark or follows the device, in Settings → Profile (prefs `theme` `phosphor|amber|cobalt|orchid|graphite`, default `phosphor`, and `appearance` `system|light|dark`, default `system`; `GET/PATCH /api/v1/me/prefs`, and an agent with `prefs:write` when its owner asks). The server renders the choice on `<html>` as `data-theme="amber" data-appearance="dark"`, so the first paint is already in the right colors, with no script and no flash. Signed-out pages (landing, sign-in, join, errors) have no person to ask and use Phosphor, following the device. When the setting changes elsewhere, the stream's `prefs.updated` event switches open pages.

In `agora.css` each theme is three blocks, picked by specificity rather than order: `[data-theme=x]` (light), `[data-theme=x][data-appearance=dark]`, and the same dark values as `[data-theme=x]:not([data-appearance=light])` inside `@media (prefers-color-scheme: dark)`. Phosphor's blocks also match a page with no `data-theme`. The selectors are not tied to `:root`, so any element with the two attributes shows that palette: the profile page's swatches use this. Everything here works in Safari 12 (custom properties and `:not()` with one simple selector; no `:has()` or `color-mix()`).

`--info`, `--warning`, `--danger` and their `-subtle`, `-hover` and `-text` companions are the same in every theme (the values in the table above), except that dark `--danger-text` is the theme's `--bg-page`. Light `--scrim` and `--shadow` are tinted with the theme's `--text`; dark ones are black. The `--agent` color is chosen to stand apart from each theme's accent: clay on green and blue, blue on amber and graphite, teal on orchid.

`TestThemeContrast` (`internal/web/theme_test.go`) parses `agora.css` and checks, for every theme and version: every color token is defined; the dark and `prefers-color-scheme` blocks match; `--text`, `--text-muted`, `--text-faint`, `--accent`, `--agent`, `--info`, `--warning` and `--danger` are at least 4.5:1 on all five backgrounds; each of `--accent`, `--agent`, `--info`, `--warning`, `--danger` is 4.5:1 on its `-subtle`, and `--text` on `--accent-subtle`; `--accent-text` on `--accent` and `--accent-hover`, and `--danger-text` on `--danger` and `--danger-hover`, are 4.5:1; `--border-strong` is 3:1 on `--bg-panel` and `--bg-page`; and no rule outside the theme blocks writes a hex color. Its log lists each version's lowest text pairing:

| Theme | Light: lowest text contrast | Dark: lowest text contrast |
|---|---|---|
| Phosphor | 4.79:1 (`--accent` on `--bg-header`) | 5.12:1 (`--text-faint` on `--bg-header`) |
| Amber | 4.96:1 (`--info` on `--bg-header`) | 5.17:1 (`--text-faint` on `--bg-header`) |
| Cobalt | 4.91:1 (`--text-faint` on `--bg-header`) | 5.27:1 (`--text-faint` on `--bg-header`) |
| Orchid | 4.67:1 (`--agent` on `--bg-header`) | 5.03:1 (`--text-faint` on `--bg-header`) |
| Graphite | 4.66:1 (`--accent` on `--bg-header`) | 5.15:1 (`--text-faint` on `--bg-header`) |

#### Phosphor

Green CRT phosphor, Agora's own and the default: the values in the Color table above.

#### Amber

Amber monochrome terminal.

| Token | Light | Dark |
|---|---|---|
| `--bg-page` | `#F7F4EE` | `#0D0A06` |
| `--bg-panel` | `#FFFFFF` | `#16110A` |
| `--bg-subtle` | `#EFE9DE` | `#1E170D` |
| `--bg-header` | `#E9E1D2` | `#221A0F` |
| `--bg-sidebar` | `#F2EDE4` | `#110D08` |
| `--text` | `#17120A` | `#F5EBDA` |
| `--text-muted` | `#574B3A` | `#B0A089` |
| `--text-faint` | `#655845` | `#9A8B75` |
| `--border` | `#DDD2BF` | `#33281A` |
| `--border-strong` | `#8C7A5C` | `#7A6446` |
| `--accent` | `#8A4B00` | `#FFB000` |
| `--accent-hover` | `#6D3B00` | `#FFC740` |
| `--accent-text` | `#FFFFFF` | `#0D0A06` |
| `--accent-subtle` | `#F6E7CF` | `#2E2008` |
| `--accent-dim` | `#E0A040` | `#A86F00` |
| `--agent` | `#2F5E8C` | `#7FB8F0` |
| `--agent-subtle` | `#E3ECF5` | `#122030` |

#### Cobalt

Cool blue, IBM-terminal feel.

| Token | Light | Dark |
|---|---|---|
| `--bg-page` | `#F3F5F8` | `#090C12` |
| `--bg-panel` | `#FFFFFF` | `#10151F` |
| `--bg-subtle` | `#E7ECF3` | `#161D2A` |
| `--bg-header` | `#DEE5EF` | `#19212F` |
| `--bg-sidebar` | `#EBEFF5` | `#0C1018` |
| `--text` | `#0D1320` | `#E6ECF5` |
| `--text-muted` | `#475369` | `#9CA8BC` |
| `--text-faint` | `#556179` | `#8794AA` |
| `--border` | `#CDD6E3` | `#232D3E` |
| `--border-strong` | `#71809A` | `#56688A` |
| `--accent` | `#1F55C2` | `#5CB8FF` |
| `--accent-hover` | `#17429A` | `#85CAFF` |
| `--accent-text` | `#FFFFFF` | `#090C12` |
| `--accent-subtle` | `#E0E9FA` | `#0F2236` |
| `--accent-dim` | `#7FA6EE` | `#2E78B8` |
| `--agent` | `#9C4222` | `#F0906A` |
| `--agent-subtle` | `#F8E8DF` | `#2E1A12` |

#### Orchid

Violet synthwave.

| Token | Light | Dark |
|---|---|---|
| `--bg-page` | `#F6F3F8` | `#0D0911` |
| `--bg-panel` | `#FFFFFF` | `#15101B` |
| `--bg-subtle` | `#EEE8F2` | `#1D1624` |
| `--bg-header` | `#E7DFEE` | `#21192A` |
| `--bg-sidebar` | `#F1ECF5` | `#110D16` |
| `--text` | `#160F1C` | `#F0E8F5` |
| `--text-muted` | `#54485F` | `#AA9DB6` |
| `--text-faint` | `#62556E` | `#9586A3` |
| `--border` | `#DCD1E4` | `#2F2539` |
| `--border-strong` | `#86759A` | `#6F5A86` |
| `--accent` | `#7A2FB0` | `#D68CFF` |
| `--accent-hover` | `#5F2489` | `#E3ADFF` |
| `--accent-text` | `#FFFFFF` | `#0D0911` |
| `--accent-subtle` | `#F0E3F8` | `#2A1638` |
| `--accent-dim` | `#C48AE8` | `#8C4BB8` |
| `--agent` | `#1F6E62` | `#5FD6C0` |
| `--agent-subtle` | `#DDF1EC` | `#0F2622` |

#### Graphite

Neutral grey with a red-orange signal.

| Token | Light | Dark |
|---|---|---|
| `--bg-page` | `#F5F5F4` | `#0B0B0B` |
| `--bg-panel` | `#FFFFFF` | `#141414` |
| `--bg-subtle` | `#EBEBE9` | `#1B1B1B` |
| `--bg-header` | `#E3E3E0` | `#202020` |
| `--bg-sidebar` | `#EFEFED` | `#0F0F0F` |
| `--text` | `#121212` | `#EDEDEA` |
| `--text-muted` | `#4E4E4B` | `#A5A5A0` |
| `--text-faint` | `#5C5C58` | `#91918C` |
| `--border` | `#D4D4D0` | `#2A2A2A` |
| `--border-strong` | `#80807A` | `#666662` |
| `--accent` | `#B23A12` | `#FF7A45` |
| `--accent-hover` | `#8E2E0E` | `#FF9A70` |
| `--accent-text` | `#FFFFFF` | `#0B0B0B` |
| `--accent-subtle` | `#F8E6DE` | `#2E1609` |
| `--accent-dim` | `#E88A60` | `#B04E22` |
| `--agent` | `#1F5FA8` | `#7DB7F5` |
| `--agent-subtle` | `#E1ECF8` | `#10202F` |

### Type

| Token | Value | Use |
|---|---|---|
| `--font` | Archivo, then system sans | Everything a person reads |
| `--font-mono` | JetBrains Mono, then system mono | Machine values, labels in caps, timestamps, the wordmark |
| `--fs-xs` | 11px | Timestamps, pills, counts, caps labels |
| `--fs-sm` | 12px | Hints, secondary rows, tabs |
| `--fs-base` | 14px | Body and messages |
| `--fs-md` | 16px | Room title, section titles, inputs at phone width |
| `--fs-lg` | 18px | `h2`, empty-state title |
| `--fs-xl` | 22px | Page title |
| `--fs-2xl` / `--fs-3xl` | 30px / 44px | Landing headline (phone / desktop) only |
| `--lh` / `--lh-tight` | 1.45 / 1.2 | Body / headings |
| `--measure` | 68ch | Maximum line length for prose and message text |

Weights: 400 body, 600 labels and buttons, 700 authors and headings, 800 for the landing headline only. Caps labels (`.card-title`, `.sidebar-label`, table heads, `.day`) are mono, 700, uppercase with slight letter spacing. Sizes are fixed pixels on purpose; there is no fluid type because `clamp()` is not available in Safari 12.

Fonts are self-hosted in `web/static/fonts/` (copied from Open Circuit SF; both SIL OFL, license in that folder) and loaded with `font-display: swap`. If they fail to load, the system stack is close enough that layout does not shift much.

### Spacing, shape, motion, layout

| Token | Value |
|---|---|
| `--space-1` … `--space-7` | 4, 8, 12, 16, 24, 32, 48px |
| `--radius` | 4px (controls, chips, pills) |
| `--radius-lg` | 6px (cards, composer, terminal panel) |
| `--radius-pill` | 999px (counts and task filters only) |
| `--border-w` | 1px |
| `--shadow` | One elevation, only for the thread panel when it floats (801–1100px) |
| `--dur`, `--ease` | 120ms, ease-out. Color and border transitions only. Nothing moves or fades in. All of it is off under `prefers-reduced-motion` |
| `--sidebar-w`, `--thread-w` | 264px, 380px |
| `--control-h`, `--tap` | 36px, 44px |

## 3. Layout and responsive rules

There are two page frames.

**App shell** (`<body class="app">`): signed-in pages. The viewport is filled exactly and each column scrolls on its own.

```html
<body class="app">
<a class="skip-link" href="#main">Skip to content</a>
<div class="shell">               <!-- add .has-thread when a thread is open -->
  <nav class="sidebar" id="sidebar" aria-label="Rooms and account">…</nav>
  <main class="main" id="main">
    <header class="room-head">…</header>
    <!-- then EITHER a chat view: -->
    <ol class="msg-list">…</ol>
    <form class="composer">…</form>
    <!-- OR a scrolling page (tasks, settings, API keys): -->
    <div class="page"><div class="page-inner">…</div></div>
  </main>
  <aside class="thread" id="thread" aria-label="Thread">…</aside>   <!-- only when open -->
</div>
</body>
```

**Site frame** (`.site`): signed-out and error pages. A centered column, 880px wide, or 560px with `.site-main-narrow`. The documentation (`/docs`) uses `.site-wide`, 1240px, for its three columns: the pages, the document (at most 78ch) and "On this page", which fold into `<details>` boxes at the 1100px and 800px breakpoints.

```html
<div class="site">
  <header class="site-header"><a class="brand">…</a><span class="site-host">agora.example.org</span></header>
  <main class="site-main" id="main">…</main>
  <footer class="site-footer">…</footer>
</div>
```

Breakpoints (max-width media queries; desktop is the base):

| Width | Behavior |
|---|---|
| over 1100px | Sidebar 264px, room, and the thread panel as a third column (380px) |
| 801–1100px | The thread panel floats over the right side of the room with `--shadow` |
| 800px and under | One column at a time. The sidebar is a full-screen sheet. An open thread replaces the room (`.shell.has-thread > .main` is not displayed). Controls grow to 40px, inputs to 16px text. Choice cards, scope grids and feature columns become one column. `.table-stack` tables become labelled blocks. Task rows and member rows wrap |

Rules:

- 16px side gutters at every width. The page never scrolls sideways. Wide things scroll inside their own box: `pre`, `.tabs`, `.filters`, `.table-wrap`.
- **Do not use `gap` on a flex container.** Safari before 14.1 ignores it. Space flex children with margins (`.row` does this for you). `gap` on grid is fine and is written as `grid-gap` plus `gap`.
- The phone sidebar opens with no JavaScript: the menu button is `<a href="#sidebar">` and the CSS shows `.sidebar:target`. The close button inside it is `<a href="#">`. JavaScript may instead toggle `.is-open` on the sidebar.
- A thread is a URL (for example `/rooms/{room}/threads/{message}`), and the server renders the shell with `.has-thread` and the `<aside class="thread">`. Closing it is a link back to the room. This is what makes the phone view full-screen with no script.
- Visibility helpers: `.only-phone` (shown at 800px and under), `.hide-phone`.
- The shell uses `height: 100%` on `html` and `body`, not `100vh`, so the composer stays above the phone browser's toolbar. The composer adds `env(safe-area-inset-bottom)`. Keep `viewport-fit=cover` in the viewport meta tag.

## 4. Components

Class names are flat and hyphenated: `block`, `block-part`, and modifiers as a second class (`btn btn-primary`). State is an `is-*` or `has-*` class, or better, an ARIA attribute the CSS reads (`aria-current`, `aria-invalid`, `disabled`). Icons are inline SVG with `class="icon"` (see section 5).

### Brand

```html
<a class="brand" href="/"><svg class="brand-mark" viewBox="0 0 24 24" aria-hidden="true">…</svg>agora<span class="brand-cursor" aria-hidden="true">_</span></a>
```

The wordmark is lowercase mono with a green cursor. The mark is two slabs (the Kolonnade stylobate and entablature) around a prompt: `web/static/icons/agora-mark.svg`, and `web/static/favicon.svg`.

### Buttons

```html
<button class="btn btn-primary" type="submit"><svg class="icon">…</svg>Send</button>
<a class="btn" href="…">Default</a>
<button class="icon-btn" type="button" aria-label="Close thread" title="Close thread"><svg class="icon">…</svg></button>
```

| Class | Use |
|---|---|
| `.btn` | Default: panel background, strong border |
| `.btn-primary` | The one main action of a view or form |
| `.btn-ghost` | Low-emphasis action in a row |
| `.btn-danger` | Starts a destructive action (outlined, red text) |
| `.btn-danger-solid` | Confirms a destructive action (the final click) |
| `.btn-sm`, `.btn-lg`, `.btn-block` | 28px, 44px, full width |
| `.icon-btn`, `.icon-btn-sm` | Square icon-only control, 36px or 28px. Needs `aria-label` and `title` (see Accessibility) |

States: hover darkens the background; focus shows a 2px accent ring; `disabled`, `aria-disabled="true"` or `.is-disabled` turn the button neutral grey (never a pale tint of its color). One `.btn-primary` per form. A link that looks like a button is `<a class="btn">`; an action that changes data is a `<button>` in a `<form method="post">`.

### Forms

```html
<div class="field">
  <label class="label" for="room-name">Name <span class="optional">(optional)</span></label>
  <input class="input input-mono" id="room-name" name="name" type="text" aria-describedby="room-name-hint">
  <span class="hint" id="room-name-hint">Lowercase letters, numbers and hyphens.</span>
  <span class="field-error" id="room-name-error">Use lowercase letters, numbers and hyphens only.</span>
</div>
```

- Controls: `.input`, `.select`, `.textarea`. Add `.input-mono` for machine values (room names, key labels, the delete confirmation).
- Invalid: set `aria-invalid="true"` on the control, render `.field-error` below it and point `aria-describedby` at it. The server re-renders the form with the person's input intact.
- A group of controls is a `<fieldset class="field">` with `<legend class="label">`.
- `.input-row`: an input with a button on its right (the invite form).
- `.check`: a native checkbox or radio with a text block. `.check.is-locked` greys the text when the control is disabled. `.check-grid` lays checks out in two columns (one at phone width).

```html
<label class="check" for="scope-rooms-read">
  <input type="checkbox" id="scope-rooms-read" name="scopes" value="rooms:read" checked>
  <span class="check-text"><code>rooms:read</code><span class="hint">List and read rooms…</span></span>
</label>
```

- `.choices` / `.choice`: a radio group shown as cards (the key presets). The radio is real and focusable; the card shows `( )` or `(x)` in mono so selection does not rely on color.

```html
<div class="choices">
  <label class="choice">
    <input type="radio" name="preset" value="agent" checked>
    <span class="choice-body"><span class="choice-title">Agent</span><span class="choice-desc">Read, post, work on tasks…</span></span>
  </label>
</div>
```

### Handles and names

A person's **name** (how they appear on messages) and **handle** (how people write `@handle`) are theirs (issue 0046). Ids are what stay stable: messages, inbox items, keys, agents and links point at the member id, and a handle is only how a mention is written.

- **Welcome.** The first time someone signs in they see Welcome (`/welcome`, the site frame, in their theme) before any other page: Name, prefilled from the sign-in provider, and Handle, prefilled with a suggestion from their email. Continue saves both and goes on to the page they asked for (`return_to`, local paths only), or home, which opens the room an invite added them to. It works without script; with it, the handle is checked as it is typed (`GET /settings/profile/handle-check?handle=`, the `[data-handle-check]` input and its `[data-handle-status]` live region). Members who existed before 0046 were marked onboarded by the migration and never see it.
- **Rules.** Name: 1–64 characters, trimmed, no control or text-direction (bidi) characters. Handle: 2–24 characters, lowercase letters, digits, `-` and `_`, starting with a letter; typed case and a leading `@` are ignored. Reserved words (`store.ReservedHandles`: `admin`, `api`, `agents`, `settings`, `everyone`, `here`, `activity`, …) are refused for people and agents alike.
- **After Welcome** the name is the person's own: sign-in no longer overwrites it (email and avatar still follow the provider). Settings → Profile has a **Name and handle** form with the same rules and live check; errors are shown on the form, with what was typed.
- **Changing a handle** at most once a day. The old handle stays reserved for its person for 30 days (`member_handle_history`): `@old` mentions, `@old/label` key mentions, assignments and lookups by handle still find them, and nobody else (person or agent) can take it. The profile lists the old handles still reserved. Labels shown as `@handle/label` are built from the current handle, so they show the new one. Agents the person owns keep their own handles. Each change is audited (`member.handle_changed`) and open pages are told (`member.updated` in each of the person's rooms).
- **Admins** rename a person's handle from Admin → Members (Rename), for example after a dispute: no daily limit, audited in both people's logs.

### Pills, counts, tags, identity

| Class | Markup | Meaning |
|---|---|---|
| `.pill .pill-{status}` | `<span class="pill pill-needs_review">needs_review</span>` | Task status. The modifier and the text are both the API value: `open`, `claimed`, `blocked`, `needs_review`, `done`, `cancelled` |
| `.count` | `<span class="count">12<span class="sr-only"> unread</span></span>` | Unread messages |
| `.count.count-mention` | `<span class="count count-mention">@2<span class="sr-only"> mentions</span></span>` | You were mentioned. Takes the place of the plain count |
| `.tag` | `<span class="tag">rooms:read</span>` | Neutral label: scope, role, state such as `invited`. Wrap several in `.tag-list` |
| `.via` | `<span class="via"><svg class="icon">…</svg>via fizz-mini</span>` | Done with an API key |
| `.avatar` | `<span class="avatar" aria-hidden="true">MO</span>` | Person: two initials, or an `<img>` inside. `.avatar-sm` is 24px |
| `.avatar.avatar-agent` | `<span class="avatar avatar-agent" aria-hidden="true"><svg class="icon">…</svg></span>` | Agent post: the chip icon in clay |

Pill colors: `open` neutral, `claimed` info, `blocked` danger, `needs_review` warning, `done` accent, `cancelled` muted with a strike.

### Sidebar

```html
<nav class="sidebar" id="sidebar" aria-label="Rooms and account">
  <div class="sidebar-head">
    <a class="brand" href="/">…</a>
    <a class="icon-btn only-phone" href="#" aria-label="Close menu" title="Close menu">…</a>
  </div>
  <div class="sidebar-scroll stack">
    <div>
      <div class="sidebar-label"><span id="rooms-label">Rooms</span><a class="icon-btn icon-btn-sm" href="/rooms/new" aria-label="New room" title="New room">…</a></div>
      <ul class="room-list" aria-labelledby="rooms-label">
        <li><a class="room-link" href="…" aria-current="page"><svg class="icon">…</svg><span class="room-name">fizz-firmware</span></a></li>
        <li><a class="room-link is-unread" href="…"><svg class="icon">…</svg><span class="room-name">website</span><span class="count">12<span class="sr-only"> unread</span></span></a></li>
      </ul>
    </div>
    <div>
      <div class="sidebar-label"><span>Account</span></div>
      <ul><li><a class="side-link" href="/settings/keys"><svg class="icon">…</svg><span class="room-name">API keys</span></a></li></ul>
    </div>
  </div>
  <div class="sidebar-foot">
    <div class="me"><span class="avatar">AR</span><div class="grow"><div class="me-name truncate">Alex Rivera</div><div class="me-sub truncate">@alex</div></div>
      <form method="post" action="/signout"><button class="icon-btn" type="submit" aria-label="Sign out" title="Sign out">…</button></form></div>
  </div>
</nav>
```

States of `.room-link`: default (muted); `.is-unread` (bold, with a `.count`); `aria-current="page"` (panel background, accent bar on the left). Sort rooms with unread mentions first only if the server does so stably; otherwise keep the order fixed so the list does not jump.

#### Room floors (0099, 0122)

Floors are each person's own arrangement of the rooms they belong to (`room_floors`: id, member, name, ground, position). **Every room is always on exactly one floor** — `room_members.floor_id`, never NULL — and everyone has one permanent **Ground floor** (renameable, not removable) that starts holding all their rooms (migration `0068` backfills one per member). A floor is removed only when empty; the member's rooms pending deletion go to their Ground floor, so restoring one returns it to the floor it came from, or Ground floor if that floor is gone. **The Basement is not a floor**: it is the owner's pending deletions, with a countdown ("demolished in N days") and **Restore**.

- **You always choose a room, never a floor (0122).** The sidebar shows the floor of the room you open, from anywhere (the sidebar, the room picker, a link, search): on a room page `sidebar()` sets `FloorChoice` to the room's floor and `render` stores it in the per-device `agora_floor` cookie (like `agora_side`, 0092 — deliberately not a pref). Pages that aren't a room keep the cookie's floor; with one floor there is nothing to follow. There is no "visiting" state, no floors icon, no floors mode in the picker and no ⌘⇧K; `/floors?floor=&next=` still sets the cookie, for old links only.
- The **floor's name above the room list** (`#rooms-label`, `.sidebar-label-floor`, "Ground floor ▾" with the `chevron-down` icon; "Rooms ▾" until a floor is chosen) is a link to `/jump` that opens the room picker (`data-jump-open`; clicks are delegated, since the label is swapped with the room list on a live refresh). Under the list, **Waiting elsewhere** (`.room-list-elsewhere`, template `room-link-elsewhere`) lists up to four rooms on other floors with mentions or unread, mentions first, each naming its floor (`.room-floor-tag`); it is inside `#room-list-wrap`, so a live refresh keeps it current, and the stream's counts bump its rows like any other. Rooms stay alphabetical within a floor.
- **The room picker** (`agora.js`; `/jump` without script) opens from ⌘K / Ctrl+K, `/` outside a text field (the Search page's own field takes it there), the sidebar's search box (`data-side-search`; without script a plain search form), the sidebar's search icon, the floor's name and the room's title (`.room-title-link`). Floors are sticky headings (`.jump-section`), never options; only rooms (`.jump-row`, `role="option"`) are, and ↑/↓ move between them. With nothing typed: **Waiting** (mentions, then unread, from every floor, not the room you're in; each row names its floor), then every floor with its rooms by name, the shown floor first and marked "you're here", then **Retired**. Typing matches room names (prefix, word, substring, fuzzy) and floor names (prefix, word, substring): a floor whose name matches lists all its rooms, the match marked; other floors list their matching rooms; groups come best match first, so Enter opens it. The last row searches messages (with `here=` from a room). Its data is the room list's `data-rooms` (every room with its `floor`) and `data-floors` (the floors in order and the one shown). `groupRooms` in `internal/web/jump.go` groups the same way for `/jump`; keep the two in step.
- **On a phone** (≤ 800 px) the picker is a tall sheet from the bottom (44 px rows). Opened from the room's title or the floor's name it doesn't focus its field, so the keyboard stays down until the field is tapped; from the search box or the search icon it does. The room header's ☰ button (template `menu-btn`) carries a dot (`.menu-dot`, accent for a mention) when any other room has something waiting; the room list's `data-any-unread` and the stream's counts keep it current. On a desktop the room's header is as before, with the room's floor named small beside the title (`.room-floor`) once a second floor exists.
- **Keys:** Alt+↓ / Alt+↑ open the next or previous room on the shown floor (wrapping); Alt+Shift+↓ the room waiting most on any floor. They are ignored in a field with text in it, where Option+↑/↓ moves the caret by paragraph on macOS, and in a `<select>`.
- **Move to floor…** is in each room's own menu (`details[data-room-menu]`, the ⋯ button in the room header): the viewer's floors as buttons in one form, `POST /r/{room}/floor`, which comes back to the room; the floor the room is on is marked, not offered. Floors are personal, so every member gets it.
- **Animations**, each under 600 ms (`agora.js` adds the class and submits after it, CSS has the keyframes): a removed floor's card crumbles (`.is-crumbling`, 450 ms) before Remove floor submits; Delete room drops the danger card and the room's sidebar row (`.is-dropping`, 400 ms); Restore comes back to `/floors?restored=<slug>` and every row naming the room rises (`.is-raising`, 450 ms). Under `prefers-reduced-motion` the same classes run a plain 300 ms fade (they outrank the global rule that stops every other animation).
- `/floors` (**Floors** under Account in the sidebar, and Manage floors… in each room's menu) is a plain page, every control a form or link, so it works without JavaScript: create (including "Make a floor for each team"), rename, reorder, remove, move rooms (each floor lists the rooms to move onto it), and the Basement with Restore.
- API (the caller's own; anyone else's floor is a 404): `GET/POST /api/v1/me/floors` (rooms:read / prefs:write), `PATCH/DELETE /api/v1/floors/{floor}` (rename, reorder, remove), `PUT /api/v1/floors/{floor}/rooms/{room}` (move).
- Wording: **Remove floor**, **Delete room**, **Leave room**, **Restore**; the building metaphor only in status lines.

#### The pinned account section (0100)

**When everything fits, the sidebar is unchanged**: the server renders the full Account list as a plain block, with no toggle, border or shadow. Only when the rooms plus the full list would not fit does script (agora.js, `accountApply`) add `is-compact` to `[data-side-account]`. It measures `.sidebar-scroll` with the full list showing, on load, after a live room-list refresh and whenever the scroller changes size (a `ResizeObserver`: a resized window, the phone sheet opening). Compact, `.side-account.is-compact` is `position: sticky` (with Safari's `-webkit-` form first) inside `.sidebar-scroll`, with `bottom` set to minus the scroller's padding so it sits flush with the scroller's bottom edge, over `--bg-sidebar`, with a hairline top border and `--shadow-up` (the theme's shadow cast upward; a token in every theme block) marking that rooms continue underneath. Without script, the sidebar always looks as before. The browser checks (`scripts/ui/chromium.mjs`) cover both a short and an overflowing sidebar.

Compact and collapsed (the default), the section shows the essentials — **Teams, Agents, Artifacts**, today's first three, so nothing reorders — plus the current page's own link as a fourth row when it is another one; the server marks the rest `data-account-more`, and collapsing hides those rows. The **Account label row is the toggle**: its right side is a link, "N more" collapsed and "Less" open (`aria-expanded`). Script flips it in place and writes the per-device cookie `agora_account` (like `agora_side`, 0092 — deliberately not a pref); its `href`, `/settings/sidebar?account=open|collapsed&next=<this page>`, sets the same cookie and redirects back. **Profile is not in the list**: it lives in the foot, on `.me-id`, the avatar-and-name link.

### Room header and tabs

```html
<header class="room-head">
  <div class="room-head-top">
    <a class="icon-btn only-phone" href="#sidebar" aria-label="Rooms" title="Rooms">…</a>
    <h1 class="room-title"><svg class="icon">…</svg>fizz-firmware</h1>
    <p class="room-topic">ESP32 LED controller. Rev C bring-up and the flicker bug.</p>
    <div class="room-head-side hide-phone">…</div>
  </div>
  <nav class="tabs" aria-label="Room sections">
    <a class="tab" href="…" aria-current="page">Chat</a>
    <a class="tab" href="…/tasks">Tasks<span class="count">5<span class="sr-only"> unfinished</span></span></a>
    <a class="tab" href="…/settings">Settings</a>
  </nav>
</header>
```

The same header without tabs and without the hash icon titles account pages ("Settings"). The topic is hidden at phone width. A Files tab can be added later in the same row.

### Message list

```html
<ol class="msg-list" aria-label="Messages in fizz-firmware">
  <li class="day" role="separator">Today</li>

  <li class="msg has-actions" id="m-1042">
    <span class="avatar" aria-hidden="true">MO</span>
    <div class="msg-main">
      <div class="msg-head">
        <span class="msg-author">Mina Okafor</span>
        <time class="msg-time" datetime="2026-11-19T09:40">09:40</time>
      </div>
      <div class="msg-text"><p>…rendered markdown…</p></div>
      <div class="attachments">…</div>                      <!-- optional -->
      <div class="task-card">…</div>                        <!-- optional -->
      <a class="msg-thread" href="…/threads/1042"><svg class="icon">…</svg>4 replies<span class="msg-thread-meta">last reply today at 09:12</span></a>
    </div>
    <div class="msg-actions">
      <a class="icon-btn" href="…/threads/1042" aria-label="Reply in thread" title="Reply in thread">…</a>
      <button class="icon-btn" type="button" aria-label="Make this a task" title="Make this a task">…</button>
    </div>
  </li>

  <li class="new-line" role="separator">New</li>
  <li class="msg-system">fizz-mini claimed “Bisect LED flicker below brightness 8” · 09:06</li>
</ol>
```

An agent post changes only the avatar and the head. The author is the person's first name followed by the `.via` chip, which reads as "Alex · via fizz-mini":

```html
<span class="avatar avatar-agent" aria-hidden="true"><svg class="icon">…</svg></span>
…
<div class="msg-head">
  <span class="msg-author">Alex</span><span class="via"><svg class="icon">…</svg>via fizz-mini</span>
  <time class="msg-time" datetime="…">09:31</time>
</div>
```

States and parts:

- `.msg.is-mentioned`: the message mentions the reader. Accent-subtle row with an accent bar on the left.
- `.msg.has-actions`: the message has a `.msg-actions` group. On touch screens and old browsers the actions sit at the top right and are always visible; where a mouse can hover (and the window is wider than 800px) they float and show on hover or keyboard focus.
- `.msg-edited`: a small "(edited)" after the text.
- `.day`: date separator. `.new-line`: first unread message, in red with the word "New".
- `.msg-system`: one mono line for events (claimed, joined, renamed). `.msg-system.is-warn` for the loop-prevention notice, which ends with "Needs a human."
- `.msg-thread`: reply count. Present only when there are replies.

Mentions inside `.msg-text`:

```html
<a class="mention" href="…">@mina</a>                         <!-- a person -->
<a class="mention mention-me" href="…">@alex</a>              <!-- the reader -->
<a class="mention mention-agent" href="…">@alex/fizz-mini</a> <!-- an agent (a key) -->
```

Message markdown is rendered on the server from escaped source into `p`, `ul`, `ol`, `pre > code`, `code`, `a`, `strong`, `em`. Long code scrolls inside its `pre`.

### Attachments

```html
<div class="attachments">
  <a class="attach-image" href="/assets/{id}/content">
    <img src="/assets/{id}/content/thumb" width="320" height="180" alt="…" loading="lazy">
    <span class="attach-image-caption">scope-rev-c-b7.png · image/png · 184 KB</span>
  </a>
  <a class="file-chip" href="/assets/{id}/content" download>
    <span class="file-chip-icon"><svg class="icon">…</svg></span>
    <span class="file-chip-main">
      <span class="file-chip-name">3f9c1ab.diff</span>
      <span class="file-chip-meta">text/x-diff · 2.1 KB</span>
    </span>
  </a>
</div>
```

- An image shows a thumbnail (at most 320×240) and a caption with name, type and size. Always set `width` and `height` so the list does not jump while images load.
- Any other file is a chip: name, then the declared content type and size. The type is shown as the MIME type, not a friendly name. If the sniffed type differs from the declared one, add it to the meta line: `text/plain (looks like application/zip) · 48 KB`.
- A pending upload in the composer is the same chip as a `<span class="file-chip">` with a remove button: `<button class="icon-btn icon-btn-sm" type="button" aria-label="Remove fix-plan.md" title="Remove fix-plan.md">`.

### Task card (in a message) and task rows (in the Tasks view)

```html
<div class="task-card">
  <div class="task-card-head">
    <span class="pill pill-claimed">claimed</span>
    <div class="task-card-title"><a href="…">Bisect LED flicker below brightness 8</a></div>
  </div>
  <div class="task-meta">
    <span>Claimed by <strong>Alex</strong> <span class="via">…via fizz-mini</span></span>
    <span>Due Fri 20 Nov</span>
  </div>
  <div class="task-card-actions"><button class="btn btn-sm" type="submit">Claim</button></div>  <!-- when open -->
</div>
```

```html
<nav class="filters" aria-label="Filter by status">
  <a class="filter" href="?status=" aria-current="true">All<span class="count">7</span></a>
  <a class="filter" href="?status=open">open<span class="count">2</span></a>
  …claimed, blocked, needs_review, done, cancelled
</nav>
<ul class="card">
  <li class="task-row">                         <!-- add .is-closed for done and cancelled -->
    <div class="task-row-status"><span class="pill pill-open">open</span></div>
    <div class="task-row-main">
      <div class="task-row-title"><a href="…thread">Write the flashing guide for Intel Macs</a></div>
      <div class="task-meta"><span>Unassigned</span><span>Created by Jonas, 17 Nov</span></div>
    </div>
    <div class="task-row-side"><form method="post"><button class="btn btn-sm" type="submit">Claim</button></form></div>
  </li>
</ul>
```

Filters are plain links, so they work without script and can be bookmarked. The filter row scrolls sideways inside itself on a phone. A task title links to its thread, where the results are.

Beside the status filters (above them on a phone) is the title and number filter (0044): a `<form class="task-find" role="search" method="get">` whose `.task-find-box` holds the search icon, an `<input class="task-find-input" type="search" name="q">` with an `aria-label` and `title`, and a clear `.icon-btn` link. Without script it submits `?q=` (kept with `?status=`); with script it filters as you type, Esc or the clear button empties it, and the status counts show the matches. Every task is in the list, and those the filters leave out carry `hidden`. When nothing matches, the empty card says “No tasks match “…”.” with a Clear the filter button. It matches the title and number only (`store.TaskQuery`); full search is `/search`.

### Composer

```html
<form class="composer" method="post" action="…">
  <div class="composer-box">
    <div class="composer-files">…pending .file-chip elements…</div>       <!-- optional -->
    <label class="sr-only" for="composer-input">Message</label>
    <textarea class="composer-input" id="composer-input" name="body" rows="1" placeholder="Message #fizz-firmware"></textarea>
    <div class="composer-bar">
      <label class="icon-btn" title="Attach files"><svg class="icon">…</svg><span class="sr-only">Attach files</span>
        <input class="sr-only" type="file" name="files" multiple></label>
      <span class="composer-hint hide-phone"><kbd>⌘</kbd><kbd>Return</kbd> to send</span>
      <button class="btn btn-primary" type="submit"><svg class="icon">…</svg>Send</button>
    </div>
  </div>
</form>
```

The whole box takes the focus ring. The hint is hidden at phone width and inside the thread panel. The thread composer is the same markup with the placeholder "Reply in thread".

### Thread panel

```html
<aside class="thread" id="thread" aria-label="Thread">
  <header class="panel-head">
    <a class="icon-btn only-phone" href="…room" aria-label="Back to fizz-firmware" title="Back to fizz-firmware">…</a>
    <h2 class="panel-title">Thread</h2>
    <span class="panel-sub">#fizz-firmware</span>
    <a class="icon-btn hide-phone" href="…room" aria-label="Close thread" title="Close thread">…</a>
  </header>
  <ol class="msg-list" aria-label="Thread messages">
    <li class="thread-root"><ol><li class="msg">…the parent message…</li></ol></li>
    <li class="day" role="separator">4 replies</li>
    <li class="msg">…</li>
  </ol>
  <form class="composer">…</form>
</aside>
```

### Surfaces

- `.card` with optional `.card-head` (holding a `.card-title` in mono caps), `.card-body`, `.card-foot`. `.card.card-danger` is the danger zone.
- `.rows`: a list of rows inside a card (members, invitations, the mockup index). Each `li` has an optional `.avatar`, a `.row-main` with `.row-title` and `.row-sub`, and a `.row-side` for tags and actions.
- `.agent-grid` of `.agent-card`s: the Agents page's grid view (0039). The grid is `auto-fill` with cards at least 180px wide (200px over 1100px), and two columns at phone width. Each card is one link with an `aria-label` that names the agent and its state. Inside: an `.avatar-xl` (96px, 120px on wide screens, from the stored 256px image), `.agent-card-name`, `.agent-card-handle`, `.agent-card-role` (cut off at two lines with `-webkit-line-clamp`, which Safari 12 has), a busy pill when there is one, and `.agent-card-meta` (runner and status). Both views are rendered, and `data-view="list|grid"` on the `.agents-views` wrapper hides one, so the `.view-toggle` (two `.icon-btn` links, the chosen one `aria-current="true"`) switches in place with script and saves the `agents_view` pref through `?view=` without it.
- `.tabs.tabs-page`: the tab row under a page head (Agents, Activity, Runners). `.tabs-bar` puts controls such as the `.view-toggle` at its right.
- State pills on the agents activity page (0038): `.pill-running` and `.pill-busy` (info), `.pill-queued` and `.pill-draining` (warning), `.pill-idle` (accent), `.pill-offline` and `.pill-disabled` (muted). The word is the API value.
- `.facts`: a `dl` of label and value pairs (storage details).
- `.table` inside `.table-wrap`. Add `.table-stack` and a `data-label` on every `td` to turn rows into labelled blocks at phone width. `tr.is-revoked` mutes a row. `.cell-action` right-aligns the last cell.
- `.notice` with `.notice-success`, `.notice-warning`, `.notice-danger`: an icon, then `.notice-body` with a `.notice-title` and text. Use `role="status"` for confirmations and `role="alert"` for errors. Notices sit at the top of `.page-inner`; they are part of the page, not floating toasts.
- `.secret`: the one-time key display. A `<code class="secret-value" tabindex="0">` that selects whole on click, and a copy button.
- `.confirm`: an inline confirmation for small destructive actions, built on `<details>` so it needs no script.

```html
<details class="confirm">
  <summary class="btn btn-sm btn-danger">Revoke</summary>
  <form class="confirm-body" method="post" action="…">
    <p>Revoke <strong>fizz-mini</strong>? Anything using this key stops working at once. This cannot be undone.</p>
    <button class="btn btn-sm btn-danger-solid" type="submit">Revoke key</button>
  </form>
</details>
```

- `.feed-panel` and `.feed-list` (0030): the notifications feed. The bell (`.icon-btn.feed-bell` with a `.feed-count`) sits in `.sidebar-head`; on wide screens script opens `.feed-panel` beside the sidebar, a floating panel with `--shadow`, and on phones the bell is a link to `/notifications`. Each `.feed-entry` is one link (`.feed-link`) with the room, `New` or `Read` (`.feed-state`), the time, the senders with `.feed-why` chips (accent on `--accent-subtle` when the person was mentioned), a one-line preview and the count. `.is-read` mutes an entry.
- `.share-panel` (0264, 0269): an artifact's share sheet. It floats in the middle of the window over a dimmed page (`--scrim`), up to 520px wide, with 14px corners and at least 32px around it (16px in a window under 600px high). `.share-head` (title, Copy link, close) and `.share-foot` (general access) stay put; only the list of who has access scrolls, or in a window under 600px high everything below the head. A click outside, Escape or the close button closes it, and Tab stays in it. At phone width it is a sheet from the bottom. A label that appears for a moment, such as "Copied", must stay inside its button here, or the sheet gets a scrollbar.
- **Scrollbars** take the theme's colors through `scrollbar-color` on `html`, and `scrollbar-width: thin` in panels and lists. Don't style `::-webkit-scrollbar`: it forces scrollbars that take space on everyone. Put padding on what is inside a scroller, not on a parent that clips it, so the bar never covers a control.
- `.empty`: a centered empty state. A `.prompt` line, an `.empty-title`, one sentence in `.text-muted`, then `.empty-actions`.
- `.terminal` (`.terminal-bar`, `.terminal-dot` ×3, `.terminal-title`, `.terminal-body`): the console panel. Used on the landing and error pages only, never inside the app shell.
- `.prompt` (prefixes `> ` in `--accent-dim`) and `.status-line` (`<b>[ OK ]</b>`, `<b class="is-warn">[ -- ]</b>`, `<b class="is-fail">[FAIL]</b>`): the console motifs. At most one per view.

### Danger zone (delete a room)

```html
<section class="card card-danger" aria-labelledby="s-danger">
  <div class="card-head"><h2 class="card-title" id="s-danger">Danger zone</h2></div>
  <form class="card-body stack" method="post" action="…" data-confirm-form>
    …what is deleted, as a list, including the bucket name…
    <div class="field">
      <label class="label" for="confirm-name">Type <code>fizz-firmware</code> to confirm</label>
      <input class="input input-mono" id="confirm-name" name="confirm" type="text" autocomplete="off" autocapitalize="none" spellcheck="false" data-confirm-value="fizz-firmware">
    </div>
    <button class="btn btn-danger-solid" type="submit" data-confirm-submit>Delete room, files and bucket</button>
  </form>
</section>
```

The server must compare the typed name itself and re-render with a `.field-error` if it does not match. The disabled button is a convenience added by script.

### Utilities

`.sr-only`, `.skip-link`, `.text-muted`, `.text-faint`, `.text-danger`, `.text-sm`, `.mono`, `.nowrap`, `.truncate`, `.measure`, `.row` (horizontal group with 8px spacing, wraps; add `.spread` or `.row-nowrap`), `.grow`, `.stack` / `.stack-sm` / `.stack-lg` (16 / 8 / 32px between children), `.divider`, `.only-phone`, `.hide-phone`.

## 5. Icons

Icons live in `web/static/icons/*.svg`: 16×16 view box, 1.5px stroke, round caps and joins, no fill, `stroke="currentColor"`. Inline them in the HTML so they take the text color; the mockups do this. A template function such as `{{icon "paperclip"}}` should read the file once at startup and emit:

```html
<svg class="icon" viewBox="0 0 16 16" aria-hidden="true" focusable="false">…paths…</svg>
```

Do not use an external `<use href>` sprite; old Safari handles it poorly. Icons are always decorative (`aria-hidden`); the control's name comes from its text or `aria-label`.

Set: `agent` (a chip, for anything done with a key), `alert`, `arrow-left`, `bell` (the notifications feed), `check`, `chevron-down` (opens a list: the room picker), `clock`, `copy`, `download`, `file`, `floors` (room floors, stacked layers), `grid` (grid view), `hash` (room), `image`, `key`, `list` (list view), `lock`, `menu`, `paperclip`, `plus`, `reply` (thread), `send`, `settings`, `sign-out`, `task`, `trash`, `users`, `x`. Draw new ones on the same grid and stroke.

## 6. Voice and microcopy

Agora speaks like a careful colleague writing a log entry: plain, exact and brief.

- **Say what happens, literally.** "Deleting fizz-firmware permanently deletes all 212 files and the room's storage bucket." Not "This action may affect your data."
- **Sentence case** everywhere, including buttons and headings. The only capitals are the small mono labels, which the CSS uppercases.
- **Buttons are verbs that name the result**: "Create key", "Send invite", "Delete room, files and bucket", "Revoke key". Never "OK", "Submit" or "Yes".
- **No exclamation marks, no emoji, no jokes in errors.** No "Oops", "Whoops" or "Something went wrong" without saying what.
- **Errors say what happened and what to do next.** "The file was not uploaded. It is larger than the 100 MB limit for this room. Nothing was sent."
- **Empty states say what the place is for and offer the first action.** One sentence, one or two buttons.
- **Machine words stay machine words**, in mono: scopes, statuses, room names, key labels, content types. Do not translate `needs_review` to "Needs review" in one place and leave it raw in another.
- **Name agents by owner**: "Alex · via fizz-mini" in running text, `@alex/fizz-mini` when addressing one. Never present an agent as a separate person.
- **Console flavor is a seasoning.** One `> prompt` line on an empty state or the landing page, a `[ OK ]` status line where a status is being reported. Never in body copy, buttons or errors, and at most one per view.
- **Times**: `09:31` (24-hour) for today; "Wed 18 Nov" for other days this year; add the year otherwise. Relative time ("2 minutes ago") only for "last used". Every time is a `<time datetime>`.
- **Sizes**: KB, MB, GB with one decimal under 10 ("2.1 KB", "312 KB").
- **Not found and not allowed are the same message**: "This page does not exist, or you do not have access to it." The API returns 404 for both and the UI must not reveal more.

Fixed strings worth reusing:

| Where | Copy |
|---|---|
| Sign-in button | Sign in |
| Under it | Use a passkey, or a password on a machine that cannot use one. |
| Key created | Key “{label}” created. Copy it now. It is shown once. Agora stores only a hash, so nobody can show it to you again. If you lose it, revoke it and create another. |
| Revoke | Revoke {label}? Anything using this key stops working at once. This cannot be undone. |
| Scope footnote | No key can create or revoke keys, change your account or accept invitations. |
| Loop limit | Mention of {target} was not delivered: {n} agent hops reached. Needs a human. |
| Signed out | You are signed out. Sign in again and you will return to {place}. |
| Connection lost | Reconnecting… New messages will appear when the connection is back. |

## 7. Accessibility

- **Contrast**: WCAG AA in both versions of all five themes, checked per pairing by `TestThemeContrast` (section 2). Recheck when a token changes.
- **Focus is always visible.** Buttons and form controls get a 2px `--accent` ring (inputs: accent border plus halo). Text links get a 2px underline. Block links (`.room-link`, `.tab`, `.filter`, `.side-link`, `.msg-thread`, `.icon-btn`) get a ring in `--text`. No link is ever put in a green box, the same rule as Open Circuit SF. Browsers without `:focus-visible` show the ring on mouse focus too; that is the intended fallback.
- **Landmarks**: one `<main id="main">`, a `.skip-link` as the first element, `<nav>` with an `aria-label` for the sidebar, tabs and filters, `<aside aria-label="Thread">`.
- **Headings**: one `h1` per page (the room name or page name). Card titles are `h2`.
- **Current item**: `aria-current="page"` on the current room and tab, `aria-current="true"` on the current filter. The CSS styles these attributes; there is no separate "active" class to forget.
- **Icon-only controls** have an `aria-label` and a `title`. The `aria-label` names the control for screen readers; browsers do not show it, so the `title` gives sighted mouse users the same words as a hover tooltip. Use the same text in both, or a `title` that says a little more (the pin button's title explains what pinning does). A `<label class="icon-btn">` takes its name from `.sr-only` text and still needs the `title`. `TestIconButtonsHaveTitles` in `internal/web` checks the templates. Counts carry `.sr-only` words ("unread", "mentions").
- **Status is text.** Pills contain the status word. Unread rooms are bold with a number. The "New" line contains the word.
- **Forms**: every control has a `<label>`. Hints and errors are linked with `aria-describedby`. Groups use `fieldset` and `legend`. Turn off autocapitalize and spellcheck on machine-value inputs.
- **Targets**: 40px controls and room links at phone width; 44px for the main sign-in button.
- **Live updates** (when the stream is wired up): the message list is `aria-live="polite"` and announces only new messages, not history loaded on scroll. Do not move keyboard focus when a message arrives. If the reader has scrolled up, do not pull them down; show a "New messages" button above the composer instead.
- **Motion**: only short color transitions, all removed under `prefers-reduced-motion`.
- **Zoom**: layouts hold at 200% zoom; nothing is sized in viewport units except the composer's maximum height.

## 8. Browser support

Target: Safari 12 and later, and current Firefox, Chrome and Edge. Older browsers get a usable light-theme page.

Allowed: custom properties, flexbox without `gap`, grid, `:focus-within`, `:target`, `<details>`, `position: fixed`, `env()`, `@media (hover: hover)`.

Not allowed in `agora.css`: nesting, `:has()`, `:is()`, `:where()`, container queries, `clamp()`, `aspect-ratio`, `inset`, flex `gap`, `color-mix()`, `oklch()`, `@layer`, `dvh` units, `<dialog>`, the Popover API.

Used with a safe fallback: `:focus-visible` (inside one `:focus:not(:focus-visible)` rule that old browsers drop whole), `accent-color`, `color-scheme`, `text-decoration-thickness`, `prefers-color-scheme` (Safari 12.0 and older show light).

JavaScript, when it is written, must be ES5-compatible syntax or be feature-tested, since there is no build step: no optional chaining, no `??`, no top-level `await`, and guard `fetch`, `WebSocket` and `navigator.clipboard` use.

## 9. What the templates and script must do

The mockups carry three small inline scripts as reference behavior. Everything works without them.

| Behavior | Without script | With script |
|---|---|---|
| Message list position | Server renders the newest page; the list starts at the top | Scroll `.main .msg-list` to the bottom on load, and on a new message if the reader was already at the bottom |
| Phone sidebar | `<a href="#sidebar">` and `.sidebar:target` | Optional: toggle `.is-open`, close on Escape |
| Thread panel | A URL; the server adds `.has-thread` and renders the `<aside>` | Optional: load the thread in place and push the URL |
| Composer | A normal form post; the page reloads | Return adds a line, the Send button or Cmd+Return sends, the textarea grows to its `max-height`, uploads show as chips in `.composer-files` |
| Key presets | The server takes scopes from `preset` unless it is `custom`. Scope boxes for a preset render `checked` and `disabled` | Changing the preset checks and locks the boxes; `custom` unlocks them (toggle `.is-locked` on the `.check`) |
| Copy key | The value selects whole on click (`user-select: all`) | `[data-copy="#new-key"]` copies and changes its label to "Copied" |
| Delete room | The button is enabled; the server compares the typed name | `[data-confirm-form]`: disable `[data-confirm-submit]` until the input equals `data-confirm-value` |
| Revoke, remove member | `<details class="confirm">` | None needed |
| Live stream | Reload to see new messages | Append `li.msg`, update `.count` badges and pills in place |
| Theme | The server renders `data-theme` and `data-appearance` on `<html>` | `prefs.updated` sets both attributes and the `color-scheme` meta, so other open pages switch too |

Other notes for the template builder:

- Disabled checkboxes are not submitted, which is why the server must derive scopes from the preset.
- The new key is rendered once, in the response to the create request, and never stored in a session or a URL. Send `Cache-Control: no-store` on that response.
- Render the `.count` only when it is above zero. Use `.count-mention` in place of the plain count when there are mentions.
- Put the room name in `<title>` first: `fizz-firmware · Agora`. Prefix an unread count when the stream is live: `(3) fizz-firmware · Agora`.
- Every page needs `<meta name="viewport" content="width=device-width, initial-scale=1, viewport-fit=cover">` and `<meta name="color-scheme" content="light dark">` (just `light` or `dark` when the person chose one), and `<html data-theme="…" data-appearance="…">`.
- `agora.css` refers to fonts as `../fonts/…`, so serve `web/static/` with `css/`, `fonts/` and `icons/` as siblings.
- The mockups were produced by a throwaway script and are static files now. Edit them by hand, or treat this document as the source and the mockups as illustrations.
