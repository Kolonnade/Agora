# Voice messages: language choice and composer states (design for #0120)

This adjusts what #0120 built (branch `agent/claude/0120-voice`). It keeps the mic button, the native `<select>`, the upload-then-transcribe flow and the "check before sending" rule. It adds a server preference, clearer states, a language tag on sent messages, and fixes two iPhone problems in the current build.

Two problems in the current build that this design fixes:

- **iOS Safari zooms the page** when a `<select>` with a font smaller than 16 px gets focus. `.composer-voice-lang` is 11 px, so tapping it on an iPhone zooms the composer. (`agora.css` line 1394 already sets 16 px for `.select` on phones for this reason.)
- **The timer is inside `role="status"`**, so a screen reader announces it every half second while recording.

---

## 1. Where the language is chosen and remembered

**Recommendation: both, in two layers. A person preference on the server is the default; a choice made in a room overrides it for that room on that device. The built-in default is Auto.**

Order of precedence for a composer:

1. The room's remembered choice on this device (`localStorage`, as built).
2. The person's preference `voice_language` (new, on the server).
3. `auto`.

Rules:

- **New preference `voice_language`**, default `auto`, values `auto` plus the language codes in section 4. It sits in `store.PrefSettings`, so the API, `kolo prefs`, MCP `set_prefs` and Settings → Profile all get it. A hosted agent with `prefs:write` can set it for its owner ("Sejong, set my voice language to Korean"), under the existing owner-request rules.
- **Choosing a language in a composer** saves it for that room on that device (`localStorage` key `agora.voice-lang.<room>`, as now). If the person's preference is still `auto`, the same choice is also saved as their preference (`PATCH /api/v1/me/prefs {"voice_language":"ko"}`). After that, composer choices only change the room.
- **Auto stays a real choice.** Store `auto` in `localStorage` (not an empty string), so "I picked Auto here" differs from "nothing picked here, use my preference". The current code stores `''`; read `''` as "nothing picked".

Why this and not one of the simpler options:

- **Preference only (one language everywhere):** right for Moon, wrong for someone who speaks Korean in Seoul and English elsewhere; they would switch every time they change rooms. The per-room memory is already built.
- **Per room only (as built):** Moon would pick 한국어 again on every device and in every new room. With the preference, she picks it once on her iPhone and it is there on any other device and room.
- **A room setting ("this room is Korean"):** wrong, because people in Seoul speak different languages to the translator.
- **Default from the browser's language (`navigator.language`):** would save Moon one tap, but it guesses wrong for anyone whose device language isn't what they speak in the room, and a forced wrong language gives a worse transcript than Auto does. Auto is predictable; one tap fixes it for good.

Known limit: the per-room override is per device. Storing it on the server (a column on `room_members`) can come later if it is missed; nothing here blocks it.

What Moon does: opens Seoul on her iPhone, taps the language chip, picks 한국어. Done on every device. What the owner does: nothing (Auto), or sets English in Settings and picks 한국어 in Seoul.

---

## 2. The composer

### Elements

All inside the existing `.composer-bar`, in the existing `<span class="composer-voice" data-voice>`:

| Element | What it is |
|---|---|
| Mic button | The existing `button.icon-btn[data-voice-btn]`. A toggle: mic icon when idle, stop icon (filled square) when recording. |
| Language chip | A small label showing the chosen language's native name (`한국어`, `English`, `Auto`) with a `▾`, and the existing `<select data-voice-lang>` laid over it, invisible (`opacity: 0`) at 16 px font. The chip gives a fixed small look; the native select gives the iPhone picker, keyboard support and no zoom. |
| Discard button | New `button.icon-btn[data-voice-cancel]` with the `x` icon, shown only while recording. |
| Status text | The existing `span[data-voice-status]`, now `aria-hidden="true"`: timer and short state words. |
| Retry button | New `button.btn.btn-sm[data-voice-retry]` "Try again", shown only after "unavailable". |
| Live region | New `span.sr-only[role=status][data-voice-live]`: one sentence per state change for screen readers. |
| Errors | The existing `p.composer-error[role=alert]` above the box. |

The chip is at most 6.5em wide and cuts long names with an ellipsis. Controls stay 36 px (`--control-h`), like the paperclip.

Width check at 375 px: the bar is about 341 px inside. Paperclip 36 + mic 36 + Send about 78 leaves about 190 px for chip and status. Every state below fits; the chip is hidden while recording to make room for the timer.

### States

Legend: `[📎]` paperclip, `[🎤]` mic, `[■]` stop (in `--danger`), `[✕]` discard, `[한국어▾]` chip, `[➤ Send]` send button.

**Idle** (also after sending)

```
Phone 375                                   Desktop
┌───────────────────────────────────┐       ┌──────────────────────────────────────────────────────┐
│ Message #seoul                    │       │ Message #seoul                                       │
│ [📎][🎤][한국어▾]        [➤ Send] │       │ [📎][🎤][한국어▾]          ⌘ Return to send [➤ Send] │
└───────────────────────────────────┘       └──────────────────────────────────────────────────────┘
```

Chip reads `Auto▾` when the choice is Auto. Mic title and label: "Record a voice message". Chip title: "Language spoken".

**Recording**

```
Phone                                       Desktop
┌───────────────────────────────────┐       ┌──────────────────────────────────────────────────────┐
│ Message #seoul                    │       │ Message #seoul                                       │
│ [📎][■][✕] ● 0:07 / 5:00 [➤ Send] │       │ [📎][■][✕] ● 0:07 / 5:00   ⌘ Return to send [➤ Send] │
└───────────────────────────────────┘       └──────────────────────────────────────────────────────┘
```

- The chip is hidden (the language can't change mid-recording). `[■]` title: "Stop recording". `[✕]` title: "Discard recording"; it stops and throws the clip away, nothing is uploaded.
- `●` and `[■]` are `--danger`. The dot pulses (opacity), not under `prefers-reduced-motion`.
- From 4:30 the timer text turns `--warning`. At 5:00 recording stops by itself and goes on to upload; the status shows `Stopped at 5:00` for the upload step, and the live region says "Recording stopped at the 5 minute limit."
- Send is disabled while recording (`disabled`), so a message can't go out while the mic is live. Typing in the box still works.

**Uploading** (the file chip appears above with its own percentage, as for any file)

```
┌───────────────────────────────────┐
│ ┌──────────────────────────────┐  │
│ │ 📄 voice-20261126-104233.m4a │✕ │
│ │    audio/mp4 · 84 KB · 60%   │  │
│ └──────────────────────────────┘  │
│ Message #seoul                    │
│ [📎][🎤][한국어▾] Uploading…  [➤ Send] │
└───────────────────────────────────┘
```

**Transcribing**

```
│ [📎][🎤][한국어▾] Transcribing…  [➤ Send] │
```

In both, the mic and the chip are disabled (`disabled` on both; one clip at a time keeps the states simple). Send stays enabled: pressing it queues the send, and its label becomes `Transcribing…` (as built) until the text arrives. On a 375 px phone the Send label change is enough, so the status text is hidden when Send already says it (`wantSend`).

**Transcript inserted, ready to check**

```
Language was chosen:                        Language was Auto:
┌───────────────────────────────────┐       ┌───────────────────────────────────┐
│ [voice-20261126-104233.m4a  ✕]    │       │ [voice-20261126-104233.m4a  ✕]    │
│ 안녕하세요, 오늘 날씨가 좋네요.   │       │ 안녕하세요, 오늘 날씨가 좋네요.   │
│ [📎][🎤][한국어▾] Check the text [➤ Send] │ │ [📎][🎤][Auto▾] Heard as 한국어 [➤ Send] │
└───────────────────────────────────┘       └───────────────────────────────────┘
```

- The text is appended to whatever is already in the box (as built), on a new line.
- The status stays until the person edits the text, sends, removes the clip or records again.
- **Wrong language? Change the chip.** While this state lasts and the inserted text is untouched, picking another language transcribes the same clip again and replaces the inserted text (status goes back to `Transcribing…`). If the text has been edited, the chip only changes the choice. This costs about 20 lines and saves re-recording.

**Errors.** The message goes in the existing red line above the box (`role="alert"`); the status text is cleared.

| Case | How it is detected | What happens | Exact message |
|---|---|---|---|
| Mic permission denied | `getUserMedia` rejects with `NotAllowedError` / `SecurityError` | Back to idle | `Agora can't use the microphone. Allow microphone access for this site in the browser's settings, then press the microphone again.` |
| No microphone | `NotFoundError` / `OverconstrainedError` | Back to idle | `No microphone was found.` |
| Browser can't record | `MediaRecorder` constructor throws | Back to idle | `This browser cannot record audio.` (as built) |
| Nothing recorded | no chunks, or under 0.5 s | Nothing uploaded | `Nothing was recorded. Press the microphone, speak, then press it again.` |
| No speech | 422 `no_speech` | The clip is removed from the message (same code path as its ✕) | `No speech was heard, so nothing was added. Try again, closer to the microphone.` |
| Earshot unavailable | 503 `voice_unavailable`, 501, network error, timeout | Clip stays attached; status slot shows `[Try again]` | `Transcription is unavailable right now. The recording is still attached: try again, or send it as it is.` |
| Too long / too large | 413 `too_large` (rare: the client stops at 5:00) | Clip stays attached | `The recording is too long to transcribe. It is still attached.` |
| Format not read | 415 `unsupported_media` | Clip stays attached | `The recording's format could not be read. It is still attached.` |
| Upload failed | existing chip failure | Existing behaviour | existing message |

```
Earshot unavailable, phone:
┌───────────────────────────────────┐
  Transcription is unavailable right
  now. The recording is still
  attached: try again, or send it as
  it is.
│ [voice-20261126-104233.m4a  ✕]    │
│ Message #seoul                    │
│ [📎][🎤][한국어▾] [Try again] [➤ Send] │
└───────────────────────────────────┘
```

A queued send (`wantSend`) is cancelled by any of these errors, so nothing goes out without its text unless the person presses Send again.

The mic stays hidden when the server has no `EARSHOT_URL` or the browser lacks `MediaRecorder` (as built). The thread composer gets the same controls; when the language changes in one composer, the other composer for the same room updates too.

---

## 3. A sent voice message in the room

```
┌─────────────────────────────────────────────┐
│ [M] Moon                              10:42 │
│     안녕하세요, 오늘 날씨가 좋네요.         │
│     ┌────────────────────────────┐          │
│     │ ▶ ───●──────────── 0:07    │ [한국어] │
│     └────────────────────────────┘          │
│     [📄 voice-20261126-104233.m4a · 84 KB]  │
└─────────────────────────────────────────────┘
```

- **Text:** the transcript is the message body, as built. Agents read it as an ordinary message.
- **Player:** the existing `audio.attach-audio`, then the existing file chip (kept for download; iOS's audio controls don't offer one).
- **Language tag:** a small `.tag` right after the player with the native name (`한국어`), `lang="ko"`, `title="Spoken language: Korean"` and a hidden "Spoken language: " prefix for screen readers. Native name rather than `KO`: the person who spoke reads it at a glance, and the title gives the English name to others. On a narrow phone the tag wraps under the player.
- **No tag** when the clip was never transcribed (an uploaded audio file, or Earshot was down).

**Chosen or detected?** Show the language the text was actually transcribed in, which is the `language` in Earshot's answer. When a language was chosen, Whisper is told to use it and reports it back, so the two are the same. When the choice was Auto, the detected language is the only one there is. So the rule is one line: **the tag is Earshot's returned language; if the answer has none, the chosen one.** If the person chose the wrong language, they see it in the composer before sending and change the chip (section 2).

**Where it is stored:** a new `language` column on `assets`, written by the transcribe endpoint on success, only when the caller is the asset's uploader (other room members can transcribe a clip, but don't change its tag). A later transcription by the uploader overwrites it. The asset's JSON gains `"language": "ko"` (omitted when empty), so an agent reading the attachment sees it too. #0120 said "nothing about the transcription is stored"; this stores two letters, not the text.

---

## 4. The language list

One table in Go, the only place a language is added: code, native name, English name. The select options, the preference's values and the tag's names all come from it.

Starting list (13 plus Auto), in this order:

`ko 한국어 Korean` · `en English` · `ja 日本語 Japanese` · `zh 中文 Chinese` · `es Español Spanish` · `fr Français French` · `de Deutsch German` · `pt Português Portuguese` · `it Italiano Italian` · `vi Tiếng Việt Vietnamese` · `hi हिन्दी Hindi` · `ar العربية Arabic` · `ru Русский Russian`

The select:

```
  Auto
  ── Yours ──────────────
  한국어                      (the preference, the room's choice and up to 3 used recently on this device)
  English
  ── All languages ──────
  Deutsch · German
  English
  Español · Spanish
  ...
  한국어 · Korean
```

- `Auto` is always first.
- A "Yours" `<optgroup>` built in JS: her preference, this room's choice and the last three languages used on this device (`localStorage` `agora.voice-lang.recent`). It is left out when empty. For Moon the list opens with Auto and 한국어 at the top.
- An "All languages" `<optgroup>` with every language, sorted by English name, each shown as `native · English` so anyone can find a language whose script they can't read. The chip itself shows only the native name.
- **Growth:** it stays a native `<select>`. On an iPhone that is the system picker, which scrolls a long list well and needs no custom menu, search box or sheet. Whisper knows about 100 languages; adding one is one line in the table. Earshot's `GET /v1/info` lists what the engine supports and can check the table in a test later; it is not needed at run time.
- The server keeps accepting any two-letter code (`^[a-z]{2}$`), so an API caller isn't limited to the table. The tag shows the upper-case code (`TH`) for a language not in the table.

---

## 5. Accessibility and themes

**Labels**

- Mic: `aria-pressed` false/true; visible title and hidden label switch between "Record a voice message" and "Stop recording" (as built).
- Select: keeps its `<label class="sr-only">Language spoken</label>`. The visible chip text is `aria-hidden` (the select already says the value).
- Discard: "Discard recording". Retry: "Try again".
- Language names carry `lang` (`<option lang="ko">`, the tag, the chip), so a screen reader pronounces 한국어 as Korean.

**Screen readers.** The timer is not announced. The live region (`role="status"`, hidden visually) gets one sentence per change:

- "Recording. Press the microphone again to stop."
- "Recording stopped. Uploading."
- "Transcribing."
- "Transcript added to the message. Heard as Korean. Check it, then send." (the "Heard as" part only for Auto)
- "Recording discarded."

Errors are announced by the existing `role="alert"` line.

**Keyboard.** Tab order: paperclip, mic, language (or discard while recording), text of the bar, Send. Space or Enter toggles the mic. `Escape` while recording, with focus anywhere in the composer, discards (same as ✕). The select works with arrows and type-ahead as any select. No new shortcuts otherwise.

**Focus after the transcript arrives**

- Desktop (not touch): focus moves to the text box with the caret at the end, so the person can fix a word and press ⌘ Return. Only if focus is still on the mic button or nowhere; if they moved to something else, focus is left alone.
- Touch (iPhone): focus is not moved. Focusing the box would raise the keyboard over the room, and iOS ignores it outside a tap anyway. The text is visible above the bar and Send is one tap away; tapping the text edits it.
- After an error, focus stays on the mic so pressing it again retries.
- When recording starts, focus stays on the mic button (now Stop).

**Themes.** Only existing variables, so all five themes work in light and dark with no per-theme rules:

| Thing | Variable |
|---|---|
| Chip text, status text | `--text-muted` (not `--text-faint`: this is 11 px text and must stay readable) |
| Chip border; hover | `--border`; `--bg-subtle` and `--text` on hover, like `.icon-btn:hover` |
| Chip focus | the app's `:focus-visible` outline, drawn on the chip with `:focus-within` |
| Recording dot, stop button | `--danger` |
| Timer in the last 30 s | `--warning` |
| Disabled mic and chip | `opacity: .5` |
| Language tag on a message | the existing `.tag` (`--bg-subtle`, `--border`, `--text-muted`) |
| Errors | the existing `.field-error` (`--danger`) |

The recording state is never colour alone: the icon changes from mic to stop, the title changes and the timer shows.

---

## 6. Changes to make

> As built: the migration is `0072_voice_language.sql` (0071 went to #0121); `sendKeys` in `internal/web/room.go` became `composerPrefs`, which fills the send keys and the voice fields together; the recording dot is a `.voice-dot` span inside the status rather than `::before`, so the status text reads `● 0:07 / 5:00`.

**Database** — `internal/db/migrations/0071_voice_language.sql`

- `ALTER TABLE member_prefs ADD COLUMN voice_language text NOT NULL DEFAULT 'auto';`
- `ALTER TABLE assets ADD COLUMN language text NOT NULL DEFAULT '';`

**Go**

- New `internal/voice/languages.go`: `type Language struct{ Code, Native, English string }`, `var Languages`, `func Name(code string) (native, english string)`.
- `internal/store/prefs.go`: `Prefs.VoiceLanguage` (`json:"voice_language"`), `DefaultPrefs` `auto`, a `PrefSettings` entry (key `voice_language`, description "The language you speak in voice messages", values `auto` "Detect the language" plus one per `voice.Languages`), and the column in `Prefs` and `SetPrefs` SQL (default it when empty, as `AgentsView` does).
- `internal/store/assets.go`: `Asset.Language` (`json:"language,omitempty"`), add to `assetCols` and the scan; new `SetAssetLanguage(ctx, assetID, uploaderID, lang)`.
- `internal/api/transcribe.go`: after a successful answer, take `res.Language` (or the request's language when empty); if the caller is the uploader, call `SetAssetLanguage`. The response is unchanged (`text`, `language`, `duration_s`).
- `internal/web/room.go`: `Composer.VoiceLang` (from the viewer's prefs, next to `sendKeys`) and `Composer.Languages` (`voice.Languages`).
- `internal/web/view.go`: `fileView.Lang`, `LangName`, `LangEnglish`, filled from `Asset.Language`.
- `web/templates/profile.html`: a "Voice messages" field with a `.select` named `voice_language` (shown when voice is on), and its handler alongside the other prefs.
- `internal/discovery/agents.md` (Preferences: add `voice_language` to the example error list), `docs/kolo.md`, `docs/configuration.md` if it lists prefs, and `issues/0120.md` (Behavior and Testing).

**Template** — `web/templates/room.html`

- Composer `<form>`: add `data-voice-lang="{{.VoiceLang}}"`.
- In `[data-voice]`: wrap the select as `<span class="voice-lang" data-voice-chip><span class="voice-lang-label" aria-hidden="true" data-voice-lang-label>Auto</span><select class="voice-lang-select" …>`; build options from `.Languages` (`Auto` with value `auto`, then an "All languages" optgroup); add `button[data-voice-cancel]` (hidden), `button[data-voice-retry]` (hidden), make `[data-voice-status]` `aria-hidden="true"` without `role`, add `span.sr-only[role=status][data-voice-live]`.
- `msg-li`: after `audio.attach-audio`, `{{if .Lang}}<span class="tag voice-tag" lang="{{.Lang}}" title="Spoken language: {{.LangEnglish}}"><span class="sr-only">Spoken language: </span>{{.LangName}}</span>{{end}}`.
- New icon `web/static/icons/stop.svg` (a filled rounded square, same 16 px frame as `mic.svg`); render both icons in the button and show one by class.

**CSS** — `web/static/css/agora.css`, the `.composer-voice` block (replace `.composer-voice-lang`)

- `.voice-lang` (relative, inline-flex, 28 px high, `max-width: 6.5em`, border, `--text-muted`, `--fs-xs`), `.voice-lang-label` (ellipsis, `▾` via `::after`), `.voice-lang-select` (absolute, inset 0, `opacity: 0`, `font-size: 16px`), `.voice-lang:focus-within` (focus outline), `.voice-lang.is-disabled`.
- `.composer-voice .icon-btn.is-recording` (keep), `.icon-btn .icon-stop { display: none }` and the swap under `.is-recording`.
- `.composer-voice-status.is-recording::before` (the dot, with a pulse inside `@media (prefers-reduced-motion: no-preference)`), `.composer-voice-status.is-near-limit { color: var(--warning) }`; change its colour to `--text-muted`.
- `.voice-tag { margin: 4px; align-self: center; }`.

**JS** — `web/static/js/agora.js`, in `setupVoice`

- `effectiveLang()`: room `localStorage` value, else `form[data-voice-lang]`, else `auto`. Store `auto` explicitly; read `''` as unset.
- `setLang(code, fromUser)`: set the select and the chip label, keep `settle()` (the 0080 reload check), save the room choice, push to `agora.voice-lang.recent`, PATCH `voice_language` when the preference is `auto` and the pick isn't, update the other composer of the same room, and call `redo()` when in review.
- `buildYours()`: fill the "Yours" optgroup.
- `setState(name, detail)`: one function for `idle | recording | uploading | transcribing | review | error`; it sets the button class and labels, shows or hides chip, cancel and retry, enables or disables mic, chip and Send, and writes the status text and the live sentence. Replaces `recording()` and the scattered `setStatus()` calls.
- `clock()`: text `0:07 / 5:00`, `is-near-limit` from 4:30, stop at 5:00 with a `hitLimit` flag.
- `cancel()`: set `discarded`, stop; `finish()` returns early when `discarded`. `Escape` in the composer calls it while recording.
- `start()`: map `getUserMedia` error names to the messages in section 2.
- `transcribe(up)`: send `language: ''` for `auto`; on success remember `{up, inserted, before}` for `redo()`, set review with `data.language`, focus the box on non-touch; on `no_speech` remove the upload (factor the chip's ✕ handler in `addFile` into `removeUpload(up)`); on unavailable show retry; on any error clear `wantSend`.
- `redo()`: only if `ta.value` still ends with the inserted text; restore `before`, transcribe again.
- `prefs.updated` handler (line ~3456): set `data-voice-lang` on composer forms and re-run each composer's `effectiveLang()`.

**Tests**

- `scripts/ui/earshot.py`: answer `language` from the request's field (default `ko`), and add `POST /earshot/_next {"status":422,"code":"no_speech"}` to set the next answer, so errors can be tested.
- `scripts/ui/chromium.mjs`, extending the existing voice block:
  - the chip reads `Auto`, then `한국어` after choosing `ko`; after a reload it still reads `한국어`; `GET /api/v1/me/prefs` now has `voice_language: "ko"`; a second room's composer starts on `한국어`;
  - while recording: `aria-pressed="true"`, the status matches `/^● \d:\d\d \/ 5:00$/`, the chip is hidden, Send is disabled;
  - discard: nothing is attached and the box is unchanged;
  - after the transcript: the status reads `Check the text`, focus is in the textarea, the live region contains "Transcript added";
  - with Auto: the status reads `Heard as 한국어`;
  - redo: change the chip to English in review, the transcribe request is sent again with `en`;
  - the sent message has `.voice-tag` with text `한국어` and `lang="ko"`;
  - `_next` 422: the error line reads "No speech was heard…" and no file chip remains; `_next` 503: "Try again" is shown, the chip remains, pressing it inserts the transcript;
  - at 375 px wide: `.composer-bar` does not overflow (`scrollWidth <= clientWidth`) in idle and recording, and the select's computed font size is 16 px.
- `internal/api`: `TestTranscribe` — the uploader's call stores `language` on the asset and a non-uploader's doesn't; prefs test — `voice_language` accepts `auto` and `ko`, rejects `xx1`, and the default is `auto`.
- `internal/web`: a message with a transcribed clip renders `.voice-tag`; one without doesn't.
- By hand on a real iPhone (still open from #0120): record in Safari, the picker opens without zooming, permission denial shows the message, the player plays the M4A.

**Order of work** (about half a day): migration and prefs (1 h); asset language and the tag (45 min); template, CSS and chip (1 h); `setState`, cancel, errors, retry, redo (1.5 h); tests (1 h).
