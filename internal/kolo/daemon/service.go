package daemon

import (
	"fmt"
	"html"
	"path/filepath"
	"strings"
)

// LaunchdLabel is the launchd job label.
const LaunchdLabel = "dev.kolonnade.kolo"

// Launchd returns a LaunchAgent plist that runs `kolo daemon` at login and
// keeps it running. exe is the kolo binary; home the user's home directory.
func Launchd(exe, home, path string) string {
	x := html.EscapeString
	log := filepath.Join(home, "Library", "Logs", "kolo-daemon.log")
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<!--
  Save as ~/Library/LaunchAgents/%[1]s.plist, then:
    launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/%[1]s.plist
  Stop with:
    launchctl bootout gui/$(id -u)/%[1]s
  A LaunchAgent runs in your login session, so kolo can read its keys from
  the login Keychain.
-->
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>%[1]s</string>
  <key>ProgramArguments</key>
  <array>
    <string>%[2]s</string>
    <string>daemon</string>
  </array>
  <key>EnvironmentVariables</key>
  <dict>
    <key>PATH</key>
    <string>%[3]s</string>
  </dict>
  <key>WorkingDirectory</key>
  <string>%[4]s</string>
  <key>RunAtLoad</key>
  <true/>
  <key>KeepAlive</key>
  <true/>
  <key>ThrottleInterval</key>
  <integer>10</integer>
  <key>ProcessType</key>
  <string>Background</string>
  <key>StandardOutPath</key>
  <string>%[5]s</string>
  <key>StandardErrorPath</key>
  <string>%[5]s</string>
</dict>
</plist>
`, LaunchdLabel, x(exe), x(path), x(home), x(log))
}

// Systemd returns a systemd user unit for `kolo daemon`.
func Systemd(exe, path string) string {
	q := func(s string) string {
		if strings.ContainsAny(s, " \t\"\\") {
			return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
		}
		return s
	}
	return fmt.Sprintf(`# Save as ~/.config/systemd/user/kolo.service, then:
#   systemctl --user daemon-reload
#   systemctl --user enable --now kolo.service
#   journalctl --user -u kolo -f
# To keep it running while you are logged out: loginctl enable-linger $USER
[Unit]
Description=kolo daemon: run local agents for Agora inbox items
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
ExecStart=%s daemon
Environment=%s
Restart=always
RestartSec=10
# kolo reads keys from ~/.config/kolo/credentials.json (mode 0600).

[Install]
WantedBy=default.target
`, q(exe), q("PATH="+path))
}

// ServicePath is a PATH for the service that finds common tool locations
// (claude, opencode, batty, kolo itself) even though launchd and systemd start with a
// minimal PATH.
func ServicePath(home, exeDir string) string {
	dirs := []string{exeDir, filepath.Join(home, ".local", "bin"), filepath.Join(home, ".opencode", "bin"), filepath.Join(home, ".bun", "bin"), filepath.Join(home, "go", "bin"),
		"/opt/homebrew/bin", "/usr/local/bin", "/usr/bin", "/bin", "/usr/sbin", "/sbin"}
	seen := map[string]bool{}
	var out []string
	for _, d := range dirs {
		if d != "" && !seen[d] {
			seen[d] = true
			out = append(out, d)
		}
	}
	return strings.Join(out, ":")
}
