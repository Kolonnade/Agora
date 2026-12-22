package runner

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/Kolonnade/Karyatid/confine"
)

// TestUserToolCheck (0150): a definition can't open the home folder, what
// kolo always hides, or the run's own variables.
func TestUserToolCheck(t *testing.T) {
	home := "/Users/someone"
	bad := []UserTool{
		{Name: "Docker", Hosts: []string{"x.io"}},
		{Name: "vm", Gateway: "qemu"},
		{Name: "vm2", Gateway: "tart", Read: []string{"~/.tart"}},
		{Name: "empty"},
		{Name: "all", Read: []string{"~"}},
		{Name: "up", Read: []string{"/Users"}},
		{Name: "rel", Read: []string{"mytool"}},
		{Name: "ssh", Read: []string{"~/.ssh"}},
		{Name: "inside", Write: []string{"~/.ssh/keys"}},
		{Name: "holds", Read: []string{"~/Library"}},
		{Name: "kolo", Read: []string{"~/.config"}},
		{Name: "runnerdir", Write: []string{"~/.local/share/agora-runner/elliot"}},
		{Name: "anyhost", Hosts: []string{"*"}},
		{Name: "url", Hosts: []string{"https://x.io/a"}},
		{Name: "path", Env: []string{"PATH=/evil"}},
		{Name: "token", PassEnv: []string{"AGORA_TOKEN"}},
		{Name: "noeq", Env: []string{"FOO"}},
	}
	for _, x := range bad {
		if err := x.Check(home); err == nil {
			t.Errorf("%+v was accepted", x)
		}
	}
	good := UserTool{Name: "docker", Read: []string{"~/.docker/contexts"}, Write: []string{"~/.colima"}, Sockets: []string{"/var/run/docker.sock"},
		Hosts: []string{"Registry-1.Docker.io", "*.docker.com:443"}, Env: []string{"DOCKER_HOST=unix://~/.colima/default/docker.sock"}, PassEnv: []string{"DOCKER_CONTEXT"}}
	if err := good.Check(home); err != nil {
		t.Fatal(err)
	}
	if good.Read[0] != "/Users/someone/.docker/contexts" || good.Hosts[0] != "registry-1.docker.io" {
		t.Errorf("not normalised: %+v", good)
	}
}

func toolRunner(t *testing.T, home string, tools []UserTool, grants map[string][]string) *Runner {
	t.Helper()
	dir := t.TempDir()
	ut := &UserTools{}
	for _, x := range tools {
		if err := ut.Put(x, home); err != nil {
			t.Fatal(err)
		}
	}
	if err := ut.Save(UserToolsPath(dir)); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, x := range ut.Tools {
		names = append(names, x.Name)
	}
	g := &Grants{}
	for c, agents := range grants {
		if err := g.Grant(c, agents, nil, names...); err != nil {
			t.Fatal(err)
		}
	}
	if err := g.Save(GrantsPath(dir)); err != nil {
		t.Fatal(err)
	}
	return &Runner{Home: home, GrantsPath: GrantsPath(dir), ToolsPath: UserToolsPath(dir), Environ: []string{"PATH=/usr/bin:/bin", "MYTOOL_PROFILE=dev"}}
}

// TestUserToolGrant (0150): an owner's tool reaches the runs it is granted
// to (--all here), opening its paths, sockets, hosts and variables, and
// telling the agent how to use it; chat runs and ungranted tools get
// nothing.
func TestUserToolGrant(t *testing.T) {
	home := "/Users/someone"
	r := toolRunner(t, home, []UserTool{
		{Name: "mytool", Note: "run `mytool build`.", Read: []string{"~/.mytool/config"}, Write: []string{"~/.mytool/cache"},
			Sockets: []string{"~/.mytool/run"}, Hosts: []string{"api.mytool.dev"}, Env: []string{"MYTOOL_HOME=~/.mytool"}, PassEnv: []string{"MYTOOL_PROFILE"}},
		{Name: "other", Hosts: []string{"other.dev"}},
	}, map[string][]string{"mytool": {"--"}})
	// --all is stored as AllAgents.
	g := &Grants{}
	g.Grant("mytool", []string{AllAgents}, nil, "mytool")
	g.Save(r.GrantsPath)

	run := &Run{Agent: Agent{Handle: "anyone"}, Room: Room{Slug: "r"}}
	if got := r.capabilitiesFor(run); !slices.Equal(got, []string{"mytool"}) {
		t.Fatalf("capabilities: %v", got)
	}
	j := &confine.Jail{Home: home}
	r.capabilityJail(run, j)
	if !slices.Contains(j.RO, home+"/.mytool/config") || !slices.Contains(j.RW, home+"/.mytool/cache") || !slices.Contains(j.UnixSockets, home+"/.mytool/run") {
		t.Errorf("jail: %+v", j)
	}
	if env := r.capabilityEnv(run); !slices.Contains(env, "MYTOOL_HOME="+home+"/.mytool") || !slices.Contains(env, "MYTOOL_PROFILE=dev") {
		t.Errorf("env: %v", env)
	}
	if h := r.capabilityHosts(run); !slices.Equal(h, []string{"api.mytool.dev"}) {
		t.Errorf("hosts: %v", h)
	}
	if n := r.capabilityNote(run); !strings.Contains(n, "mytool: run `mytool build`.") || !strings.Contains(n, "Not granted to you here: other.") {
		t.Errorf("note: %q", n)
	}
	run.Agent.Access = AccessChat
	if got := r.capabilitiesFor(run); len(got) != 0 {
		t.Errorf("chat run: %v", got)
	}
	// A tool removed from tools.json stops applying, though still granted.
	os.WriteFile(r.ToolsPath, []byte(`{"tools":[]}`), 0o600)
	run.Agent.Access = ""
	if got := r.capabilitiesFor(run); len(got) != 0 {
		t.Errorf("removed tool still applies: %v", got)
	}
}

// TestUserToolSeatbelt (0150): in a real Seatbelt sandbox, with a
// temporary folder standing in for the home folder, a tool reaches what
// its definition opens and nothing else.
func TestUserToolSeatbelt(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS only")
	}
	mech, err := confine.OuterSandbox(context.Background())
	if err != nil {
		t.Skipf("no Seatbelt here: %v", err)
	}
	// Short, for the Unix socket's path limit.
	tmp, err := os.MkdirTemp("/tmp", "kt")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(tmp) })
	home, _ := filepath.EvalSymlinks(tmp)
	os.MkdirAll(filepath.Join(home, ".mytool", "run"), 0o700)
	os.MkdirAll(filepath.Join(home, ".secret"), 0o700)
	os.WriteFile(filepath.Join(home, ".mytool", "state"), []byte("tool-state"), 0o600)
	os.WriteFile(filepath.Join(home, ".secret", "x"), []byte("S"), 0o600)
	sock := filepath.Join(home, ".mytool", "run", "d.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("daemon-ok")) }))

	r := toolRunner(t, home, []UserTool{
		{Name: "reader", Read: []string{"~/.mytool"}},
		{Name: "writer", Write: []string{"~/.mytool"}},
		{Name: "daemon", Sockets: []string{"~/.mytool/run"}},
		{Name: "nothing", Hosts: []string{"example.com"}},
	}, nil)
	r.Outer = mech
	r.Environ = os.Environ()
	check := func(tool string, want bool, argv ...string) {
		t.Helper()
		res, err := r.CheckTool(context.Background(), tool, argv)
		if err != nil {
			t.Fatalf("%s: %v", tool, err)
		}
		if res.Passed != want {
			t.Errorf("%s %v: passed %v, want %v\n%s", tool, argv, res.Passed, want, res.Output)
		}
	}
	cat := []string{"/bin/cat", filepath.Join(home, ".mytool", "state")}
	write := []string{"/bin/sh", "-c", "echo x > " + filepath.Join(home, ".mytool", "out")}
	curl := []string{"/usr/bin/curl", "-sf", "--unix-socket", sock, "http://d/"}

	check("nothing", false, cat...)
	check("reader", true, cat...)
	check("reader", false, "/bin/cat", filepath.Join(home, ".secret", "x"))
	check("reader", false, write...)
	check("writer", true, write...)
	check("nothing", false, curl...)
	check("reader", false, curl...)
	check("daemon", true, curl...)
}

// TestCatalog (0151): every ready-made tool, for every system, is a valid
// tools.json entry, and names are unique per system.
func TestCatalog(t *testing.T) {
	var all []CatalogEntry
	if err := json.Unmarshal(catalogJSON, &all); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, e := range all {
		if len(e.OS) == 0 {
			t.Errorf("%s names no os", e.Name)
		}
		for _, os := range e.OS {
			if seen[os+"/"+e.Name] {
				t.Errorf("%s twice for %s", e.Name, os)
			}
			seen[os+"/"+e.Name] = true
		}
		x := e.UserTool
		if err := x.Check("/Users/someone"); err != nil {
			t.Errorf("%s: %v", e.Name, err)
		}
		if e.About == "" || len(e.Probe) == 0 {
			t.Errorf("%s: no about or probe", e.Name)
		}
	}
	if tart, ok := CatalogTool("tart"); runtime.GOOS == "darwin" && (!ok || tart.Gateway != "tart") {
		t.Errorf("tart: %+v", tart)
	}
}
