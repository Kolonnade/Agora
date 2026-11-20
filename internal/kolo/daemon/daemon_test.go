package daemon

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/client"
	"github.com/Kolonnade/Agora/internal/kolo/config"
	"github.com/Kolonnade/Agora/internal/kolo/kolotest"
)

func TestExec(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs /bin/sh")
	}
	dir := t.TempDir()
	t.Setenv("AGORA_KEY", "agora_ShouldNotLeak000")
	d := config.Daemon{Run: config.Command{"/bin/sh", "-c", `cat > in.json; printf '%s|%s|%s' "$AGORA_INBOX_ID" "$AGORA_KEY" "$EXTRA" > env.txt; pwd > pwd.txt`}, Dir: dir, Env: map[string]string{"EXTRA": "x"}}
	code, err := Exec(context.Background(), d, []byte(`{"id":3}`), map[string]string{"AGORA_INBOX_ID": "3"})
	if err != nil || code != 0 {
		t.Fatalf("exit %d err %v", code, err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "in.json")); strings.TrimSpace(string(b)) != `{"id":3}` {
		t.Errorf("stdin %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "env.txt")); string(b) != "3||x" {
		t.Errorf("env %q (AGORA_KEY must be cleared)", b)
	}
	real, _ := filepath.EvalSymlinks(dir)
	if b, _ := os.ReadFile(filepath.Join(dir, "pwd.txt")); strings.TrimSpace(string(b)) != real {
		t.Errorf("dir %q want %q", b, real)
	}

	code, err = Exec(context.Background(), config.Daemon{Run: config.Command{"/bin/sh", "-c", "exit 7"}}, nil, nil)
	if err != nil || code != 7 {
		t.Errorf("exit 7: %d %v", code, err)
	}
	start := time.Now()
	_, err = Exec(context.Background(), config.Daemon{Run: config.Command{"/bin/sh", "-c", "sleep 30"}, Timeout: "200ms"}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "timed out") || time.Since(start) > 5*time.Second {
		t.Errorf("timeout: %v after %s", err, time.Since(start))
	}
}

func TestAgentRunsAndAcks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs /bin/sh")
	}
	srv := kolotest.New()
	defer srv.Close()
	srv.AddItem(kolotest.Item(2, "mention", "general", "waiting before start"))
	dir := t.TempDir()
	// Item 9 fails, so it is not acknowledged; the others succeed.
	script := `cat >/dev/null; echo "$AGORA_INBOX_ID $AGORA_REASON $AGORA_ROOM $AGORA_THREAD_ID" >> log.txt; [ "$AGORA_INBOX_ID" != 9 ]`
	var mu sync.Mutex
	var logs []string
	a := &Agent{Profile: "fizz", Client: client.New(srv.URL, kolotest.Key),
		Config: config.Daemon{Run: config.Command{"/bin/sh", "-c", script}, Dir: dir, AckOnSuccess: true},
		Logf: func(f string, args ...any) {
			mu.Lock()
			logs = append(logs, f)
			mu.Unlock()
		}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()

	waitFor(t, func() bool { return len(srv.AckedIDs()) == 1 })
	srv.Deliver(kolotest.Item(9, "reply", "general", "this one fails"))
	srv.Deliver(kolotest.Item(10, "assignment", "ops", "task"))
	waitFor(t, func() bool { return len(srv.AckedIDs()) == 2 })
	time.Sleep(100 * time.Millisecond)
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := srv.AckedIDs(); got[0] != 2 || got[1] != 10 {
		t.Errorf("acked %v, want [2 10]", got)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "log.txt"))
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	want := []string{"2 mention general m-2", "9 reply general m-9", "10 assignment ops m-10"}
	if strings.Join(lines, "|") != strings.Join(want, "|") {
		t.Errorf("runs:\n%s\nwant\n%s", b, strings.Join(want, "\n"))
	}
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestServiceFiles(t *testing.T) {
	p := Launchd("/usr/local/bin/kolo", "/Users/me", "/usr/bin:/bin")
	for _, want := range []string{"<string>/usr/local/bin/kolo</string>", "<string>daemon</string>", LaunchdLabel, "KeepAlive", "/Users/me/Library/Logs/kolo-daemon.log"} {
		if !strings.Contains(p, want) {
			t.Errorf("plist lacks %q", want)
		}
	}
	u := Systemd("/home/me/go/bin/kolo", "/usr/bin:/bin")
	for _, want := range []string{"ExecStart=/home/me/go/bin/kolo daemon", "WantedBy=default.target", "Restart=always"} {
		if !strings.Contains(u, want) {
			t.Errorf("unit lacks %q", want)
		}
	}
	if u := Systemd("/home/my dir/kolo", "/bin"); !strings.Contains(u, `ExecStart="/home/my dir/kolo" daemon`) {
		t.Errorf("unquoted path: %s", u)
	}
}
