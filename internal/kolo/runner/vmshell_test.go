package runner

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestVMShellWrappers (0188): with the gateway's environment, every zsh
// and bash a CLI might start (the Bash tool's zsh -c, a script's, a login
// zsh after /etc/zprofile's path_helper, an interactive one, one nested in
// another) finds the gateway's tart, tart-lease and tart-golden first,
// although the owner's startup files prepend folders holding their own;
// and the owner's files still run, with their ZDOTDIR.
func TestVMShellWrappers(t *testing.T) {
	zsh, err := exec.LookPath("zsh")
	if err != nil {
		t.Skip("no zsh")
	}
	home := t.TempDir()
	r := grantRunner(t, home, "elliot")
	r.Environ = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
	ws := &Workspace{Dir: filepath.Join(home, "Developer"), Scratch: filepath.Join(home, "scratch")}
	os.MkdirAll(ws.Dir, 0o755)
	os.MkdirAll(ws.Scratch, 0o755)
	g, err := r.startLiveVMGate("ag1/queue:r1", ws)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(g.Close)

	// The owner's own tools, in folders their profile prepends, as
	// ~/.zshenv does with ~/bin and Homebrew.
	own := filepath.Join(home, "bin")
	brew := filepath.Join(home, "brew", "bin")
	for _, d := range []string{own, brew} {
		os.MkdirAll(d, 0o755)
		for _, n := range VMGateTools {
			os.WriteFile(filepath.Join(d, n), []byte("#!/bin/sh\necho owner\n"), 0o755)
		}
	}
	// .zshenv prepends both and moves the other files to ~/.config/zsh,
	// which prepends again in .zprofile and .zshrc.
	cfg := filepath.Join(home, ".config", "zsh")
	os.MkdirAll(cfg, 0o755)
	os.WriteFile(filepath.Join(home, ".zshenv"), []byte("export PATH=\""+brew+":"+own+":$PATH\"\nexport OWNER_ZSHENV=ran\nZDOTDIR=\""+cfg+"\"\n"), 0o644)
	os.WriteFile(filepath.Join(cfg, ".zprofile"), []byte("export PATH=\""+own+":$PATH\"\nexport OWNER_ZPROFILE=ran\n"), 0o644)
	os.WriteFile(filepath.Join(cfg, ".zshrc"), []byte("export PATH=\""+brew+":$PATH\"\nexport OWNER_ZSHRC=\"$ZDOTDIR\"\n"), 0o644)
	os.WriteFile(filepath.Join(home, ".zprofile"), []byte("echo wrong zprofile\n"), 0o644)

	env := []string{"HOME=" + home, "SHELL=" + zsh, "TERM=dumb"}
	env = append(env, g.Env("/usr/bin:/bin")...)
	gate := g.bin
	if !strings.HasPrefix(envValue(env, "ZDOTDIR"), gate+"/") || envValue(env, VMShellEnvOwner) != home {
		t.Fatalf("env: %v", env)
	}
	check := `command -v tart tart-lease tart-golden; echo "zshenv=$OWNER_ZSHENV zprofile=${OWNER_ZPROFILE:-} zshrc=${OWNER_ZSHRC:-}"`
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"zsh -c", []string{zsh, "-c", check}, "zshenv=ran zprofile= zshrc="},
		{"zsh -lc", []string{zsh, "-lc", check}, "zshenv=ran zprofile=ran zshrc="},
		{"zsh -ic", []string{zsh, "-ic", check}, "zshenv=ran zprofile= zshrc=" + cfg},
		{"zsh -lic", []string{zsh, "-lic", check}, "zshenv=ran zprofile=ran zshrc=" + cfg},
		{"nested", []string{zsh, "-lc", "zsh -c '" + strings.ReplaceAll(check, "'", "") + "'"}, "zshenv=ran"},
		{"bash -c", []string{"/bin/bash", "-c", `export PATH="` + own + `:$PATH"; bash -c 'command -v tart tart-lease tart-golden'`}, ""},
	}
	for _, c := range cases {
		cmd := exec.Command(c.args[0], c.args[1:]...)
		cmd.Env, cmd.Dir = env, home
		out, err := cmd.CombinedOutput()
		s := string(out)
		t.Logf("%s:\n%s", c.name, s)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
		var got []string
		for _, l := range strings.Split(strings.TrimSpace(s), "\n") {
			if strings.HasPrefix(l, "/") {
				got = append(got, l)
			}
		}
		if len(got) != 3 {
			t.Errorf("%s: resolved %q", c.name, got)
		}
		for _, p := range got {
			if filepath.Dir(p) != gate {
				t.Errorf("%s: %s, not the gateway's", c.name, p)
			}
		}
		if !strings.Contains(s, c.want) || strings.Contains(s, "wrong zprofile") {
			t.Errorf("%s: the owner's files: want %q", c.name, c.want)
		}
	}

	// No recursion when the owner's folder is kolo's own.
	env2 := append([]string{}, env...)
	env2 = setEnv(env2, []string{VMShellEnvOwner + "=" + envValue(env, "ZDOTDIR")})
	cmd := exec.Command(zsh, "-lic", "command -v tart")
	cmd.Env = env2
	if out, err := cmd.CombinedOutput(); err != nil || filepath.Dir(strings.TrimSpace(string(out))) != gate {
		t.Errorf("owner folder = kolo's: %v %q", err, out)
	}
	// The wrappers go with the gateway.
	g.Close()
	if _, err := os.Stat(filepath.Join(gate, vmShellDirName)); !os.IsNotExist(err) {
		t.Errorf("wrappers left after Close: %v", err)
	}
}

// TestCheckGatewayShells (0188): kolo runner tools check tart resolves the
// gateway's commands through the user's shell (-c and -lc) and bash, and
// names any that a profile puts outside kolo's folder.
func TestCheckGatewayShells(t *testing.T) {
	if _, err := exec.LookPath("zsh"); err != nil {
		t.Skip("no zsh")
	}
	home := t.TempDir()
	own := filepath.Join(home, "bin")
	os.MkdirAll(own, 0o755)
	for _, n := range VMGateTools {
		os.WriteFile(filepath.Join(own, n), []byte("#!/bin/sh\necho owner\n"), 0o755)
	}
	os.WriteFile(filepath.Join(home, ".zshenv"), []byte("export PATH=\""+own+":$PATH\"\n"), 0o644)
	r := &Runner{Home: home, Logf: t.Logf}

	r.Environ = []string{"HOME=" + home, "PATH=/usr/bin:/bin", "SHELL=/bin/zsh"}
	out, problem, err := r.checkGatewayShells(t.Context(), t.TempDir())
	t.Logf("zsh:\n%s", out)
	if err != nil || problem != "" || !strings.Contains(out, "zsh -lc  tart-golden") || strings.Contains(out, "NOT kolo's") {
		t.Errorf("zsh with a .zshenv that prepends: %v %q", err, problem)
	}

	// bash reads BASH_ENV after ~/.bash_profile, login or not.
	os.WriteFile(filepath.Join(home, ".bash_profile"), []byte("export PATH=\""+own+":$PATH\"\n"), 0o644)
	r.Environ = []string{"HOME=" + home, "PATH=/usr/bin:/bin", "SHELL=/bin/bash"}
	out, problem, err = r.checkGatewayShells(t.Context(), t.TempDir())
	t.Logf("bash:\n%s", out)
	if err != nil || problem != "" || !strings.Contains(out, "bash -lc tart-golden") {
		t.Errorf("bash with a .bash_profile that prepends: %v %q", err, problem)
	}

	// A shell kolo has no startup wrappers for (here one that prepends
	// the owner's folder itself): the check names what it found.
	sh := filepath.Join(home, "myshell")
	os.WriteFile(sh, []byte("#!/bin/sh\nPATH=\""+own+":$PATH\"; export PATH\nexec /bin/sh \"$@\"\n"), 0o755)
	r.Environ = []string{"HOME=" + home, "PATH=/usr/bin:/bin", "SHELL=" + sh}
	out, problem, err = r.checkGatewayShells(t.Context(), t.TempDir())
	t.Logf("myshell:\n%s\nproblem: %s", out, problem)
	if err != nil || !strings.Contains(problem, "tart-golden in myshell -c is "+own+"/tart-golden, not kolo's gateway") || !strings.Contains(problem, "no golden image") {
		t.Errorf("a shell that prepends: %v %q", err, problem)
	}
	if strings.Contains(problem, "bash -c is") {
		t.Errorf("bash -c reads BASH_ENV: %q", problem)
	}
}
