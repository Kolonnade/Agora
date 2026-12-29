package runner

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/Kolonnade/Klimax/filelock"
)

// Session is the CLI session an agent keeps in one room, or for one task
// (0043).
type Session struct {
	Runtime   string `json:"runtime"`
	SessionID string `json:"session_id"`
	// OpenCode is the major version of the OpenCode that made the session,
	// from 2 on (0215). 0: 1.x, or another runtime.
	OpenCode int `json:"opencode,omitempty"`
	// LastSeq is the newest message seq the session has seen.
	LastSeq   int64     `json:"last_seq,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
	// Fingerprint identifies the system prompt, model and access the session
	// started with. A different one starts a new session, so a changed rule,
	// owner or requester never inherits an earlier conversation.
	Fingerprint string `json:"fingerprint,omitempty"`
	// Workspace is the agent's workspace when the session was last used, or
	// "none": with another one the next run starts a new session. Missing (a
	// session saved before 1.2.3): not known, and it goes on.
	Workspace string `json:"workspace,omitempty"`
	// Profile is the id of the agent profile the session started with
	// (0037): after a switch the next run starts a new session.
	Profile string `json:"profile,omitempty"`
	// Turns and Chars measure the session: runs resumed in it, and the
	// characters of the prompts sent and replies received. Past the
	// runner's limits a fresh session starts.
	Turns int `json:"turns,omitempty"`
	Chars int `json:"chars,omitempty"`
	// Context is the session's context in tokens when its last run ended
	// (0160): resuming re-reads all of it on every model call, so past the
	// runner's SessionContext the next run starts fresh. 0: not known.
	Context int64 `json:"context,omitempty"`
	// Seen are the ids of the messages quoted to the session (newest
	// last). With selected context, an older message can matter later, so
	// what the session has is tracked by id; nil (a session saved before
	// this) falls back to LastSeq.
	Seen []string `json:"seen,omitempty"`
	// Untrusted: a run in this session read a connected server's content
	// (0138), or was a restricted schedule's run (0162), so the
	// conversation holds third-party content. A run that resumes it starts
	// narrowed from its first turn (0166); only a fresh session clears it.
	// Missing (a session saved before 0166): not marked.
	Untrusted bool `json:"untrusted,omitempty"`
	// Task is the task the session's last run ended on (0175): a queue or
	// review session spans tasks, and one holding third-party content is
	// not carried into a new task (it starts fresh instead).
	Task string `json:"task,omitempty"`
}

// State is the runner's state file: sessions by "agent/room", or by
// "agent/task:<id>", "agent/queue:<room>" or "agent/review:<room>" for
// task runs (Run.sessionScope).
//
// Two workers of one runner share the file while the old one drains after
// `kolo runner reload`, so Get, Put and Forget re-read it under an
// exclusive lock on state.json.lock: neither worker overwrites the other's
// sessions.
type State struct {
	Path string

	mu       sync.Mutex
	Sessions map[string]Session `json:"sessions"`
}

// LoadState reads the state file (a missing file is empty).
func LoadState(path string) (*State, error) {
	s := &State{Path: path, Sessions: map[string]Session{}}
	if err := s.reload(); err != nil {
		return nil, err
	}
	return s, nil
}

// reload replaces Sessions with the file's. s.mu is held, or s is new.
func (s *State) reload() error {
	if s.Path == "" {
		if s.Sessions == nil {
			s.Sessions = map[string]Session{}
		}
		return nil
	}
	b, err := os.ReadFile(s.Path)
	if errors.Is(err, os.ErrNotExist) {
		s.Sessions = map[string]Session{}
		return nil
	}
	if err != nil {
		return err
	}
	var f struct {
		Sessions map[string]Session `json:"sessions"`
	}
	// A corrupt state file only loses session continuity.
	if json.Unmarshal(b, &f) != nil || f.Sessions == nil {
		f.Sessions = map[string]Session{}
	}
	s.Sessions = f.Sessions
	return nil
}

// locked runs fn with s.mu held and, when the state has a file, with the
// file locked against other processes and freshly read.
func (s *State) locked(fn func() error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Path == "" {
		return fn()
	}
	if err := os.MkdirAll(filepath.Dir(s.Path), 0o700); err != nil {
		return err
	}
	unlock, err := filelock.Lock(s.Path + ".lock")
	if err != nil {
		return err
	}
	defer unlock()
	if err := s.reload(); err != nil {
		return err
	}
	return fn()
}

func sessionKey(agent, room string) string { return agent + "/" + room }

// Get returns the session for an agent in a room, if it used runtime rt.
func (s *State) Get(agent, room, rt string) (Session, bool) {
	var ss Session
	var ok bool
	_ = s.locked(func() error {
		ss, ok = s.Sessions[sessionKey(agent, room)]
		return nil
	})
	if !ok || ss.Runtime != rt || ss.SessionID == "" {
		return Session{}, false
	}
	return ss, true
}

// Put records a session and saves the file.
func (s *State) Put(agent, room string, ss Session) error {
	return s.locked(func() error {
		ss.UpdatedAt = time.Now().UTC()
		s.Sessions[sessionKey(agent, room)] = ss
		return s.save()
	})
}

// MarkUntrusted marks the session an agent keeps in a room as holding
// third-party content (0166), if it is still the session with id
// sessionID. A run that read a connected server and then failed saves no
// new session, but its CLI session holds what it read.
func (s *State) MarkUntrusted(agent, room, sessionID string) error {
	return s.locked(func() error {
		ss, ok := s.Sessions[sessionKey(agent, room)]
		if !ok || ss.SessionID != sessionID || ss.Untrusted {
			return nil
		}
		ss.Untrusted = true
		s.Sessions[sessionKey(agent, room)] = ss
		return s.save()
	})
}

// Forget drops a session and saves the file.
func (s *State) Forget(agent, room string) error {
	return s.locked(func() error {
		delete(s.Sessions, sessionKey(agent, room))
		return s.save()
	})
}

func (s *State) save() error {
	if s.Path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(s.Path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(struct {
		Sessions map[string]Session `json:"sessions"`
	}{s.Sessions}, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.Path), ".state-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), s.Path)
}
