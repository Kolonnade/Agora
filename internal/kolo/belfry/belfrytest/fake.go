// Package belfrytest is a fake Belfry local tier for kolo's tests (0179,
// 0180): it serves the routes kolo uses on a Unix socket, runs each
// created terminal's argv verbatim as a process (output kept in memory),
// ends one as Belfry does (SIGHUP, then TERM and KILL two seconds apart),
// and answers creates with refusals the test queues.
package belfrytest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// Refusal is a create answer to give instead of creating.
type Refusal struct {
	Status int
	Body   string
}

// Terminal is one terminal the fake created.
type Terminal struct {
	ID      string
	Request map[string]any // the create body as sent
	Client  string         // its Belfry-Client header
	Secret  string         // its control secret

	mu          sync.Mutex
	out         bytes.Buffer
	cmd         *exec.Cmd
	exited      bool
	code        int
	description string
	descs       []string // descriptions set by PATCH, in order
	done        chan struct{}
}

// Output is what the terminal's process printed.
func (t *Terminal) Output() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.out.String()
}

// Descriptions are the descriptions PATCHed, in order.
func (t *Terminal) Descriptions() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]string(nil), t.descs...)
}

// Running reports whether its process runs.
func (t *Terminal) Running() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return !t.exited
}

// Done is closed when its process exits.
func (t *Terminal) Done() <-chan struct{} { return t.done }

// Code is the exit status.
func (t *Terminal) Code() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.code
}

func (t *Terminal) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.out.Write(p)
}

// Fake is the fake local tier.
type Fake struct {
	Socket string
	// Usage is what GET /v1/local/usage answers (nil: plenty).
	Usage map[string]any
	// Origin is GET /v1/local/status's web origin.
	Origin string
	// Grace is the time between SIGHUP, TERM and KILL (default 2s).
	Grace time.Duration

	mu        sync.Mutex
	n         int
	terms     map[string]*Terminal
	order     []*Terminal
	refusals  []Refusal
	creates   int
	usageHits int
	srv       *http.Server
}

// New starts a fake on a socket in a short temporary folder (0700).
func New(t *testing.T) *Fake {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "bf")
	if err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(dir, 0o700)
	f := &Fake{Socket: filepath.Join(dir, "belfry.sock"), terms: map[string]*Terminal{}, Grace: 2 * time.Second}
	ln, err := net.Listen("unix", f.Socket)
	if err != nil {
		t.Fatal(err)
	}
	f.srv = &http.Server{Handler: http.HandlerFunc(f.serve)}
	go f.srv.Serve(ln)
	t.Cleanup(func() {
		for _, term := range f.Terminals() {
			term.mu.Lock()
			cmd, exited := term.cmd, term.exited
			term.mu.Unlock()
			if !exited && cmd != nil && cmd.Process != nil {
				_ = cmd.Process.Kill()
				<-term.done
			}
		}
		f.srv.Close()
		os.RemoveAll(dir)
	})
	return f
}

// Refuse queues refusals for the next creates.
func (f *Fake) Refuse(rs ...Refusal) {
	f.mu.Lock()
	f.refusals = append(f.refusals, rs...)
	f.mu.Unlock()
}

// Creates counts create requests (refused ones included).
func (f *Fake) Creates() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.creates
}

// Terminals are the terminals created, in order.
func (f *Fake) Terminals() []*Terminal {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*Terminal(nil), f.order...)
}

// End ends terminal id as a person closing it does.
func (f *Fake) End(id string) {
	f.mu.Lock()
	t := f.terms[id]
	f.mu.Unlock()
	if t != nil {
		f.end(t)
	}
}

func (f *Fake) end(t *Terminal) {
	t.mu.Lock()
	cmd, exited := t.cmd, t.exited
	t.mu.Unlock()
	if exited || cmd == nil || cmd.Process == nil {
		return
	}
	_ = cmd.Process.Signal(syscall.SIGHUP)
	go func() {
		for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGKILL} {
			select {
			case <-t.done:
				return
			case <-time.After(f.Grace):
				_ = cmd.Process.Signal(sig)
			}
		}
	}()
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func (f *Fake) serve(w http.ResponseWriter, r *http.Request) {
	client := r.Header.Get("Belfry-Client")
	if client == "" {
		fail(w, 400, "Belfry-Client is required")
		return
	}
	path := r.URL.Path
	switch {
	case r.Method == "GET" && path == "/v1/info":
		writeJSON(w, 200, map[string]any{"name": "fake", "instance": "test", "instanceID": "i-1",
			"capabilities": []string{"terminals.status", "terminals.tags", "terminals.client", "terminals.description", "terminals.records"}})
	case r.Method == "GET" && path == "/v1/local/status":
		writeJSON(w, 200, map[string]any{"version": "0.1.0", "variant": "test", "origin": f.Origin, "ports": map[string]any{"web": 7631}})
	case r.Method == "GET" && path == "/v1/local/usage":
		f.mu.Lock()
		u := f.Usage
		f.usageHits++
		f.mu.Unlock()
		if u == nil {
			u = map[string]any{"active": 0, "activeLimit": 32, "agentActive": 0, "agentLimit": 16, "createsRemaining": 3, "refillSeconds": 0,
				"server": map[string]any{"active": 0, "limit": 128}}
		}
		writeJSON(w, 200, u)
	case r.Method == "POST" && path == "/v1/local/terminals":
		f.create(w, r, client)
	case r.Method == "GET" && path == "/v1/terminals":
		var out []map[string]any
		for _, t := range f.Terminals() {
			out = append(out, f.info(t))
		}
		writeJSON(w, 200, out)
	case strings.HasPrefix(path, "/v1/terminals/") || strings.HasPrefix(path, "/v1/local/terminals/"):
		rest := strings.TrimPrefix(strings.TrimPrefix(path, "/v1/local/terminals/"), "/v1/terminals/")
		id, sub, _ := strings.Cut(rest, "/")
		f.mu.Lock()
		t := f.terms[id]
		f.mu.Unlock()
		if t == nil {
			if r.Method == "GET" && sub == "" {
				writeJSON(w, 200, map[string]any{"id": id, "state": "unknown"})
				return
			}
			fail(w, 404, "no terminal "+id)
			return
		}
		switch {
		case r.Method == "GET" && sub == "":
			state := "running"
			if !t.Running() {
				state = "exited"
			}
			writeJSON(w, 200, map[string]any{"id": id, "state": state, "terminal": f.info(t)})
		case r.Method == "PATCH" && sub == "description":
			if client != t.Client || r.Header.Get("Belfry-Secret") != t.Secret {
				fail(w, 409, "not permitted: this needs the process's control secret")
				return
			}
			if !t.Running() {
				fail(w, 409, "terminal "+id+" has exited")
				return
			}
			var in map[string]*string
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
				fail(w, 400, err.Error())
				return
			}
			d, ok := in["description"]
			if !ok {
				fail(w, 400, "description is required")
				return
			}
			if d != nil && (*d == "" || len(*d) > 256 || strings.ContainsAny(*d, "\n\r\t\x1b")) {
				fail(w, 400, "invalid description")
				return
			}
			t.mu.Lock()
			if d == nil {
				t.description = ""
			} else {
				t.description = *d
				t.descs = append(t.descs, *d)
			}
			t.mu.Unlock()
			writeJSON(w, 200, map[string]any{"description": d})
		case r.Method == "DELETE" && sub == "":
			f.end(t)
			w.WriteHeader(204)
		case r.Method == "POST" && sub == "forget":
			if t.Running() {
				fail(w, 409, "terminal "+id+" is running")
				return
			}
			f.mu.Lock()
			delete(f.terms, id)
			f.mu.Unlock()
			w.WriteHeader(204)
		default:
			fail(w, 404, "no route")
		}
	default:
		fail(w, 404, "no route")
	}
}

func (f *Fake) info(t *Terminal) map[string]any {
	t.mu.Lock()
	defer t.mu.Unlock()
	state := map[string]any{"running": map[string]any{}}
	if t.exited {
		state = map[string]any{"exited": map[string]any{"code": t.code}}
	}
	return map[string]any{"id": t.ID, "client": t.Client, "labels": t.Request["labels"], "tags": t.Request["tags"],
		"description": t.description, "purpose": t.Request["purpose"], "state": state, "command": t.Request["displayName"]}
}

func (f *Fake) create(w http.ResponseWriter, r *http.Request, client string) {
	body, _ := io.ReadAll(r.Body)
	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil {
		fail(w, 400, err.Error())
		return
	}
	f.mu.Lock()
	f.creates++
	if len(f.refusals) > 0 {
		rf := f.refusals[0]
		f.refusals = f.refusals[1:]
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(rf.Status)
		io.WriteString(w, rf.Body)
		return
	}
	f.n++
	id := fmt.Sprintf("t%04d", f.n)
	f.mu.Unlock()
	var argv []string
	for _, a := range req["arguments"].([]any) {
		argv = append(argv, a.(string))
	}
	var env []string
	for k, v := range req["environment"].(map[string]any) {
		env = append(env, k+"="+v.(string))
	}
	t := &Terminal{ID: id, Request: req, Client: client, Secret: "control-" + id, done: make(chan struct{})}
	if d, _ := req["description"].(string); d != "" {
		t.description = d
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = append(env, "BELFRY_TERMINAL_ID="+id)
	if wd, _ := req["workingDirectory"].(string); wd != "" {
		cmd.Dir = wd
	}
	cmd.Stdout, cmd.Stderr = t, t
	// A terminal's process leads its own session, as under a PTY.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		fail(w, 400, "program not found: "+err.Error())
		return
	}
	t.cmd = cmd
	go func() {
		err := cmd.Wait()
		t.mu.Lock()
		t.exited = true
		if ee, ok := err.(*exec.ExitError); ok {
			t.code = ee.ExitCode()
		}
		t.mu.Unlock()
		close(t.done)
	}()
	f.mu.Lock()
	f.terms[id] = t
	f.order = append(f.order, t)
	f.mu.Unlock()
	info := f.info(t)
	info["secrets"] = map[string]string{"control": t.Secret, "status": "status-" + id}
	writeJSON(w, 201, info)
}
