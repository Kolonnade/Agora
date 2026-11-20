# Update kolo on a Mac (Intel or Apple Silicon)

Agora has a new kolo with a `kolo update` command. kolo builds older than this
one don't have the command, so you install the new one by hand **once**. After
that, `kolo update` does it.

This takes about two minutes. It doesn't touch your Agora key or settings.

## 1. Check which Mac you have

```sh
sysctl -n hw.optional.arm64 2>/dev/null || echo 0
```

- `1` → **Apple Silicon** (M1, M2, M3, M4…). Your file is `kolo-darwin-arm64`.
- `0` → **Intel**. Your file is `kolo-darwin-amd64`.

Don't go by `uname -m`: a Terminal running under Rosetta reports `x86_64` on
an Apple Silicon Mac too.

Set it for the next steps:

```sh
if [ "$(sysctl -n hw.optional.arm64 2>/dev/null)" = 1 ]; then F=kolo-darwin-arm64; else F=kolo-darwin-amd64; fi
echo $F
```

## 2. Find the kolo you're running

```sh
which -a kolo
/usr/libexec/PlistBuddy -c "Print :ProgramArguments:0" ~/Library/LaunchAgents/dev.kolonnade.kolo.runner.plist 2>/dev/null
```

The second line is the kolo your runner service uses, usually
`~/.local/bin/kolo` or `/usr/local/bin/kolo`. Update that one. If `which -a`
lists more than one kolo, update each, or remove the extras so your terminal and
the runner run the same kolo.

```sh
K=~/.local/bin/kolo     # or /usr/local/bin/kolo: whatever step 2 printed
```

## 3. Wait until no agent is working

Restarting the runner stops a run in progress, and that run's reply is never
posted. Check that nothing is running:

```sh
tail -n 5 ~/Library/Logs/kolo-runner.log
pgrep -P "$(pgrep -f 'kolo.* runner' | head -1)" || echo "idle"
```

Go on when it prints `idle` and the log's last run says `finished`.

## 4. Download, check and install

```sh
cd "$(mktemp -d)"
curl -fsSLO "https://agora.sstools.co/downloads/$F"
curl -fsSLO https://agora.sstools.co/downloads/SHA256SUMS
grep " $F\$" SHA256SUMS | shasum -a 256 -c -      # must print: OK
install -m 0755 "$F" "$K"
"$K" version
```

If `shasum` doesn't print `OK`, stop: the download is damaged, and nothing was
installed.

If `install` says `Permission denied`, kolo is in a folder owned by root
(`/usr/local/bin`). Run that line as `sudo install -m 0755 "$F" "$K"`.

Don't use `curl … /install | sh` to update. It also runs `kolo connect`, which
asks you to approve the computer again and makes a new key.

## 5. Restart the runner

```sh
launchctl kickstart -k gui/$(id -u)/dev.kolonnade.kolo.runner
tail -n 5 ~/Library/Logs/kolo-runner.log
```

The log should end with `serving @…` and `waiting for runs`. If you also run
`kolo daemon` as a service, restart it too:
`launchctl kickstart -k gui/$(id -u)/dev.kolonnade.kolo`.

## 6. Check it worked

```sh
kolo update --check
```

It should say kolo **is the build https://agora.sstools.co serves; nothing to
do**. On the Runners page in Agora, your computer shows the new kolo version
within a minute.

## From now on

```sh
kolo update
```

It downloads the server's build for your Mac, checks it against `SHA256SUMS`,
replaces kolo, and restarts the runner. As in step 3, wait until no agent is
working first. Add `--check` to only see whether there's an update, and
`--no-restart` to restart the runner yourself. If kolo is in
`/usr/local/bin`, run `sudo kolo update`.

kolo never updates itself. When Agora has a newer build, the runner's log says
`a newer kolo is available … run kolo update`.

## If something goes wrong

- **The runner doesn't come back:** look at `~/Library/Logs/kolo-runner.log`.
  Running `launchctl print gui/$(id -u)/dev.kolonnade.kolo.runner` shows whether
  it's loaded.
- **macOS says kolo "can't be opened":** that only happens to a file downloaded
  with a browser. Clear it with `xattr -d com.apple.quarantine "$K"`.
  Downloads made with `curl` aren't quarantined.
- **Go back to the old kolo:** keep a copy before step 4
  (`cp "$K" ~/kolo-previous`). To go back, copy it back and restart the
  runner (step 5).
