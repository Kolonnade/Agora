package gitstatus

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Defaults for Throttle.
const (
	// DefaultEvery is the least time between two reports of one checkout.
	DefaultEvery = 30 * time.Second
	// DefaultKeepalive is how long an unchanged summary goes unreported;
	// after that it is sent again so the room does not show it as stale.
	DefaultKeepalive = 10 * time.Minute
)

// Throttle decides when a summary is sent: only when it changed since the
// last report (by Hash), at most once every Every per key, and again after
// Keepalive even when unchanged. Keys name a checkout as reported to a
// room (room, member, checkout id). It is safe for concurrent use.
type Throttle struct {
	Every     time.Duration `json:"-"`
	Keepalive time.Duration `json:"-"`

	mu   sync.Mutex
	Last map[string]Sent `json:"last"`
	path string
}

// Sent is the last report of one key.
type Sent struct {
	Hash string    `json:"hash"`
	At   time.Time `json:"at"`
}

func (t *Throttle) every() time.Duration {
	if t.Every <= 0 {
		return DefaultEvery
	}
	return t.Every
}

func (t *Throttle) keepalive() time.Duration {
	if t.Keepalive <= 0 {
		return DefaultKeepalive
	}
	return t.Keepalive
}

// Decide reports whether a summary with this hash should be sent for key
// now. When it changed but the last report was too recent, wait says how
// long until it may be sent. force (an explicit request) skips both
// checks.
func (t *Throttle) Decide(key, hash string, now time.Time, force bool) (send bool, wait time.Duration) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if force {
		return true, 0
	}
	last, ok := t.Last[key]
	if !ok {
		return true, 0
	}
	since := now.Sub(last.At)
	if last.Hash == hash {
		return since >= t.keepalive(), 0
	}
	if since < t.every() {
		return false, t.every() - since
	}
	return true, 0
}

// Mark records that key was sent with hash at now.
func (t *Throttle) Mark(key, hash string, now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.Last == nil {
		t.Last = map[string]Sent{}
	}
	t.Last[key] = Sent{Hash: hash, At: now}
	// Forget keys not reported for a day, so the map stays small.
	for k, s := range t.Last {
		if now.Sub(s.At) > 24*time.Hour {
			delete(t.Last, k)
		}
	}
}

// LoadThrottle reads a throttle kept in a file, for short-lived processes
// such as kolo CLI commands. A missing or unreadable file starts empty.
func LoadThrottle(path string) *Throttle {
	t := &Throttle{path: path}
	if b, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(b, t)
	}
	return t
}

// Save writes a throttle loaded with LoadThrottle back to its file.
func (t *Throttle) Save() error {
	if t.path == "" {
		return nil
	}
	t.mu.Lock()
	b, err := json.Marshal(t)
	t.mu.Unlock()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(t.path), 0o700); err != nil {
		return err
	}
	tmp := t.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, t.path)
}
