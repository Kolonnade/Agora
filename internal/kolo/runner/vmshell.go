package runner

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Kolonnade/Karyatid/cli"
	"github.com/Kolonnade/Karyatid/confine"
)

// The owner's shell profile can put other tart, tart-lease and
// tart-golden ahead of the gateway's (0188): every Bash command a CLI runs
// is a zsh (or bash) that reads the owner's startup files, and ~/.zshenv
// or a login shell's /etc/zprofile (path_helper) reorders PATH. Homebrew's
// tart and ~/bin's tart-golden then win, can't see ~/.tart in the sandbox,
// and the agent reads "no golden image".
//
// So a run granted Tart gets ZDOTDIR pointing at a folder of kolo's
// (vmShellDir) whose .zshenv, .zprofile, .zshrc, .zlogin and .zlogout
// each source the owner's file of the same name (from the owner's ZDOTDIR,
// else HOME, kept in KOLO_OWNER_ZDOTDIR) and then move the gateway's folder
// to the front of PATH. zsh reads $ZDOTDIR's files instead of ~/'s, and
// each after the matching /etc file, so the move comes last in every
// startup step, login or not. bash gets the same through BASH_ENV (read by
// every non-interactive bash).

// VMShellEnvOwner names the owner's zsh startup folder for kolo's
// wrappers.
const VMShellEnvOwner = "KOLO_OWNER_ZDOTDIR"

// vmShellDirName is the wrappers' folder inside the gateway's bin folder
// (dot-named: never a command).
const vmShellDirName = ".kolo-shell"

// vmZshFiles are the zsh startup files kolo wraps.
var vmZshFiles = []string{".zshenv", ".zprofile", ".zshrc", ".zlogin", ".zlogout"}

// writeVMShell writes the wrappers for the gateway folder bin into
// bin/.kolo-shell and returns that folder. root is bin, opened.
func writeVMShell(root *os.Root, bin string) (string, error) {
	dir := filepath.Join(bin, vmShellDirName)
	if err := root.MkdirAll(vmShellDirName, 0o700); err != nil {
		return "", err
	}
	q := shQuote(bin)
	for _, f := range vmZshFiles {
		var b strings.Builder
		fmt.Fprintf(&b, "# Written by kolo for a run granted Tart (0188); removed when the run ends.\n")
		fmt.Fprintf(&b, "# Sources your %s, then puts kolo's gateway commands first on PATH.\n", f)
		b.WriteString("_kolo_zd=${ZDOTDIR:-}\n")
		if f == ".zshenv" {
			fmt.Fprintf(&b, "_kolo_owner_zd=${%s:-$HOME}\n", VMShellEnvOwner)
		} else {
			fmt.Fprintf(&b, "_kolo_owner_zd=${_kolo_owner_zd:-${%s:-$HOME}}\n", VMShellEnvOwner)
		}
		// The owner's file runs with their ZDOTDIR, as it would without
		// kolo, and may change it (a .zshenv that sets ZDOTDIR moves the
		// others): that is where the next file is read from.
		b.WriteString("if [[ -n $_kolo_owner_zd && $_kolo_owner_zd != $_kolo_zd && -r $_kolo_owner_zd/" + f + " ]]; then\n")
		b.WriteString("  ZDOTDIR=$_kolo_owner_zd\n")
		b.WriteString("  builtin source \"$_kolo_owner_zd/" + f + "\"\n")
		b.WriteString("  if [[ -n ${ZDOTDIR:-} && $ZDOTDIR != $_kolo_zd ]]; then _kolo_owner_zd=$ZDOTDIR; fi\n")
		b.WriteString("  ZDOTDIR=$_kolo_zd\n")
		b.WriteString("fi\n")
		fmt.Fprintf(&b, "_kolo_gate=%s\n", q)
		b.WriteString("path=(\"$_kolo_gate\" ${path:#${(b)_kolo_gate}})\n")
		b.WriteString("export PATH\n")
		if err := root.WriteFile(filepath.Join(vmShellDirName, f), []byte(b.String()), 0o600); err != nil {
			return "", err
		}
	}
	bash := "# Written by kolo for a run granted Tart (0188): BASH_ENV, read by every\n" +
		"# non-interactive bash. Puts kolo's gateway commands first on PATH.\n" +
		"_kolo_gate=" + q + "\n" +
		"_kolo_p=\":$PATH:\"\n" +
		"while [ \"${_kolo_p#*:\"$_kolo_gate\":}\" != \"$_kolo_p\" ]; do _kolo_p=\"${_kolo_p%%:\"$_kolo_gate\":*}:${_kolo_p#*:\"$_kolo_gate\":}\"; done\n" +
		"_kolo_p=\"${_kolo_p#:}\"; _kolo_p=\"${_kolo_p%:}\"\n" +
		"PATH=\"$_kolo_gate${_kolo_p:+:$_kolo_p}\"; export PATH\n" +
		"unset _kolo_p _kolo_gate\n"
	if err := root.WriteFile(filepath.Join(vmShellDirName, "bash_env"), []byte(bash), 0o600); err != nil {
		return "", err
	}
	return dir, nil
}

// vmShellEnv is what a run granted Tart gains for its shells: ZDOTDIR and
// BASH_ENV pointing at kolo's wrappers, and where the owner's zsh files
// are (their ZDOTDIR, else home).
func vmShellEnv(dir string, environ []string, home string) []string {
	owner := envValue(environ, "ZDOTDIR")
	if owner == "" || owner == dir {
		owner = orStr(envValue(environ, "HOME"), home)
	}
	return []string{"ZDOTDIR=" + dir, "BASH_ENV=" + filepath.Join(dir, "bash_env"), VMShellEnvOwner + "=" + owner}
}

// shQuote single-quotes s for sh and zsh.
func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// checkGatewayShells (0188) resolves the gateway's commands through the
// shells a run's CLI starts, with the environment a run granted Tart gets
// (the scrubbed runner environment, the gateway's folder first on PATH,
// kolo's startup wrappers): the user's shell with -c and as a login shell
// (-lc: /etc/zprofile's path_helper, ~/.zprofile), and bash -c. It runs
// outside the sandbox, where more of the owner's profile is visible, and
// reports each name that resolves outside kolo's folder.
func (r *Runner) checkGatewayShells(ctx context.Context, tmp string) (out string, problem string, err error) {
	g, err := r.newVMGate(filepath.Join(tmp, ".kolo-vm-check"), "check")
	if err != nil {
		return "", "", err
	}
	defer g.Close()
	env := CleanEnv(r.environ(), confine.EnvOptions{Runtime: cli.Claude})
	env = setEnv(env, []string{"HOME=" + orStr(envValue(env, "HOME"), r.Home)})
	env = setEnv(env, g.Env(envValue(env, "PATH")))
	shell := orStr(envValue(env, "SHELL"), "/bin/zsh")
	type probe struct{ label, bin, flag string }
	probes := []probe{{filepath.Base(shell) + " -c", shell, "-c"}, {filepath.Base(shell) + " -lc", shell, "-lc"}}
	if filepath.Base(shell) != "bash" {
		if b, err := exec.LookPath("bash"); err == nil {
			probes = append(probes, probe{"bash -c", b, "-c"})
		}
	}
	var b strings.Builder
	var bad []string
	fmt.Fprintf(&b, "Through the shells a run's CLI starts (kolo's folder: %s):\n", g.bin)
	for _, p := range probes {
		cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		cmd := exec.CommandContext(cctx, p.bin, p.flag, "for n in "+strings.Join(VMGateTools, " ")+"; do printf '%s %s\\n' \"$n\" \"$(command -v \"$n\" || echo missing)\"; done")
		cmd.Env, cmd.Dir = env, tmp
		cmd.Stdin = nil
		o, err := cmd.Output()
		cancel()
		if err != nil {
			fmt.Fprintf(&b, "  %s: %v\n", p.label, err)
			bad = append(bad, p.label+" did not run: "+err.Error())
			continue
		}
		for _, line := range strings.Split(strings.TrimSpace(string(o)), "\n") {
			name, at, ok := strings.Cut(line, " ")
			if !ok || !slices.Contains(VMGateTools, name) {
				continue
			}
			mark := "ok"
			if filepath.Dir(at) != g.bin {
				mark = "NOT kolo's"
				bad = append(bad, fmt.Sprintf("%s in %s is %s, not kolo's gateway", name, p.label, at))
			}
			fmt.Fprintf(&b, "  %-8s %-12s %s (%s)\n", p.label, name, at, mark)
		}
	}
	if len(bad) > 0 {
		problem = strings.Join(bad, "; ") + ". Your shell profile (~/.zshenv, ~/.zprofile, ~/.zshrc, BASH_ENV, or /etc/zprofile's path_helper) puts another folder ahead of kolo's after kolo's own startup files ran; " +
			"in a run those commands can't see ~/.tart from the sandbox and report \"no golden image\" or no leases. Make the profile leave PATH's first entry alone when KOLO_VM_GATE is set, and check again."
	}
	return b.String(), problem, nil
}
