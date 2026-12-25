# UI testing

Agora's UI tests drive real browsers against a local Agora with mock
accounts. They run before every deploy: `deploy/build-release.sh --test`
runs them, and `deploy/deploy.sh` refuses a release whose UI tests did not
pass.

| Suite | Browser | Where it runs | What it covers |
|---|---|---|---|
| Chromium, desktop | headless Chromium, 1280×800 | the host | open rooms from the sidebar, type, send; the room picker: floors as headings, typing a floor's name lists its rooms, opening another floor's room moves the sidebar, Waiting elsewhere, Alt+↓/↑; artifacts: the viewer fills the window, Share, public and signed out; the Turn on notifications button, with the permission prompt and the push service stood in for |
| Chromium, phone | headless Chromium, 390×844 touch | the host | the room menu, type, send; the ☰ dot; the room picker from the room's title, a bottom sheet that opens without the keyboard; the page fits the screen; a stand-in on-screen keyboard opened the ways Safari opens it; the artifact viewer fills the screen; the starter room's Getting started card fits |
| Without email | headless Chromium, phone-sized, virtual passkeys | the host | a second, empty Agora with no mail server: `agora setup-link` makes the admin with a passkey, who signs in again and invites someone; a recovery link lets them back in (0207) |
| iOS Safari | Safari on an iPhone Simulator, with the real on-screen keyboard | a disposable Tart VM | sign in, open a room from the menu, type, send; the composer stays above the keyboard |

Run them all:

```sh
scripts/ui-test.sh            # Chromium desktop + phone, then iOS Safari in a VM
scripts/ui-test.sh --chromium # the host suites only (seconds; for iterating)
```

Each run builds Agora from the working tree, starts it on a free port with a
fresh database, seeds an account and rooms (`scripts/ui/seed.py`), runs the
suites, and removes everything. Screenshots land in `build/ui-tests/<run>/`.

## Requirements

- Postgres on `localhost:5432` (the run creates and drops its own database).
- Node 22 or later and Python 3.
- Chromium: `CHROME`, or a Playwright `chromium_headless_shell` or `chromium`
  in its cache (`npx playwright install chromium-headless-shell`).
- For iOS Safari: [Tart](https://tart.run), a macOS golden image with Xcode
  and an iOS Simulator runtime (see below), and `xcodegen` on the host.

## Why a VM for iOS Safari

XCUITest loads its automation support into the GUI apps running in the
session it tests in. On a Mac someone works on, that can disturb or crash
their apps. A Tart guest is a separate macOS with its own window server,
apps and privacy database, so whatever the tests load stays in the guest.
A guest cloned for one run and deleted afterwards also can't build up
state or approvals between runs.

Why XCUITest and not WebDriver: XCUITest drives Safari the way a person
does: real taps, the real on-screen keyboard, and the keyboard's real frame
to compare the composer against. `safaridriver` can't attach to the
Simulator when the guest's Safari and the Simulator's iOS versions differ,
which is the normal state of a prebuilt image.

## How the Safari run works

```
host                                         Tart guest (macOS)
─────────────────────────────────           ──────────────────────────────────
agora  127.0.0.1:PORT                        iPhone Simulator ─ Safari
  ▲                                            │ http://localhost:PORT
  │ forward.py  <bridge IP>:PORT  ◄──────────  forward.py  127.0.0.1:PORT
```

1. Clone the golden image (APFS copy-on-write, seconds), boot it headless
   with `--no-graphics --no-audio`, and mount a per-run export directory
   read-only (`--dir=run:<export>:ro`). The export holds the test project
   and nothing else: no working copy, no secrets.
2. Agora listens on loopback only, and its base URL must be a domain name
   (WebAuthn), so everything uses `http://localhost:PORT`. Two relays
   (`scripts/ui/forward.py`) make that true inside the guest: the guest's
   localhost to the host's bridge address, and the bridge address to the
   host's loopback. Safari in the Simulator shares the guest's network.
3. In the guest: boot an iPhone Simulator and run
   `xcodebuild test` on `tests/ios-safari` (generated with `xcodegen` on the
   host). The test gets its URL, account and room through `TEST_RUNNER_*`
   environment variables.
4. Stream the result bundle and screenshots back with
   `tart exec … tar -cf - | tar -x`, never through the read-only share.
5. On exit, by trap: stop and delete the clone, stop the relays and Agora,
   drop the database, remove the export.

A run takes a few minutes: boot ~15 s, first build of the test project
~1–2 min, Simulator boot ~30 s, the test ~1 min.

## The golden image

Any macOS image with Xcode and an iOS Simulator runtime works.
[Cirrus Labs](https://github.com/cirruslabs/macos-image-templates) publishes
them as `ghcr.io/cirruslabs/macos-<release>-xcode:<xcode version>`. Their
tags follow the Xcode version, not macOS, so check the tag list for the
Xcode you need.

```sh
brew install cirruslabs/cli/tart
tart clone ghcr.io/cirruslabs/macos-tahoe-xcode:27 uitest-golden   # ~60 GB download
tart run uitest-golden --no-graphics --no-audio &
until tart exec uitest-golden true 2>/dev/null; do sleep 5; done
```

Then, in the guest (`tart exec uitest-golden …`), make it fit for unattended
runs and check it:

```sh
sudo automationmodetool enable-automationmode-without-authentication
sudo DevToolsSecurity -enable
defaults -currentHost write com.apple.screensaver idleTime -int 0
sudo sysadminctl -screenLock off -password admin
sudo pmset -a sleep 0 displaysleep 0 disksleep 0

automationmodetool          # must say authentication is NOT required
stat -f %Su /dev/console    # the auto-login user (admin)
xcrun simctl list runtimes  # an iOS runtime must be listed
```

Keep the image anonymous: no Apple ID, nothing signed in, no secrets. The
image's default `admin`/`admin` login is only reachable on Tart's VM network;
turn off Remote Login if you don't use SSH (`tart exec` doesn't need it).

Stop it, and from then on only clone it:

```sh
tart stop uitest-golden
```

`scripts/ui-test.sh` uses `uitest-golden`, or `TART_GOLDEN`. If a
`tart-golden` helper is on `PATH` it asks that for the name instead.

### Sharing a host

Only one Agora UI-test VM runs at a time on a host, deploys included: a run queues on a lock (`~/.local/state/agora-uitest-vm.lock`, taken with `shlock`, so a killed run's lock is taken over) before it asks `tart-lease` for a slot. Every way a run ends cleans up: a normal exit, a failure, Ctrl-C, kill, or a closed Pane or terminal (HUP). The cleanup stops and deletes the clone, the local Agora, its database, and the relays. Only a SIGKILL skips it, and the next run's sweep removes the clone it leaves behind.

Apple allows two macOS guests at a time per host, and each takes the memory
it's given plus ~3 GB. If a `tart-lease` helper is on `PATH`, the run waits
for a slot before cloning; otherwise it refuses to start while another VM
is running.

## Things learned the hard way

- **Always `--no-audio`.** Without it the guest's audio plays on the host.
- **Directory shares drop symlinks.** Copy a single archive through a share,
  never a tree with symlinks (an `.app`, an Xcode).
- **The host's login keychain must be unlocked** for Virtualization.framework
  to boot a macOS guest. Locked, it fails with a misleading
  `Code=-9 "Failed to create new HostKey"`.
- **A SIGKILL skips the cleanup trap**, so each run first sweeps clones left
  by earlier runs, matching only its own run-id shape, never the golden,
  and only when the run that made the clone (the pid at the end of its
  name) is gone: two runs can overlap, and one must not delete the other's
  VM.
- **Regenerate the test project every run.** A source file added after
  `xcodegen generate` isn't in the project, and the test bundle builds with
  no executable ("couldn't be loaded because its executable couldn't be
  located").
- **One retry for the Safari test.** `xcodebuild -retry-tests-on-failure -test-iterations 2`: a real regression fails both attempts and still blocks the deploy; a one-off timing hiccup in the Simulator doesn't cost a whole build. Simulator UI is asynchronous: wait for a field's `hasKeyboardFocus` before typing, and tolerate a sheet that goes away by itself (read a `snapshot()`, which throws, rather than asking a vanished element, which fails the test).
- **Open pages through the test host app**, not Safari's address bar, whose
  layout changes between iOS releases. The host app hands `OPEN_URL` to
  `UIApplication.open`.

## Writing tests

- **Chromium** (`scripts/ui/chromium.mjs`): plain DevTools protocol over
  Node's built-in WebSocket, no dependencies. Prefer real input
  (`Input.dispatchMouseEvent`, `Input.insertText`) over calling `click()`
  from script.
- **Voice** (`scripts/ui/voice.mjs`): each case is a Chromium of its own whose
  microphone plays a made-up voice, so nothing listens to the room you are in.
  `ONLY="a pause"` runs the cases with that in their name. The VM has no
  microphone or sound, so `ui-test.sh` builds Agora with
  `scripts/ui/fake-mic.js` in front of `listen.mjs`, which only an iPhone uses.
- **iOS Safari** (`tests/ios-safari/UITests`): find web content through
  `safari.webViews` by accessible label (`aria-label`, link text, button
  text). Give new controls labels; that is also what screen readers use.
- A layout change, a CSS change or a change to `agora.js` must pass all
  three suites before it is deployed.
