package runtimehost

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/belfry"
	"github.com/Kolonnade/Agora/internal/kolo/runner"
	"github.com/Kolonnade/Karyatid/confine"
	"github.com/Kolonnade/Karyatid/runtime"
)

// hostEnv is a host's own environment: what a CLI may have, not the runner's
// key or any other secret of its environment (0261). On macOS an agent can
// read the environment of its user's other processes, and a host lives on.
// The CLI's environment comes with the spec.
func (m *Manager) hostEnv(spec runner.LiveSpec) []string {
	return append(runner.CleanEnv(os.Environ(), confine.EnvOptions{Runtime: spec.Runtime}), m.Env...)
}

// Manager starts runtime hosts for the runner (runner.LiveHosts). Each
// host is `kolo runtime-host --socket <Dir>/<key>-<n>.sock`, a child of
// the runner worker, with its view (stdout and stderr) in
// <Dir>/<key>.log. With Belfry set (0179), the host runs in a Belfry
// terminal of its own instead, whose output is the view. With InProcess
// the host runs in a goroutine of the runner, over the same socket and
// protocol (tests).
type Manager struct {
	// Exe is kolo's executable (default os.Executable()), Args what comes
	// before --socket (default ["runtime-host"]), Env more environment
	// for it (tests).
	Exe  string
	Args []string
	Env  []string
	// Dir holds the sockets and views: kolo's state folder's hosts/
	// (0700). Keep its path short: a Unix socket's path has at most 104
	// bytes on macOS.
	Dir       string
	InProcess bool
	// Adapters maps a runtime to the adapter that runs it, when not its
	// own name (tests: claude → fake). Bins maps a runtime to the
	// executable to give the adapter (tests: the fake CLI).
	Adapters map[string]string
	Bins     map[string]string
	Logf     func(format string, args ...any)

	// Belfry, when set, is the Mac's Belfry local tier: each host runs in
	// a Belfry terminal (0179). WatchOrigin is Belfry's web UI origin,
	// for watch links ("" for none).
	Belfry      *belfry.Client
	WatchOrigin string

	// Find, when set, looks for Belfry again (0196): when its socket stops
	// answering (Belfry quit, or moved its socket), and at most once a
	// minute while there is none. It returns the client and its web UI
	// origin.
	Find func(ctx context.Context) (*belfry.Client, string, error)

	// noBelfry is set while Belfry can't be reached (0196): hosts run as
	// the runner's children until a create reaches it again. Each change
	// is logged once.
	mu       sync.Mutex
	noBelfry bool
	lastFind time.Time
}

// belfryNow is the Belfry to use and its web origin (nil for none).
func (m *Manager) belfryNow() (*belfry.Client, string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.Belfry, m.WatchOrigin
}

// refind looks for Belfry again, at most once a minute unless now is set
// (a socket that just stopped answering). It reports a Belfry other than
// was (nil for none), which it now uses.
func (m *Manager) refind(ctx context.Context, was *belfry.Client, now bool) (*belfry.Client, string, bool) {
	if m.Find == nil || m.InProcess {
		return nil, "", false
	}
	m.mu.Lock()
	if !now && time.Since(m.lastFind) < time.Minute {
		m.mu.Unlock()
		return nil, "", false
	}
	m.lastFind = time.Now()
	m.mu.Unlock()
	c, origin, err := m.Find(ctx)
	if err != nil || c == nil || was != nil && c.Socket == was.Socket {
		return nil, "", false
	}
	m.mu.Lock()
	m.Belfry, m.WatchOrigin = c, origin
	m.mu.Unlock()
	m.logf("live runtimes: Belfry found at %s; hosts run in its terminals", c.Socket)
	return c, origin, true
}

// belfryDown records whether Belfry was reachable on the last try, and
// logs the change in one line.
func (m *Manager) belfryDown(down bool, err error) {
	m.mu.Lock()
	was := m.noBelfry
	m.noBelfry = down
	m.mu.Unlock()
	switch {
	case down && !was:
		m.logf("live runtimes: Belfry isn't running (%v); hosts run as the runner's children, without watch links, until it is back", err)
	case !down && was:
		m.logf("live runtimes: Belfry is back; hosts run in Belfry terminals again")
	}
}

func (m *Manager) logf(format string, args ...any) {
	if m.Logf != nil {
		m.Logf(format, args...)
	}
}

func (m *Manager) adapter(rt string) string {
	if a := m.Adapters[rt]; a != "" {
		return a
	}
	return rt
}

// Supports reports whether this kolo has a live adapter for rt.
func (m *Manager) Supports(rt string) bool {
	_, ok := runtime.Lookup(m.adapter(rt))
	return ok
}

// SocketDir is the folder for hosts' sockets under a runner directory.
func SocketDir(runnerDir string) string { return filepath.Join(runnerDir, "hosts") }

// Open starts a host for spec and its runtime.
func (m *Manager) Open(ctx context.Context, spec runner.LiveSpec) (runner.LiveHost, error) {
	if m.Dir == "" {
		return nil, errors.New("runtime host: no socket folder")
	}
	if err := os.MkdirAll(m.Dir, 0o700); err != nil {
		return nil, err
	}
	if err := os.Chmod(m.Dir, 0o700); err != nil {
		return nil, err
	}
	if b := m.Bins[spec.Runtime]; b != "" {
		spec.Bin = b
	}
	name := hashName(spec.Key)
	rnd := make([]byte, 3)
	_, _ = rand.Read(rnd)
	sock := filepath.Join(m.Dir, name+"-"+hex.EncodeToString(rnd)+".sock")
	if len(sock) > 100 {
		return nil, fmt.Errorf("runtime host: socket path %s is too long for a Unix socket", sock)
	}
	var view *os.File
	cleanup := func() {
		if view != nil {
			view.Close()
		}
		os.Remove(sock)
	}
	var wait func()
	var term *terminal
	alive := func() bool { return true }
	bc, origin := m.belfryNow()
	if bc == nil {
		// None at startup, or none the last time: Belfry may be up now.
		bc, origin, _ = m.refind(ctx, nil, false)
	}
	if bc != nil && !m.InProcess {
		t, err := m.openTerminal(ctx, spec, sock, bc, origin)
		if belfry.IsUnreachable(err) {
			// Its socket is gone: Belfry quit, or moved the socket.
			if nc, norigin, ok := m.refind(ctx, bc, true); ok {
				t, err = m.openTerminal(ctx, spec, sock, nc, norigin)
			}
		}
		switch {
		case err == nil:
			m.belfryDown(false, nil)
			term = t
			wait = t.wait
		case belfry.IsUnreachable(err):
			// Belfry quit or isn't running (0196): the host runs as the
			// runner's child instead of failing the run.
			m.belfryDown(true, err)
		default:
			cleanup()
			return nil, err
		}
	}
	if term == nil {
		v, err := os.OpenFile(filepath.Join(m.Dir, name+".log"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			return nil, err
		}
		view = v
	}
	if term != nil {
		// In its Belfry terminal.
	} else if m.InProcess {
		ln, err := listen(sock)
		if err != nil {
			cleanup()
			return nil, err
		}
		host := &Host{Out: view}
		done := make(chan struct{})
		go func() {
			defer close(done)
			if err := host.Serve(ln); err != nil {
				m.logf("runtime host %s: %v", name, err)
			}
			ln.Close()
		}()
		wait = func() { <-done }
	} else {
		var err error
		exe := m.Exe
		if exe == "" {
			if exe, err = os.Executable(); err != nil {
				cleanup()
				return nil, err
			}
		}
		args := m.Args
		if args == nil {
			args = []string{"runtime-host"}
		}
		cmd := exec.Command(exe, append(append([]string(nil), args...), "--socket", sock)...)
		cmd.Stdout, cmd.Stderr = view, view
		cmd.Env = m.hostEnv(spec)
		if err := cmd.Start(); err != nil {
			cleanup()
			return nil, fmt.Errorf("starting kolo runtime-host: %w", err)
		}
		exited := make(chan struct{})
		go func() { _ = cmd.Wait(); close(exited) }()
		alive = func() bool {
			select {
			case <-exited:
				return false
			default:
				return true
			}
		}
		wait = func() {
			select {
			case <-exited:
			case <-time.After(10 * time.Second):
				_ = cmd.Process.Kill()
				<-exited
			}
		}
		// Wait for the socket.
		deadline := time.Now().Add(15 * time.Second)
		for {
			if _, err := os.Stat(sock); err == nil {
				break
			}
			select {
			case <-exited:
				cleanup()
				return nil, errors.New("kolo runtime-host exited at start (see " + view.Name() + ")")
			case <-ctx.Done():
				_ = cmd.Process.Kill()
				cleanup()
				return nil, ctx.Err()
			case <-time.After(20 * time.Millisecond):
			}
			if time.Now().After(deadline) {
				_ = cmd.Process.Kill()
				cleanup()
				return nil, errors.New("kolo runtime-host did not open its socket")
			}
		}
	}
	c, err := dialHost(ctx, sock, alive)
	if err != nil {
		if term != nil {
			term.close()
		}
		cleanup()
		return nil, fmt.Errorf("runtime host: %w", err)
	}
	c.stop = func() { wait(); cleanup() }
	c.term = term
	if err := c.start(ctx, spec, m.adapter(spec.Runtime)); err != nil {
		c.conn.Close()
		<-c.gone
		return nil, err
	}
	return c, nil
}

// dialHost dials a host that has just created its socket. The socket's
// file appears at bind, a moment before the host listens on it: a dial in
// between is refused, so it tries again for a few seconds while the host
// is alive.
func dialHost(ctx context.Context, sock string, alive func() bool) (*client, error) {
	deadline := time.Now().Add(5 * time.Second)
	for {
		c, err := dial(ctx, sock)
		if err == nil || !errors.Is(err, syscall.ECONNREFUSED) && !errors.Is(err, syscall.ENOENT) ||
			time.Now().After(deadline) || !alive() {
			return c, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// hashName is a key's file name in the socket folder.
func hashName(key string) string {
	h := sha256.Sum256([]byte(key))
	return hex.EncodeToString(h[:6])
}

// ViewPath is where a host's view (its stdout) is kept for key.
func (m *Manager) ViewPath(key string) string { return filepath.Join(m.Dir, hashName(key)+".log") }

// listen opens the host's socket, readable only by this user.
func listen(path string) (net.Listener, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	os.Remove(path)
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		ln.Close()
		return nil, err
	}
	return ln, nil
}
