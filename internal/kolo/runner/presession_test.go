package runner

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/client"
)

// A session saved by a kolo from before the runtimes moved to Karyatid
// (0201) still resumes: the state file reads the same, the fingerprint of an
// unchanged agent is the same, and the id goes to the CLI as before. The
// fingerprints are the ones that kolo wrote.
func TestSessionsFromBefore0201Resume(t *testing.T) {
	for rt, c := range map[string]struct {
		fingerprint, answer string
		resume              []string
	}{
		"claude":   {"1f9ad7d85a3f1fb4", `echo '{"type":"result","is_error":false,"result":"ok","session_id":"sess-old"}'`, []string{"--resume", "sess-old"}},
		"codex":    {"43642393b5650b24", `echo '{"type":"thread.started","thread_id":"sess-old"}'; echo '{"type":"item.completed","item":{"type":"agent_message","text":"ok"}}'`, []string{"sess-old"}},
		"opencode": {"7035df8e710ebc74", `echo '{"type":"text","sessionID":"sess-old","part":{"messageID":"m","text":"ok"}}'`, []string{"-s", "sess-old"}},
	} {
		for _, live := range []bool{false, true} {
			s := newSetup(t, rt, c.answer)
			run := sampleRun()
			run.Agent.Runtime, run.Agent.Access = rt, "workspace"
			run.Agent.Owner = Person{ID: "u1", Handle: "alex"}
			run.Trigger.Author = client.Author{ID: "u1", Handle: "alex"}
			key := "r1"
			hosts := &specHosts{}
			if live {
				s.r.LiveRuntimes, s.r.Live = true, hosts
				liveTask(run)
				key = "queue:r1"
			}
			state := filepath.Join(s.dir, "state.json")
			os.WriteFile(state, fmt.Appendf(nil, `{"sessions":{"ag1/%s":{"runtime":%q,"session_id":"sess-old","last_seq":12,"updated_at":%q,"fingerprint":%q,"turns":1,"chars":9375,"seen":["m-root","m-2"]}}}`,
				key, rt, time.Now().UTC().Format(time.RFC3339Nano), c.fingerprint), 0o600)
			UseState(s.r, state)
			_, err := s.r.Execute(context.Background(), run)
			if live {
				if hosts.first(t).ResumeID != "sess-old" {
					t.Errorf("%s live: starts a new session (%v)", rt, err)
				}
				continue
			}
			if err != nil {
				t.Fatalf("%s: %v", rt, err)
			}
			b, _ := os.ReadFile(s.argsF)
			args := strings.Split(string(b), "\n")
			if i := slices.Index(args, c.resume[0]); i < 0 || !slices.Equal(args[i:i+len(c.resume)], c.resume) {
				t.Errorf("%s: %q not in the command: %.300q", rt, c.resume, args)
			}
			if rt == "codex" && !slices.Contains(args, "resume") {
				t.Errorf("codex: no resume in %.300q", args)
			}
		}
	}
}

// OpenCode 2 doesn't have the sessions of 1.x, and answers in an empty one
// without a word (0215): after an upgrade the next run starts a new session,
// so its prompt has the conversation again, and the run after that resumes.
func TestOpenCodeUpgradeStartsNewSession(t *testing.T) {
	for _, live := range []bool{false, true} {
		s := newSetup(t, "opencode", `echo '{"type":"text","sessionID":"sess-2","part":{"messageID":"m","text":"ok"}}'`)
		exe := s.r.Detector.Bins["opencode"]
		b, err := os.ReadFile(exe)
		if err != nil {
			t.Fatal(err)
		}
		os.WriteFile(exe, []byte(strings.Replace(strings.Replace(string(b), "echo 1.0.0", "echo opencode v2.6.7", 1), "models) exit;;", "models|auth) exit;;", 1)), 0o755)
		task := func() *Run {
			run := sampleRun()
			run.Agent.Runtime, run.Agent.Access = "opencode", "workspace"
			run.Agent.Owner = Person{ID: "u1", Handle: "alex"}
			run.Trigger.Author = client.Author{ID: "u1", Handle: "alex"}
			if live {
				liveTask(run)
			}
			return run
		}
		hosts := &specHosts{}
		if live {
			s.r.LiveRuntimes, s.r.Live = true, hosts
		}
		UseState(s.r, filepath.Join(s.dir, "state.json"))
		run := task()
		if err := s.r.state.Put("ag1", run.sessionScope(), Session{Runtime: "opencode", SessionID: "sess-1", LastSeq: 12, Seen: []string{"m-root", "m-2"}, Turns: 1, Fingerprint: sessionFingerprint(run)}); err != nil {
			t.Fatal(err)
		}
		_, err = s.r.Execute(context.Background(), run)
		if live {
			if id := hosts.first(t).ResumeID; id != "" {
				t.Errorf("live: resumes %q (%v)", id, err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if args, _ := os.ReadFile(s.argsF); strings.Contains(string(args), "sess-1") {
			t.Errorf("the 1.x session went to OpenCode 2: %.300q", args)
		}
		if u := run.usage; u == nil || !u.Fresh || u.FreshReason != FreshOpenCode {
			t.Errorf("usage %+v", u)
		}
		if _, err := s.r.Execute(context.Background(), task()); err != nil {
			t.Fatal(err)
		}
		if args, _ := os.ReadFile(s.argsF); !strings.Contains(string(args), "-s\nsess-2\n") {
			t.Errorf("the 2.x session isn't resumed: %.300q", args)
		}
	}
}
