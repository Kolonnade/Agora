// Package daemon is `kolo daemon`: for each profile with a daemon command,
// hold the event stream and run the owner's command for every inbox item,
// one at a time per profile; for each profile with a tasks folder, keep a
// Markdown copy of the key's tasks there (see taskfiles); and keep teams'
// tasks in step with checkouts' issues/ folders (see issuesync). The command
// comes only from the local configuration, never from a message; the item
// is passed as data (stdin and $AGORA_ITEM).
package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/client"
	"github.com/Kolonnade/Agora/internal/kolo/config"
	"github.com/Kolonnade/Agora/internal/kolo/issuesync"
	"github.com/Kolonnade/Agora/internal/kolo/taskfiles"
)

// Agent is one profile the daemon serves.
type Agent struct {
	Profile string
	Client  *client.Client
	Config  config.Daemon
	Logf    func(format string, args ...any)

	mu   sync.Mutex
	seen map[int64]bool
}

func (a *Agent) logf(format string, args ...any) {
	if a.Logf != nil {
		a.Logf("["+a.Profile+"] "+format, args...)
	}
}

// Run serves the agent until ctx ends: the inbox command (daemon.run), the
// task mirror (daemon.tasks) and the issue syncs (daemon.issues), whichever
// are configured. The first of those configured, in that order, is the
// main one: when it returns, the others are stopped and its error is Run's.
func (a *Agent) Run(ctx context.Context) error {
	if !a.Config.Serves() {
		return fmt.Errorf("profile %s: daemon.run, daemon.tasks and daemon.issues are empty", a.Profile)
	}
	type part struct {
		name string
		run  func(context.Context) error
	}
	var parts []part
	if len(a.Config.Run) > 0 {
		parts = append(parts, part{"inbox", a.runInbox})
	}
	if a.Config.Tasks != "" {
		w := &taskfiles.Watcher{Client: a.Client, Mirror: &taskfiles.Mirror{Root: a.Config.Tasks}, Team: a.Config.TasksTeam, Logf: a.logf}
		parts = append(parts, part{"task mirror", w.Run})
	}
	every := issuesync.DefaultEvery
	if d, err := time.ParseDuration(a.Config.IssuesEvery); err == nil && d > 0 {
		every = d
	}
	for _, is := range a.Config.Issues {
		w := &issuesync.Watcher{Syncer: &issuesync.Syncer{Client: a.Client, Team: is.Team, Repo: is.Repo, Ref: is.Ref},
			Every: every, Fetch: is.Fetch, Logf: a.logf}
		parts = append(parts, part{"issue sync for team " + is.Team, w.Run})
	}
	if len(parts) == 1 {
		return parts[0].run(ctx)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var wg sync.WaitGroup
	for _, p := range parts[1:] {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := p.run(ctx); err != nil && ctx.Err() == nil {
				a.logf("%s stopped: %v", p.name, err)
			}
		}()
	}
	err := parts[0].run(ctx)
	cancel()
	wg.Wait()
	return err
}

func (a *Agent) runInbox(ctx context.Context) error {
	a.seen = map[int64]bool{}
	queue := make(chan json.RawMessage, 1024)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-ctx.Done():
				return
			case raw := <-queue:
				a.handle(ctx, raw)
			}
		}
	}()
	enqueue := func(id int64, raw json.RawMessage) {
		a.mu.Lock()
		dup := a.seen[id]
		a.seen[id] = true
		a.mu.Unlock()
		if dup {
			return
		}
		select {
		case queue <- raw:
		default:
			a.logf("queue full; dropping inbox item %d (it stays in the inbox)", id)
			a.mu.Lock()
			delete(a.seen, id)
			a.mu.Unlock()
		}
	}
	// Catch up on unacknowledged items after each (re)connect, so nothing
	// that arrived while the daemon was down or disconnected is missed.
	catchUp := func() {
		items, err := a.Client.Inbox(ctx, 0, 200, 0)
		if err != nil {
			a.logf("reading inbox: %v", err)
			return
		}
		for _, raw := range items {
			var it struct {
				ID int64 `json:"id"`
			}
			if json.Unmarshal(raw, &it) == nil && it.ID > 0 {
				enqueue(it.ID, raw)
			}
		}
	}
	st := &client.Stream{
		Client: a.Client,
		Logf:   a.logf,
		OnConnect: func(_ client.Event, reconnect bool) {
			if reconnect {
				a.logf("stream reconnected")
			} else {
				a.logf("listening")
			}
			catchUp()
		},
	}
	err := st.Run(ctx, func(ev client.Event) error {
		if ev.Type != "inbox.item" {
			return nil
		}
		var d client.InboxEvent
		if json.Unmarshal(ev.Data, &d) != nil || d.InboxID == 0 {
			return nil
		}
		raw, ok, err := a.Client.InboxItemByID(ctx, d.InboxID)
		switch {
		case err != nil:
			a.logf("fetching inbox item %d: %v", d.InboxID, err)
			raw, _ = json.Marshal(map[string]any{"id": d.InboxID, "reason": d.Reason, "room_id": ev.Room,
				"message_id": d.MessageID, "task_id": d.TaskID})
		case !ok:
			return nil // already acknowledged
		}
		enqueue(d.InboxID, raw)
		return nil
	})
	wg.Wait()
	if errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}

func (a *Agent) handle(ctx context.Context, raw json.RawMessage) {
	var it struct {
		ID      int64  `json:"id"`
		Reason  string `json:"reason"`
		Room    string `json:"room"`
		TaskID  string `json:"task_id"`
		Message *struct {
			ID       string  `json:"id"`
			ThreadID *string `json:"thread_id"`
		} `json:"message"`
	}
	_ = json.Unmarshal(raw, &it)
	env := map[string]string{
		"AGORA_ITEM":     string(raw),
		"AGORA_INBOX_ID": strconv.FormatInt(it.ID, 10),
		"AGORA_REASON":   it.Reason,
		"AGORA_ROOM":     it.Room,
		"AGORA_TASK_ID":  it.TaskID,
		"AGORA_URL":      a.Client.BaseURL,
		"KOLO_PROFILE":   a.Profile,
	}
	if it.Message != nil {
		env["AGORA_MESSAGE_ID"] = it.Message.ID
		thread := it.Message.ID
		if it.Message.ThreadID != nil && *it.Message.ThreadID != "" {
			thread = *it.Message.ThreadID
		}
		env["AGORA_THREAD_ID"] = thread
	}
	a.logf("inbox item %d (%s in #%s): running %s", it.ID, it.Reason, it.Room, a.Config.Run[0])
	start := time.Now()
	code, err := Exec(ctx, a.Config, raw, env)
	if err != nil {
		a.logf("inbox item %d: command failed after %s: %v", it.ID, time.Since(start).Round(time.Second), err)
		return
	}
	a.logf("inbox item %d: command exited %d after %s", it.ID, code, time.Since(start).Round(time.Second))
	if code == 0 && a.Config.AckOnSuccess {
		if err := a.Client.Ack(ctx, it.ID); err != nil && !client.IsStatus(err, 404) {
			a.logf("inbox item %d: ack: %v", it.ID, err)
		}
	}
}

// Exec runs the configured command with item on stdin and env added. It
// returns the exit code; err is set only if the command could not run or
// was killed (timeout or shutdown).
func Exec(ctx context.Context, d config.Daemon, item []byte, env map[string]string) (int, error) {
	timeout := 30 * time.Minute
	if d.Timeout != "" {
		t, err := time.ParseDuration(d.Timeout)
		if err != nil {
			return -1, fmt.Errorf("daemon.timeout %q: %w", d.Timeout, err)
		}
		timeout = t
	}
	rctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(rctx, d.Run[0], d.Run[1:]...)
	cmd.Dir = d.Dir
	if cmd.Dir == "" {
		cmd.Dir, _ = os.UserHomeDir()
	}
	cmd.Stdin = bytes.NewReader(append(append([]byte{}, item...), '\n'))
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	cmd.Env = os.Environ()
	// AGORA_KEY is never passed on; the command's own kolo reads the profile.
	cmd.Env = append(cmd.Env, "AGORA_KEY=")
	for k, v := range d.Env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	setProcessGroup(cmd)
	cmd.Cancel = func() error { return killGroup(cmd, syscall.SIGTERM) }
	cmd.WaitDelay = 10 * time.Second
	err := cmd.Run()
	if rctx.Err() != nil {
		if ctx.Err() != nil {
			return -1, fmt.Errorf("stopped: daemon shutting down")
		}
		return -1, fmt.Errorf("timed out after %s", timeout)
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), nil
	}
	if err != nil {
		return -1, err
	}
	return 0, nil
}
