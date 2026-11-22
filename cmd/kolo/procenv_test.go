package main

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// TestDoctorHelperProcess is not a test: procSessionEnv's test runs it as a
// child that waits until its stdin closes.
func TestDoctorHelperProcess(t *testing.T) {
	if os.Getenv("KOLO_DOCTOR_HELPER") != "1" {
		return
	}
	io.Copy(io.Discard, os.Stdin)
	os.Exit(0)
}

// procSessionEnv reads a live process's environment (0059).
func TestProcSessionEnv(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("macOS and Linux only")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	start := func(env ...string) (int, func()) {
		cmd := exec.Command(exe, "-test.run=^TestDoctorHelperProcess$")
		cmd.Env = append([]string{"KOLO_DOCTOR_HELPER=1", "PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME")}, env...)
		in, _ := cmd.StdinPipe()
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		return cmd.Process.Pid, func() { in.Close(); cmd.Wait() }
	}
	pid, stop := start("CLAUDECODE=1", "CLAUDE_CODE_MESSAGING_SOCKET=/tmp/cc-socks/1.sock", "CLAUDE_CODE_SESSION_ID=a b", "ANTHROPIC_MODEL=x")
	defer stop()
	got, err := procSessionEnv(pid)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"CLAUDECODE", "CLAUDE_CODE_MESSAGING_SOCKET", "CLAUDE_CODE_SESSION_ID"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	clean, stop2 := start("ANTHROPIC_MODEL=x")
	defer stop2()
	if got, err := procSessionEnv(clean); err != nil || len(got) != 0 {
		t.Errorf("clean process: %q %v", got, err)
	}
}

func TestServiceSessionEnv(t *testing.T) {
	dir := t.TempDir()
	plist := filepath.Join(dir, "r.plist")
	os.WriteFile(plist, []byte(`<dict><key>Label</key><string>x</string><key>EnvironmentVariables</key><dict>
<key>PATH</key><string>/bin</string><key>CLAUDE_CODE_MESSAGING_TOKEN</key><string>t</string><key>CLAUDECODE</key><string>1</string></dict></dict>`), 0o600)
	if got := serviceSessionEnv(plist); !slices.Equal(got, []string{"CLAUDECODE", "CLAUDE_CODE_MESSAGING_TOKEN"}) {
		t.Errorf("plist: %q", got)
	}
	unit := filepath.Join(dir, "kolo-runner.service")
	os.WriteFile(unit, []byte("[Service]\nExecStart=/k runner\nEnvironment=PATH=/bin\nEnvironment=\"CLAUDE_PID=4\" CLAUDE_CODE_SESSION_ID=s\n"), 0o600)
	if got := serviceSessionEnv(unit); !slices.Equal(got, []string{"CLAUDE_CODE_SESSION_ID", "CLAUDE_PID"}) {
		t.Errorf("unit: %q", got)
	}
}

// kolo doctor warns when the runner or its service carries a Claude Code
// session's variables.
func TestDoctorSessionEnv(t *testing.T) {
	x := newDoctorFixture(t)
	_, fs := x.run(t)
	for _, f := range fs {
		if strings.Contains(f.Message, "agent session") {
			t.Errorf("clean runner: %+v", f)
		}
	}
	var asked []int
	doctorEnv.sessionEnv = func(pid int) ([]string, error) {
		asked = append(asked, pid)
		if pid == 11 {
			return []string{"CLAUDECODE", "CLAUDE_CODE_MESSAGING_SOCKET"}, nil
		}
		return nil, nil
	}
	doctorEnv.services = func(string) []service {
		return []service{{Name: "dev.kolonnade.kolo.runner", File: "/x.plist", Installed: true, Loaded: true, Running: true,
			Exe: x.exe(t), SessionEnv: []string{"CLAUDE_CODE_SESSION_ID"}}}
	}
	_, fs = x.run(t)
	if !slices.Equal(asked, []int{10, 11}) {
		t.Errorf("read the environment of %v, want the parent and its active worker", asked)
	}
	var runnerWarn, serviceWarn *finding
	for i, f := range fs {
		if f.Status == statusWarn && strings.Contains(f.Message, "agent session") {
			switch f.Check {
			case "runner":
				runnerWarn = &fs[i]
			case "service":
				serviceWarn = &fs[i]
			}
		}
	}
	if runnerWarn == nil || !strings.Contains(runnerWarn.Message, "CLAUDECODE, CLAUDE_CODE_MESSAGING_SOCKET") || runnerWarn.Subject != "studio (pid 10)" {
		t.Errorf("runner warning %+v in %+v", runnerWarn, fs)
	}
	if serviceWarn == nil || !strings.Contains(serviceWarn.Message, "CLAUDE_CODE_SESSION_ID") || !serviceWarn.NeedsApproval {
		t.Errorf("service warning %+v", serviceWarn)
	}
}

func (x *doctorFixture) exe(t *testing.T) string {
	t.Helper()
	e, err := doctorEnv.exe()
	if err != nil {
		t.Fatal(err)
	}
	return e
}
