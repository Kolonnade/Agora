package runner

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/client"
	"github.com/Kolonnade/Karyatid/cli"
)

// mcpCallerCLI is a fake Claude Code that calls kolo's local MCP server
// the way the real one does: it reads the URL and run token from its
// --mcp-config file and makes the JSON-RPC calls listed in $bin/calls (one
// per line), appending each answer to $bin/out. With $bin/hang it then
// hangs, as a run that times out.
const mcpCallerCLI = `cfg=""; prev=""
for a in "$@"; do [ "$prev" = --mcp-config ] && cfg="$a"; prev="$a"; done
d=$(dirname "$0")
url=$(sed 's/.*"url":"\([^"]*\)".*/\1/' "$cfg")
tok=$(sed 's/.*Bearer \([^"]*\)".*/\1/' "$cfg")
hdr="$d/hdr.$$"
post() { curl -s -H "Authorization: Bearer $tok" -H 'Content-Type: application/json' -H 'Accept: application/json, text/event-stream' -H 'MCP-Protocol-Version: 2025-06-18' "$@" "$url"; }
post -D "$hdr" -o /dev/null -d '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"fake","version":"1"}}}'
sid=$(grep -i '^mcp-session-id:' "$hdr" | cut -d' ' -f2 | tr -d '\r')
rm -f "$hdr"
post -H "Mcp-Session-Id: $sid" -o /dev/null -d '{"jsonrpc":"2.0","method":"notifications/initialized"}'
while IFS= read -r c; do
  [ -n "$c" ] && post -H "Mcp-Session-Id: $sid" -d "$c" >> "$d/out"
  echo >> "$d/out"
done < "$d/calls"
[ -f "$d/hang" ] && sleep 30
echo '{"type":"result","is_error":false,"result":"ok","session_id":"sess-mail"}'`

const (
	readMail   = `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"mailbroker_list_threads","arguments":{"group":"Boat Project"}}}`
	shareThing = `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"agora_call","arguments":{"tool":"share_artifact","arguments":{"artifact":"x"}}}}`
	refusedMsg = "after reading third-party content"
)

// mailSetup is a runner with a fake Claude Code (mcpCallerCLI) and a
// connected mail server for elliot.
func mailSetup(t *testing.T) *setup {
	t.Helper()
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("needs curl")
	}
	s := newSetup(t, cli.Claude, mcpCallerCLI)
	mail := fakeMail(t)
	m, err := ParseMCPServer(`{"name":"mailbroker","url":"` + mail.URL + `","agents":["elliot"],"tools":["list_threads"]}`)
	if err != nil {
		t.Fatal(err)
	}
	s.r.MCPServers = []MCPServer{*m}
	s.r.MCPKey = func(name string) (string, error) {
		if name != "mailbroker" {
			return "", errors.New("no key")
		}
		return fakeMailKey, nil
	}
	s.r.Version = "test"
	s.r.state, _ = LoadState(filepath.Join(s.dir, "state.json"))
	return s
}

// mailRun is a run of elliot its owner started (so it gets the connected
// server), making the calls given.
func (s *setup) mailRun(t *testing.T, id string, calls ...string) (*Run, string, error) {
	t.Helper()
	os.WriteFile(filepath.Join(s.bin, "calls"), []byte(strings.Join(calls, "\n")+"\n"), 0o644)
	os.Remove(filepath.Join(s.bin, "out"))
	run := sampleRun()
	run.ID = id
	run.Trigger.Author = client.Author{Handle: "brennan", Name: "Brennan"}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	_, err := s.r.Execute(ctx, run)
	out, _ := os.ReadFile(filepath.Join(s.bin, "out"))
	return run, string(out), err
}

func (s *setup) savedSession(t *testing.T) Session {
	t.Helper()
	st, _ := LoadState(filepath.Join(s.dir, "state.json"))
	ss, _ := st.Get("ag1", "r1", cli.Claude)
	return ss
}

// TestResumedSessionStaysUntrusted (0166): a run that read a connected
// server's content leaves its session marked, and the next run that
// resumes it is narrowed from its first call, not only after it reads
// mail again. Only a fresh session clears the mark.
func TestResumedSessionStaysUntrusted(t *testing.T) {
	s := mailSetup(t)

	// Run 1 reads mail, then is narrowed (0138).
	run1, out, err := s.mailRun(t, "run-1", readMail, shareThing)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "threads of Boat Project") || !strings.Contains(out, refusedMsg) || !run1.isUntrusted() {
		t.Fatalf("run 1 not narrowed after reading mail (untrusted=%v):\n%s", run1.isUntrusted(), out)
	}
	if ss := s.savedSession(t); ss.SessionID != "sess-mail" || !ss.Untrusted {
		t.Errorf("session not saved as untrusted: %+v", ss)
	}

	// Run 2 resumes that session and reads nothing: its first outward
	// call is refused all the same, and its network narrows.
	run2, out, err := s.mailRun(t, "run-2", shareThing)
	if err != nil {
		t.Fatal(err)
	}
	if args, _ := os.ReadFile(s.argsF); !strings.Contains(string(args), "--resume\nsess-mail\n") {
		t.Fatalf("run 2 did not resume:\n%s", args)
	}
	if !run2.isUntrusted() || !strings.Contains(out, refusedMsg) {
		t.Errorf("run 2 resumed a session that read mail but started un-narrowed (untrusted=%v):\n%s", run2.isUntrusted(), out)
	}
	if ss := s.savedSession(t); !ss.Untrusted || ss.Turns != 2 {
		t.Errorf("mark lost after run 2: %+v", ss)
	}

	// A fresh session (here: the instructions changed) clears the mark.
	s.r.SessionTurns = 0
	os.WriteFile(filepath.Join(s.bin, "calls"), []byte(shareThing+"\n"), 0o644)
	os.Remove(filepath.Join(s.bin, "out"))
	run3 := sampleRun()
	run3.ID = "run-3"
	run3.Trigger.Author = client.Author{Handle: "brennan", Name: "Brennan"}
	run3.Agent.Instructions += " Be brief."
	if _, err := s.r.Execute(context.Background(), run3); err != nil {
		t.Fatal(err)
	}
	out3, _ := os.ReadFile(filepath.Join(s.bin, "out"))
	if args, _ := os.ReadFile(s.argsF); strings.Contains(string(args), "--resume") {
		t.Fatalf("run 3 resumed:\n%s", args)
	}
	if run3.isUntrusted() || strings.Contains(string(out3), refusedMsg) {
		t.Errorf("a fresh session started narrowed:\n%s", out3)
	}
	if ss := s.savedSession(t); ss.Untrusted || ss.Turns != 1 {
		t.Errorf("fresh session kept the mark: %+v", ss)
	}
}

// TestFailedRunMarksItsSession (0166): a resumed run that reads mail and
// then fails (here: times out) saves no new session, but its CLI session
// holds the mail: the saved one is marked all the same.
func TestFailedRunMarksItsSession(t *testing.T) {
	s := mailSetup(t)
	if _, _, err := s.mailRun(t, "run-1"); err != nil {
		t.Fatal(err)
	}
	if ss := s.savedSession(t); ss.SessionID != "sess-mail" || ss.Untrusted {
		t.Fatalf("run 1: %+v", ss)
	}
	os.WriteFile(filepath.Join(s.bin, "hang"), nil, 0o644)
	s.r.Timeout = 3 * time.Second
	run2, out, err := s.mailRun(t, "run-2", readMail)
	if err == nil || !run2.isUntrusted() || !strings.Contains(out, "threads of Boat Project") {
		t.Fatalf("run 2 should read mail and fail: %v, untrusted=%v\n%s", err, run2.isUntrusted(), out)
	}
	if ss := s.savedSession(t); ss.SessionID != "sess-mail" || !ss.Untrusted {
		t.Errorf("the session the failed run resumed is not marked: %+v", ss)
	}
}

// TestStateUntrustedCompat (0166): a state file from before the mark loads
// as not marked; MarkUntrusted touches only the session it names.
func TestStateUntrustedCompat(t *testing.T) {
	p := filepath.Join(t.TempDir(), "state.json")
	os.WriteFile(p, []byte(`{"sessions":{"ag1/r1":{"runtime":"claude","session_id":"s1","last_seq":3}}}`), 0o600)
	st, err := LoadState(p)
	if err != nil {
		t.Fatal(err)
	}
	ss, ok := st.Get("ag1", "r1", cli.Claude)
	if !ok || ss.Untrusted {
		t.Fatalf("old state: %+v %v", ss, ok)
	}
	st.MarkUntrusted("ag1", "r1", "other")
	if ss, _ := st.Get("ag1", "r1", cli.Claude); ss.Untrusted {
		t.Fatal("marked a different session")
	}
	st.MarkUntrusted("ag1", "r1", "s1")
	st2, _ := LoadState(p)
	if ss, _ := st2.Get("ag1", "r1", cli.Claude); !ss.Untrusted || ss.LastSeq != 3 {
		t.Fatalf("not marked: %+v", ss)
	}
	b, _ := os.ReadFile(p)
	if !strings.Contains(string(b), `"untrusted": true`) {
		t.Errorf("state file: %s", b)
	}
}

// TestUntrustedResumeEveryRuntime (0166): the mark is the session's, so a
// resumed Claude Code, Codex or OpenCode session starts narrowed alike.
func TestUntrustedResumeEveryRuntime(t *testing.T) {
	for rt, c := range map[string]struct{ body, resume string }{
		cli.Claude: {`echo '{"type":"result","is_error":false,"result":"ok","session_id":"S1"}'`, "--resume\nS1\n"},
		cli.Codex: {`while [ $# -gt 0 ]; do if [ "$1" = -o ]; then printf ok > "$2"; fi; shift; done
echo '{"type":"thread.started","thread_id":"S1"}'
echo '{"type":"item.completed","item":{"type":"agent_message","text":"ok"}}'`, "resume\n"},
		cli.OpenCode: {`if [ "$1" = models ]; then exit 0; fi
echo '{"type":"text","sessionID":"S1","part":{"messageID":"m1","type":"text","text":"ok"}}'`, "-s\nS1\n"},
	} {
		t.Run(rt, func(t *testing.T) {
			s := newSetup(t, rt, c.body)
			s.r.state, _ = LoadState(filepath.Join(s.dir, "state.json"))
			mk := func(id string) *Run {
				run := sampleRun()
				run.ID = id
				run.Agent.Runtime = rt
				return run
			}
			if _, err := s.r.Execute(context.Background(), mk("run-1")); err != nil {
				t.Fatal(err)
			}
			ss, ok := s.r.state.Get("ag1", "r1", rt)
			if !ok || ss.SessionID != "S1" {
				t.Fatalf("no session: %+v", s.r.state.Sessions)
			}
			// A run in it read a connected server (as a failed run leaves it).
			s.r.state.MarkUntrusted("ag1", "r1", "S1")
			run2 := mk("run-2")
			if _, err := s.r.Execute(context.Background(), run2); err != nil {
				t.Fatal(err)
			}
			args, _ := os.ReadFile(s.argsF)
			if !strings.Contains(string(args), c.resume) {
				t.Fatalf("not resumed:\n%s", args)
			}
			if !run2.isUntrusted() {
				t.Error("resumed an untrusted session un-narrowed")
			}
			if ss, _ := s.r.state.Get("ag1", "r1", rt); !ss.Untrusted {
				t.Errorf("mark lost: %+v", ss)
			}
		})
	}
}
