package runner

import (
	"golang.org/x/text/unicode/norm"

	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Kolonnade/Karyatid/confine"
)

// The VM gateway (0148) is how a run granted "tart" uses Tart VMs. The
// sandbox never opens ~/.tart, so an agent cannot start a VM by itself.
// Instead the run's PATH has tart, tart-lease and tart-golden commands
// (kolo, under those names) that pass each call to the runner, outside the
// sandbox, which allows only this:
//
//   - tart-lease acquire waits in the host's tart-lease queue, first come,
//     first served, and holds at most one lease per run, tied to the
//     runner's process so it can never outlive it. A lease is held for at
//     most VMLeaseMax; then the run's VMs are stopped and the lease freed.
//   - tart clone only from the golden image (tart-golden path), only while
//     the run holds its lease, one clone at a time.
//   - tart run, exec, ip, stop and delete only on the run's own clones;
//     run is always headless and silent, and its shared folders read only,
//     inside the run's workspace, scratch or temporary folder, holding
//     nothing the workspace's deny list hides.
//   - tart-golden path, require, manifest and list; tart list and --version.
//
// When the run ends, its VMs are stopped and deleted and its lease
// released. The tart-lease and tart-golden scripts run from the copies
// kolo runner grant tart made in kolo's config folder, which agents can't
// write: the owner's own copies may sit in a workspace.

// VMGateEnv names the gateway's address in a run's environment.
const VMGateEnv = "KOLO_VM_GATE"

// VMGateBinEnv names the folder of the gateway's client commands in a
// run's environment (0188), so a run can call them by path.
const VMGateBinEnv = "KOLO_VM_BIN"

// The gateway's own secret for the run travels in VMGateEnv itself, as
// ADDRESS/SECRET: the run's Agora token is kept out of the agent's shell
// (neverPassed), and Claude Code's CLAUDE_CODE_SUBPROCESS_ENV_SCRUB removes
// variables named like secrets (*_TOKEN, *_SECRET) from the shells it runs.

// VMGateTools are the commands the gateway serves; kolo run under one of
// these names is a gateway client.
var VMGateTools = []string{"tart", "tart-lease", "tart-golden"}

// VMLeaseMax is the longest a run holds a VM lease.
var VMLeaseMax = 30 * time.Minute

// VMHelpersDir is where kolo runner grant tart copies the host's
// tart-lease and tart-golden scripts, in kolo's config folder.
func VMHelpersDir(configDir string) string { return filepath.Join(configDir, "tart") }

const (
	frameOut   byte = 1
	frameErr   byte = 2
	frameExit  byte = 3
	frameIn    byte = 4
	frameInEOF byte = 5
	frameMax        = 1 << 20
)

var vmNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}$`)

// vmGate is the gateway's listener, its secret and the client commands
// on the run's PATH. A one-shot run has its own; a live process (0187) has
// one for its life, its address and secret fixed in the CLI's environment
// when the process starts. Either way it serves the run bound now (a
// vmRun): a one-shot run's for its whole life, a live process's turn by
// turn. With no run bound (between a live process's turns) every call is
// refused.
type vmGate struct {
	r      *Runner
	name   string // for logs: the run, or the live process's key
	ln     net.Listener
	token  string
	bin    string
	temp   string // the temporary folder of the run or live process, set before it starts
	shell  string // kolo's zsh and bash startup wrappers (0188)
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu      sync.Mutex
	cur     *vmRun
	closed  bool
	refused int // calls refused with no run bound (tests, logs)
	// ending: runs unbound and still being torn down; Close waits.
	ending   sync.WaitGroup
	execHook func(ctx context.Context, argv []string, in io.Reader, out, errw io.Writer) int
}

// vmRun is one run's use of the gateway (0148): its lease, its own clones,
// the folders it may share. It ends with the run (one-shot) or the run's
// turn (live): its VMs are stopped and deleted and its lease released.
type vmRun struct {
	g     *vmGate
	run   *Run
	roots []string
	// names are the closed names in roots, whole paths and last parts. The first
	// use makes them: the next turn may already run, and Bind must not keep it
	// waiting for its VM access.
	names  func() (deny, base confine.Globs)
	ctx    context.Context
	cancel context.CancelFunc
	calls  sync.WaitGroup

	mu      sync.Mutex
	lease   string
	timer   *time.Timer
	expired bool
	clones  map[string]bool
	running map[string]context.CancelFunc
	active  int
	cloning bool
	closed  bool
	helpers string
}

// errNoVMTurn is the gateway's answer between a live process's turns.
const errNoVMTurn = "no run of this agent is in progress, so Tart calls are refused between turns"

// startVMGate starts the gateway for a one-shot run granted tart, bound
// to the run for its life; nil without the grant.
func (r *Runner) startVMGate(ctx context.Context, run *Run, ws *Workspace) (*vmGate, error) {
	if !r.gatewayGranted(run, "tart") || ws == nil || run.Token == "" {
		return nil, nil
	}
	g, err := r.newVMGate(filepath.Join(ws.Scratch, ".kolo-vm-"+short(run.ID)), "run "+short(run.ID))
	if err != nil {
		return nil, err
	}
	g.Bind(nil, run, ws)
	r.logf("run %s: Tart VMs through kolo's gateway (leased, own clones only)", short(run.ID))
	return g, nil
}

// startLiveVMGate starts the gateway for a live process (0187): its
// address and secret last as long as the process, and each turn binds it
// to that turn's run (Bind, Unbind).
func (r *Runner) startLiveVMGate(key string, ws *Workspace) (*vmGate, error) {
	if ws == nil || ws.Scratch == "" {
		return nil, errors.New("no scratch folder for the gateway's commands")
	}
	return r.newVMGate(filepath.Join(ws.Scratch, ".kolo-vm-live-"+hashText(key)), "live "+key)
}

// newVMGate listens on 127.0.0.1 and puts the client commands in bin.
func (r *Runner) newVMGate(bin, name string) (*vmGate, error) {
	secret := make([]byte, 24)
	if _, err := rand.Read(secret); err != nil {
		return nil, err
	}
	g := &vmGate{r: r, name: name, token: hex.EncodeToString(secret), bin: bin, execHook: r.vmExec}
	exe, err := os.Executable()
	if r.vmClient != "" {
		exe, err = r.vmClient, nil
	}
	if err != nil {
		return nil, err
	}
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	// The folder is in the agent's scratch folder: a new one, written
	// through its handle, so nothing the agent left there is followed (0256).
	dir, err := newDir(g.bin)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	for _, t := range VMGateTools {
		if err := dir.Symlink(exe, t); err != nil {
			os.RemoveAll(g.bin)
			return nil, err
		}
	}
	if g.shell, err = writeVMShell(dir, g.bin); err != nil {
		os.RemoveAll(g.bin)
		return nil, err
	}
	g.ln, err = confine.ListenRun()
	if err != nil {
		os.RemoveAll(g.bin)
		return nil, err
	}
	g.ctx, g.cancel = context.WithCancel(context.Background())
	go g.serve()
	return g, nil
}

// Bind makes run the gateway's run: its calls are checked against it, its
// lease and clones are its own. lease, when set, is the run's context: once
// it ends, the run's calls in progress stop. A run bound before is
// unbound first.
func (g *vmGate) Bind(lease context.Context, run *Run, ws *Workspace) {
	v := &vmRun{g: g, run: run, clones: map[string]bool{}, running: map[string]context.CancelFunc{}}
	if g.r.GrantsPath != "" {
		v.helpers = VMHelpersDir(filepath.Dir(g.r.GrantsPath))
	}
	var dirs []string
	if ws != nil {
		dirs = append(dirs, ws.Dir, ws.Scratch)
	}
	for _, d := range append(dirs, run.filesDir) { // and its own temporary folder (setTemp), not the shared ones
		if d == "" {
			continue
		}
		v.roots = append(v.roots, d)
		if real := realPath(d); real != "" && real != d {
			v.roots = append(v.roots, real)
		}
	}
	v.names = sync.OnceValues(func() (deny, base confine.Globs) {
		if ws == nil {
			return nil, nil
		}
		deny = confine.NewGlobs(ws.Deny)
		// The list is about the workspace; the other folders get it too.
		for _, p := range ws.Deny {
			if rel, ok := strings.CutPrefix(p, strings.TrimSuffix(ws.Dir, "/")+"/"); ok && strings.HasPrefix(rel, "**/") {
				for _, d := range v.open() {
					deny = append(deny, confine.NewGlobs([]string{strings.TrimSuffix(d, "/") + "/" + rel})...)
				}
			}
		}
		return deny, basenamePatterns(ws.Deny)
	})
	v.ctx, v.cancel = context.WithCancel(g.ctx)
	if lease != nil {
		stop := context.AfterFunc(lease, v.cancel)
		go func() { <-v.ctx.Done(); stop() }()
	}
	go v.keepAlive()
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		v.cancel()
		return
	}
	old := g.cur
	g.cur = v
	if old != nil {
		g.ending.Add(1)
	}
	g.mu.Unlock()
	if old != nil {
		go func() { defer g.ending.Done(); old.close("another run took the gateway") }()
	}
}

// Unbind ends run's use of the gateway, if it is the run bound: calls are
// refused until the next Bind, and the run's VMs are stopped and deleted
// and its lease released, in the background (Close waits for it).
func (g *vmGate) Unbind(run *Run) {
	g.mu.Lock()
	v := g.cur
	if v == nil || v.run != run {
		g.mu.Unlock()
		return
	}
	g.cur = nil
	g.ending.Add(1)
	g.mu.Unlock()
	go func() { defer g.ending.Done(); v.close("the run's turn ended") }()
}

// Bound is the run bound now (nil between turns).
func (g *vmGate) Bound() *Run {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.cur == nil {
		return nil
	}
	return g.cur.run
}

// Refused is how many calls were refused with no run bound.
func (g *vmGate) Refused() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.refused
}

// Env is what the run's environment gains: the gateway's address, the
// client commands first on PATH, and kolo's shell startup wrappers that
// keep them first whatever the owner's profile does (0188).
func (g *vmGate) Env(path string) []string {
	env := []string{VMGateEnv + "=" + g.ln.Addr().String() + "/" + g.token, VMGateBinEnv + "=" + g.bin, "PATH=" + g.bin + string(os.PathListSeparator) + path}
	if g.shell != "" {
		env = append(env, vmShellEnv(g.shell, g.r.environ(), g.r.Home)...)
	}
	return env
}

// Close stops serving, stops and deletes the bound run's VMs and releases
// its lease, waits for runs unbound before to be torn down, and removes the
// client commands.
func (g *vmGate) Close() {
	if g == nil {
		return
	}
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return
	}
	g.closed = true
	v := g.cur
	g.cur = nil
	g.mu.Unlock()
	_ = g.ln.Close()
	if v != nil {
		v.close("the run ended")
	}
	g.ending.Wait()
	g.cancel()
	done := make(chan struct{})
	go func() { g.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
	}
	os.RemoveAll(g.bin)
}

// close ends the run's use of the gateway: no new calls, its VMs stopped
// and deleted, its lease released, its calls in progress stopped.
func (v *vmRun) close(why string) {
	v.mu.Lock()
	if v.closed {
		v.mu.Unlock()
		return
	}
	v.closed = true
	v.mu.Unlock()
	v.teardown(why, true)
	v.cancel()
	done := make(chan struct{})
	go func() { v.calls.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
	}
	// Whatever a call in progress made before it stopped.
	v.teardown(why, true)
}

// begin counts a call in progress; false once the run's use has ended.
func (v *vmRun) begin() bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.closed {
		return false
	}
	v.active++
	v.calls.Add(1)
	return true
}

func (v *vmRun) end() {
	v.mu.Lock()
	v.active--
	v.mu.Unlock()
	v.calls.Done()
}

// teardown stops the run's VMs (and deletes them when del), and releases
// its lease.
func (g *vmRun) teardown(why string, del bool) {
	g.mu.Lock()
	clones := make([]string, 0, len(g.clones))
	for c := range g.clones {
		clones = append(clones, c)
	}
	sort.Strings(clones)
	lease := g.lease
	g.lease = ""
	if g.timer != nil {
		g.timer.Stop()
	}
	g.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	for _, c := range clones {
		g.exec(ctx, []string{"tart", "stop", c, "--timeout", "10"}, nil, io.Discard, io.Discard)
		g.mu.Lock()
		if stop := g.running[c]; stop != nil {
			stop()
		}
		g.mu.Unlock()
		if del {
			g.exec(ctx, []string{"tart", "delete", c}, nil, io.Discard, io.Discard)
			g.mu.Lock()
			delete(g.clones, c)
			g.mu.Unlock()
		}
	}
	if lease != "" {
		g.exec(ctx, []string{"tart-lease", "release", "--id", lease}, nil, io.Discard, io.Discard)
	}
	if len(clones) > 0 || lease != "" {
		verb := "stopped"
		if del {
			verb = "stopped and deleted"
		}
		g.g.r.logf("run %s: VM gateway: %s: %s %s, released %s", short(g.run.ID), why, verb, orStr(strings.Join(clones, ", "), "no VM"), orStr(lease, "no lease"))
	}
}

// keepAlive counts a gateway call in progress (waiting in the queue, a
// VM booting, tests running) as the run making progress.
func (g *vmRun) keepAlive() {
	t := time.NewTicker(20 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-g.ctx.Done():
			return
		case <-t.C:
			g.mu.Lock()
			busy := g.active > 0
			g.mu.Unlock()
			if busy && g.run.live != nil {
				g.run.live.Touch()
			}
		}
	}
}

func (g *vmGate) serve() {
	for {
		c, err := g.ln.Accept()
		if err != nil {
			return
		}
		g.wg.Add(1)
		go func() {
			defer g.wg.Done()
			g.handle(c)
		}()
	}
}

type vmCall struct {
	Token string   `json:"token"`
	Argv  []string `json:"argv"`
}

// frameWriter writes one stream's bytes as frames.
type frameWriter struct {
	mu   *sync.Mutex
	w    io.Writer
	kind byte
}

func (f frameWriter) Write(p []byte) (int, error) {
	for off := 0; off < len(p); off += frameMax {
		end := min(off+frameMax, len(p))
		f.mu.Lock()
		err := writeFrame(f.w, f.kind, p[off:end])
		f.mu.Unlock()
		if err != nil {
			return off, err
		}
	}
	return len(p), nil
}

func writeFrame(w io.Writer, kind byte, data []byte) error {
	var h [5]byte
	h[0] = kind
	binary.BigEndian.PutUint32(h[1:], uint32(len(data)))
	if _, err := w.Write(h[:]); err != nil {
		return err
	}
	_, err := w.Write(data)
	return err
}

func readFrame(r io.Reader) (byte, []byte, error) {
	var h [5]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return 0, nil, err
	}
	n := binary.BigEndian.Uint32(h[1:])
	if n > frameMax {
		return 0, nil, errors.New("frame too large")
	}
	b := make([]byte, n)
	_, err := io.ReadFull(r, b)
	return h[0], b, err
}

func (g *vmGate) handle(c net.Conn) {
	defer c.Close()
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	br := bufio.NewReader(io.LimitReader(c, 64<<10))
	line, err := br.ReadBytes('\n')
	if err != nil {
		return
	}
	var call vmCall
	if json.Unmarshal(line, &call) != nil || subtle.ConstantTimeCompare([]byte(call.Token), []byte(g.token)) != 1 || len(call.Argv) == 0 {
		return
	}
	_ = c.SetReadDeadline(time.Time{})
	var mu sync.Mutex
	out := frameWriter{&mu, c, frameOut}
	errw := frameWriter{&mu, c, frameErr}
	exit := func(code int) {
		var b [4]byte
		binary.BigEndian.PutUint32(b[:], uint32(int32(code)))
		mu.Lock()
		_ = writeFrame(c, frameExit, b[:])
		mu.Unlock()
	}
	g.mu.Lock()
	v := g.cur
	if v != nil && !v.begin() {
		v = nil
	}
	if v == nil {
		g.refused++
	}
	g.mu.Unlock()
	if v == nil {
		exit(refuse(errw, "%s: %s", filepath.Base(call.Argv[0]), errNoVMTurn))
		return
	}
	defer v.end()
	// What follows the header is stdin frames; the limit was for the header.
	in := io.MultiReader(br, c)
	ctx, cancel := context.WithCancel(v.ctx)
	defer cancel()
	pr, pw := io.Pipe()
	go func() {
		// A closed connection is the client gone: stop what it started.
		defer cancel()
		for {
			kind, data, err := readFrame(in)
			if err != nil {
				pw.CloseWithError(io.ErrUnexpectedEOF)
				return
			}
			switch kind {
			case frameIn:
				if _, err := pw.Write(data); err != nil {
					// The command stopped reading; keep watching the connection.
					continue
				}
			case frameInEOF:
				pw.Close()
			}
		}
	}()
	exit(v.dispatch(ctx, call.Argv, pr, out, errw))
}

func refuse(errw io.Writer, f string, a ...any) int {
	fmt.Fprintf(errw, "kolo: "+f+"\n", a...)
	return 2
}

// dispatch decides one call and runs it.
func (g *vmRun) dispatch(ctx context.Context, argv []string, in io.Reader, out, errw io.Writer) int {
	tool, args := filepath.Base(argv[0]), argv[1:]
	switch tool {
	case "tart-lease":
		return g.leaseCmd(ctx, args, out, errw)
	case "tart-golden":
		if len(args) == 0 || !slices.Contains([]string{"path", "require", "manifest", "list", "help", "--help", "-h"}, args[0]) {
			return refuse(errw, "tart-golden: only path, require, manifest and list are open to agents; changing the golden image is your owner's job")
		}
		return g.exec(ctx, append([]string{"tart-golden"}, args...), nil, out, errw)
	case "tart":
		return g.tartCmd(ctx, args, in, out, errw)
	}
	return refuse(errw, "%s is not a gateway command", tool)
}

func (g *vmRun) leaseCmd(ctx context.Context, args []string, out, errw io.Writer) int {
	if len(args) == 0 {
		return refuse(errw, "usage: tart-lease acquire [--label NAME] [--timeout SECS] | release --id ID | status")
	}
	switch args[0] {
	case "status", "prune":
		return g.exec(ctx, []string{"tart-lease", args[0]}, nil, out, errw)
	case "release":
		id := argValue(args[1:], "--id")
		g.mu.Lock()
		mine := id != "" && id == g.lease
		g.mu.Unlock()
		if !mine {
			return refuse(errw, "tart-lease release: --id must be the lease this run holds")
		}
		// A released lease is the end of this run's turn: its VMs stop.
		g.teardown("lease released", false)
		fmt.Fprintln(errw, "kolo: lease released; this run's VMs were stopped")
		return 0
	case "acquire":
	default:
		return refuse(errw, "tart-lease %s is not open to agents (acquire, release, status)", args[0])
	}
	g.mu.Lock()
	if g.lease != "" {
		id := g.lease
		g.mu.Unlock()
		fmt.Fprintln(out, id)
		fmt.Fprintln(errw, "kolo: this run already holds a lease (one per run)")
		return 0
	}
	g.expired = false
	g.mu.Unlock()
	label := "agora-" + g.run.Agent.Handle
	if l := argValue(args[1:], "--label"); l != "" {
		label += "-" + l
	}
	label = vmLabel(label)
	argv := []string{"tart-lease", "acquire", "--label", label, "--pid", strconv.Itoa(os.Getpid())}
	if t := argValue(args[1:], "--timeout"); t != "" {
		if _, err := strconv.Atoi(t); err != nil {
			return refuse(errw, "tart-lease acquire --timeout takes seconds")
		}
		argv = append(argv, "--timeout", t)
	}
	fmt.Fprintf(errw, "kolo: waiting in the VM queue as %s (first come, first served; tart-lease status shows the line)\n", label)
	var id bytes.Buffer
	code := g.exec(ctx, argv, nil, &id, errw)
	lease := strings.TrimSpace(id.String())
	if code != 0 || lease == "" {
		return max(code, 1)
	}
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		g.exec(context.Background(), []string{"tart-lease", "release", "--id", lease}, nil, io.Discard, io.Discard)
		return 1
	}
	g.lease = lease
	g.timer = time.AfterFunc(VMLeaseMax, func() {
		g.mu.Lock()
		held := g.lease == lease
		g.expired = held
		g.mu.Unlock()
		if held {
			g.teardown(fmt.Sprintf("lease held over %s", VMLeaseMax), false)
		}
	})
	g.mu.Unlock()
	fmt.Fprintln(out, lease)
	fmt.Fprintf(errw, "kolo: your turn: lease %s, for at most %s; release it as soon as you are done\n", lease, VMLeaseMax)
	return 0
}

var labelRE = regexp.MustCompile(`[^a-z0-9._-]+`)

func vmLabel(s string) string {
	s = strings.Trim(labelRE.ReplaceAllString(strings.ToLower(s), "-"), "-")
	if len(s) > 48 {
		s = s[:48]
	}
	return s
}

// argValue is --name value or --name=value in args.
func argValue(args []string, name string) string {
	for i, a := range args {
		if a == name && i+1 < len(args) {
			return args[i+1]
		}
		if v, ok := strings.CutPrefix(a, name+"="); ok {
			return v
		}
	}
	return ""
}

func (g *vmRun) holding(errw io.Writer, verb string) bool {
	g.mu.Lock()
	lease, expired := g.lease, g.expired
	g.mu.Unlock()
	if lease != "" {
		return true
	}
	if expired {
		refuse(errw, "tart %s: your lease ran out after %s and your VMs were stopped; tart-lease acquire again (you join the back of the queue)", verb, VMLeaseMax)
	} else {
		refuse(errw, "tart %s: take your turn first: LEASE=$(tart-lease acquire --label <project>) waits in the queue until a VM slot is yours", verb)
	}
	return false
}

func (g *vmRun) own(errw io.Writer, verb, vm string) bool {
	g.mu.Lock()
	ok := g.clones[vm]
	g.mu.Unlock()
	if !ok {
		refuse(errw, "tart %s: %q is not a clone this run made; you may only use your own clones", verb, vm)
	}
	return ok
}

func (g *vmRun) tartCmd(ctx context.Context, args []string, in io.Reader, out, errw io.Writer) int {
	if len(args) == 0 {
		return refuse(errw, "usage: tart clone|run|exec|ip|stop|delete|list ...")
	}
	verb, rest := args[0], args[1:]
	switch verb {
	case "--version", "list":
		for _, a := range rest {
			if !slices.Contains([]string{"--quiet", "-q", "--format", "json", "text", "--source", "local", "oci"}, a) {
				return refuse(errw, "tart list: %s is not allowed", a)
			}
		}
		return g.exec(ctx, append([]string{"tart", verb}, rest...), nil, out, errw)
	case "clone":
		if len(rest) != 2 || strings.HasPrefix(rest[0], "-") || strings.HasPrefix(rest[1], "-") {
			return refuse(errw, "usage: tart clone \"$(tart-golden require)\" <your-clone-name>")
		}
		if !g.holding(errw, "clone") {
			return 2
		}
		src, dst := rest[0], rest[1]
		var gp, ge bytes.Buffer
		code := g.exec(ctx, []string{"tart-golden", "path"}, nil, &gp, &ge)
		if code != 0 {
			// Another project's tart-golden may hold its lock for a moment.
			gp.Reset()
			ge.Reset()
			select {
			case <-ctx.Done():
			case <-time.After(3 * time.Second):
			}
			code = g.exec(ctx, []string{"tart-golden", "path"}, nil, &gp, &ge)
		}
		if code != 0 {
			return refuse(errw, "tart clone: tart-golden path failed (exit %d): %s", code, strings.TrimSpace(ge.String()))
		}
		if strings.TrimSpace(gp.String()) != src {
			return refuse(errw, "tart clone: clone only from the golden image, %s (you named %q)", orStr(strings.TrimSpace(gp.String()), "which tart-golden path names"), src)
		}
		if !vmNameRE.MatchString(dst) || strings.Contains(dst, "golden") {
			return refuse(errw, "tart clone: name the clone with lower-case letters, digits, '.', '_' and '-', after your project, never with \"golden\"")
		}
		g.mu.Lock()
		n := len(g.clones)
		busy := g.cloning
		if n == 0 && !busy {
			g.cloning = true
		}
		g.mu.Unlock()
		if n > 0 || busy {
			return refuse(errw, "tart clone: one VM per lease; tart delete your clone first")
		}
		code = g.exec(ctx, []string{"tart", "clone", src, dst}, nil, out, errw)
		g.mu.Lock()
		g.cloning = false
		if code == 0 {
			// Kept even if the run's use ended meanwhile: close tears down
			// again once its calls are done.
			g.clones[dst] = true
		}
		g.mu.Unlock()
		return code
	case "run":
		return g.runVM(ctx, rest, out, errw)
	case "exec":
		i := 0
		var flags []string
		for ; i < len(rest) && strings.HasPrefix(rest[i], "-"); i++ {
			if rest[i] != "-i" && rest[i] != "--interactive" {
				return refuse(errw, "tart exec: only -i is allowed (no terminal)")
			}
			flags = append(flags, rest[i])
		}
		if i >= len(rest)-1 {
			return refuse(errw, "usage: tart exec [-i] <your-clone> <command> [args...]")
		}
		if !g.own(errw, "exec", rest[i]) || !g.holding(errw, "exec") {
			return 2
		}
		argv := append(append([]string{"tart", "exec"}, flags...), rest[i:]...)
		if len(flags) == 0 {
			in = nil
		}
		return g.exec(ctx, argv, in, out, errw)
	case "ip", "stop", "delete":
		var vm string
		var extra []string
		for i := 0; i < len(rest); i++ {
			switch a := rest[i]; {
			case (a == "--wait" || a == "--timeout") && i+1 < len(rest):
				if _, err := strconv.Atoi(rest[i+1]); err != nil {
					return refuse(errw, "tart %s %s takes seconds", verb, a)
				}
				extra = append(extra, a, rest[i+1])
				i++
			case !strings.HasPrefix(a, "-") && vm == "":
				vm = a
			default:
				return refuse(errw, "tart %s: %s is not allowed", verb, a)
			}
		}
		if vm == "" {
			return refuse(errw, "usage: tart %s <your-clone>", verb)
		}
		if !g.own(errw, verb, vm) {
			return 2
		}
		code := g.exec(ctx, append([]string{"tart", verb, vm}, extra...), nil, out, errw)
		if verb == "delete" && code == 0 {
			g.mu.Lock()
			delete(g.clones, vm)
			g.mu.Unlock()
		}
		return code
	}
	return refuse(errw, "tart %s is not open to agents (clone, run, exec, ip, stop, delete, list)", verb)
}

// runVM boots one of the run's clones, headless and silent, with its
// shared folders checked and read only.
func (g *vmRun) runVM(ctx context.Context, args []string, out, errw io.Writer) int {
	var vm string
	argv := []string{"tart", "run"}
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--no-graphics" || a == "--no-audio":
		case a == "--dir" && i+1 < len(args), strings.HasPrefix(a, "--dir="):
			spec := strings.TrimPrefix(a, "--dir=")
			if a == "--dir" {
				i++
				spec = args[i]
			}
			d, done, err := g.share(spec)
			if err != nil {
				return refuse(errw, "tart run --dir %s: %v", spec, err)
			}
			defer done()
			argv = append(argv, "--dir="+d)
		case !strings.HasPrefix(a, "-") && vm == "":
			vm = a
		default:
			return refuse(errw, "tart run: %s is not allowed (--no-graphics, --no-audio and --dir=[name:]path[:ro] are)", a)
		}
	}
	if vm == "" {
		return refuse(errw, "usage: tart run <your-clone> --no-graphics --no-audio [--dir=name:path:ro]")
	}
	if !g.own(errw, "run", vm) || !g.holding(errw, "run") {
		return 2
	}
	argv = slices.Insert(argv, 2, vm, "--no-graphics", "--no-audio")
	rctx, stop := context.WithCancel(ctx)
	defer stop()
	g.mu.Lock()
	g.running[vm] = stop
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		delete(g.running, vm)
		g.mu.Unlock()
	}()
	return g.exec(rctx, argv, nil, out, errw)
}

// share checks a --dir spec and returns it read only, with a copy of the
// folder (see copyShare). done removes the copy.
func (g *vmRun) share(spec string) (_ string, done func(), _ error) {
	name, path := "", spec
	if !strings.HasPrefix(spec, "/") {
		n, p, ok := strings.Cut(spec, ":")
		if !ok || !regexp.MustCompile(`^[A-Za-z0-9_-]{1,40}$`).MatchString(n) {
			return "", nil, errors.New("give an absolute path, optionally after a name: name:/path")
		}
		name, path = n, p
	}
	path = strings.TrimSuffix(path, ":ro")
	if strings.Contains(path, ":") || !filepath.IsAbs(path) {
		return "", nil, errors.New("give an absolute path; the only option is :ro, which is always applied")
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", nil, err
	}
	if fi, err := os.Stat(real); err != nil || !fi.IsDir() {
		return "", nil, errors.New("not a folder")
	}
	if !g.inRoots(real) {
		return "", nil, errors.New("share a folder inside your workspace, your scratch folder or $TMPDIR")
	}
	closed := confine.OwnerTemp(g.g.r.environ())
	hidden := func(p string) bool {
		return slices.ContainsFunc(closed, func(c string) bool { return p == c || within(p, c) })
	}
	if hidden(real) {
		return "", nil, errors.New("that folder belongs to the owner's own sessions")
	}
	root := "" // the outermost: a folder in it could be replaced by a link
	for _, r := range g.open() {
		if (real == r || within(real, r)) && (root == "" || len(r) < len(root)) {
			root = r
		}
	}
	deny, base := g.names()
	dir, done, err := g.g.r.copyShare(root, real, func(p string, fi fs.FileInfo, link string) error {
		if hidden(p) {
			return fmt.Errorf("%s belongs to the owner's own sessions and can't go to a VM", p)
		}
		// Also in the other form of letters such as ä, whichever the list has.
		if slices.ContainsFunc([]string{p, norm.NFC.String(p), norm.NFD.String(p)}, func(p string) bool {
			return deny.Match(p) || base.Match("/"+filepath.Base(p)) || (!fi.IsDir() && BlockedFile(p))
		}) {
			return fmt.Errorf("%s is hidden from you by the deny list and can't go to a VM", p)
		}
		if link != "" {
			if !filepath.IsAbs(link) {
				link = filepath.Join(filepath.Dir(p), link)
			}
			if t, err := filepath.EvalSymlinks(link); err == nil && !g.inRoots(t) {
				return fmt.Errorf("%s links outside your workspace", p)
			}
		}
		return nil
	})
	if err != nil {
		return "", nil, err
	}
	if name != "" {
		return name + ":" + dir + ":ro", done, nil
	}
	return dir + ":ro", done, nil
}

// open are the folders a share may come from.
func (g *vmRun) open() []string {
	g.g.mu.Lock()
	t := g.g.temp
	g.g.mu.Unlock()
	if t == "" {
		return g.roots
	}
	out := append(slices.Clone(g.roots), t)
	if real := realPath(t); real != "" && real != t {
		out = append(out, real)
	}
	return out
}

// setTemp names the temporary folder of what the gateway serves.
func (g *vmGate) setTemp(sb *confine.Sandbox) {
	if g == nil || sb == nil || sb.Prebuilt == nil {
		return
	}
	g.mu.Lock()
	g.temp = sb.Prebuilt.Temp
	g.mu.Unlock()
}

func (g *vmRun) inRoots(p string) bool {
	for _, r := range g.open() {
		if p == r || within(p, r) {
			if p == g.g.r.Home {
				return false
			}
			return true
		}
	}
	return false
}

// exec runs tart, or a copied tart-lease or tart-golden script, outside
// the sandbox as the owner.
func (g *vmRun) exec(ctx context.Context, argv []string, in io.Reader, out, errw io.Writer) int {
	if g.g.execHook != nil {
		return g.g.execHook(ctx, argv, in, out, errw)
	}
	var cmd *exec.Cmd
	switch argv[0] {
	case "tart":
		p, err := g.tartPath()
		if err != nil {
			return refuse(errw, "%v", err)
		}
		cmd = exec.CommandContext(ctx, p, argv[1:]...)
	default:
		script := filepath.Join(g.helpers, argv[0])
		if g.helpers == "" {
			return refuse(errw, "%s: no copy in kolo's config folder; your owner runs kolo runner grant tart again", argv[0])
		}
		if _, err := os.Stat(script); err != nil {
			return refuse(errw, "%s: no copy in kolo's config folder; your owner runs kolo runner grant tart again", argv[0])
		}
		cmd = exec.CommandContext(ctx, "/bin/zsh", append([]string{script}, argv[1:]...)...)
	}
	env := g.g.r.environ()
	// The copied scripts are found by name, as the originals were.
	env = setEnv(slices.Clone(env), []string{"PATH=" + g.helpers + string(os.PathListSeparator) + envValue(env, "PATH")})
	cmd.Env = env
	cmd.Dir = g.g.r.Home
	if in != nil {
		cmd.Stdin = in
	}
	cmd.Stdout, cmd.Stderr = out, errw
	setProcessGroup(cmd)
	cmd.Cancel = func() error { return killGroup(cmd, syscall.SIGTERM) }
	cmd.WaitDelay = 15 * time.Second
	err := cmd.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	if err != nil {
		fmt.Fprintf(errw, "kolo: %v\n", err)
		return 1
	}
	return 0
}

// tartPath is the tart program in the runner's PATH, refused if an agent
// could have written it.
func (g *vmRun) tartPath() (string, error) {
	for _, d := range filepath.SplitList(envValue(g.g.r.environ(), "PATH")) {
		if d == "" || !filepath.IsAbs(d) {
			continue
		}
		c := filepath.Join(d, "tart")
		fi, err := os.Stat(c)
		if err != nil || !fi.Mode().IsRegular() || fi.Mode()&0o111 == 0 {
			continue
		}
		real, _ := filepath.EvalSymlinks(c)
		for _, w := range slices.Concat(g.open(), g.g.r.SandboxWrite) {
			w = confine.ExpandHome(w, g.g.r.Home)
			if within(real, w) || within(c, w) || within(real, realPath(w)) {
				return "", fmt.Errorf("tart resolves to %s, which agents can write", real)
			}
		}
		return c, nil
	}
	return "", errors.New("tart is not installed in the runner's PATH")
}

// CopyVMHelpers copies the host's tart-lease and tart-golden into kolo's
// config folder for the gateway, and returns where each came from.
func CopyVMHelpers(configDir, home string, path string) ([]string, error) {
	dir := VMHelpersDir(configDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	var from []string
	for _, t := range []string{"tart-lease", "tart-golden"} {
		src := ""
		for _, d := range append(filepath.SplitList(path), filepath.Join(home, "bin")) {
			c := filepath.Join(d, t)
			if fi, err := os.Stat(c); err == nil && fi.Mode().IsRegular() {
				src = c
				break
			}
		}
		if src == "" {
			return from, fmt.Errorf("%s is not on PATH or in ~/bin", t)
		}
		b, err := os.ReadFile(src)
		if err != nil {
			return from, err
		}
		if err := os.WriteFile(filepath.Join(dir, t), b, 0o700); err != nil {
			return from, err
		}
		real, _ := filepath.EvalSymlinks(src)
		from = append(from, t+" from "+orStr(real, src))
	}
	return from, nil
}

// gateway is one of kolo's gateways: commands a tool in tools.json can
// name ("gateway": "tart") that the runner carries out outside the sandbox
// under the gateway's own rules (0151).
type gateway struct {
	About, Note string
}

var gateways = map[string]gateway{
	// Tart (0148): the sandbox stays closed to ~/.tart. A granted run gets
	// tart, tart-lease and tart-golden commands that go through kolo's VM
	// gateway, which makes the run wait its turn for a lease and touch
	// only its own clones of the golden image.
	"tart": {
		About: "Tart VMs through kolo's gateway: wait in the tart-lease queue for a slot, clone the golden image, run, tart exec, stop and delete your own clone",
		Note: "Tart VMs, through kolo, one VM at a time and only on your turn: " +
			"`LEASE=$(tart-lease acquire --label <project>)` waits in the host's queue (first come, first served) until a slot is yours; " +
			"then `tart clone \"$(tart-golden require)\" <project>-<run-id>`, `tart run <clone> --no-graphics --no-audio --dir=run:<folder>:ro &`, " +
			"`tart exec <clone> ...`, `tart stop`/`tart delete` your clone, and `tart-lease release --id \"$LEASE\"` as soon as you are done. " +
			"Do the build and the setup before you acquire, so you hold the slot only for the VM itself. Without a lease, clone and run are refused; " +
			"a lease lasts at most 30 minutes; your VMs are stopped and deleted when your run ends. Share a folder you made (an export under $TMPDIR or your scratch; /tmp is refused), " +
			"never the whole workspace: files the deny list hides are refused. A VM's own network is not limited by your sandbox. " +
			"These three commands are kolo's, in the folder $KOLO_VM_BIN, which is first on your PATH. If `command -v tart-golden` (or tart, tart-lease) names another path, " +
			"such as ~/bin or /opt/homebrew/bin, a shell profile put your owner's own tool ahead of kolo's: it can't see the VMs from your sandbox, " +
			"so it reports no golden image or no leases although they exist. Call `\"$KOLO_VM_BIN/tart-golden\"` (and the others) by path, and tell your owner to run kolo runner tools check tart.",
	},
}

// GatewayNames are kolo's gateways, sorted.
func GatewayNames() []string {
	var out []string
	for n := range gateways {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// gatewayGranted reports whether the run has a tool that names the gateway.
func (r *Runner) gatewayGranted(run *Run, gw string) bool {
	defs := r.capabilityDefs()
	for _, n := range r.capabilitiesFor(run) {
		if defs[n].Gateway == gw {
			return true
		}
	}
	return false
}

// VMGateClient is kolo run as tart, tart-lease or tart-golden inside a
// run: it passes the call to the runner's gateway and returns its exit
// status.
func VMGateClient(tool string, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	addr, token, _ := strings.Cut(os.Getenv(VMGateEnv), "/")
	if addr == "" || token == "" {
		fmt.Fprintf(stderr, "%s: Tart VMs are not granted to you here. Your owner can add and grant them: kolo runner tools add tart, then kolo runner grant tart --agent <you>.\n", tool)
		return 127
	}
	c, err := net.Dial("tcp", addr)
	if err != nil {
		fmt.Fprintf(stderr, "%s: kolo's VM gateway: %v\n", tool, err)
		return 1
	}
	defer c.Close()
	b, _ := json.Marshal(vmCall{Token: token, Argv: append([]string{tool}, args...)})
	if _, err := c.Write(append(b, '\n')); err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", tool, err)
		return 1
	}
	var wmu sync.Mutex
	interactive := tool == "tart" && len(args) > 1 && args[0] == "exec" && (slices.Contains(args, "-i") || slices.Contains(args, "--interactive"))
	if interactive && stdin != nil {
		go func() {
			fw := frameWriter{&wmu, c, frameIn}
			_, _ = io.Copy(fw, stdin)
			wmu.Lock()
			_ = writeFrame(c, frameInEOF, nil)
			wmu.Unlock()
		}()
	} else {
		wmu.Lock()
		_ = writeFrame(c, frameInEOF, nil)
		wmu.Unlock()
	}
	for {
		kind, data, err := readFrame(c)
		if err != nil {
			fmt.Fprintf(stderr, "%s: the runner's gateway closed the call (the run may have ended)\n", tool)
			return 1
		}
		switch kind {
		case frameOut:
			_, _ = stdout.Write(data)
		case frameErr:
			_, _ = stderr.Write(data)
		case frameExit:
			if len(data) == 4 {
				return int(int32(binary.BigEndian.Uint32(data)))
			}
			return 1
		}
	}
}
