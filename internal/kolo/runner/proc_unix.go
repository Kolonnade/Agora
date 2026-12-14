//go:build unix

package runner

import (
	"os/exec"
	"syscall"
)

// setProcessGroup starts the command in a session of its own (which is
// also its own process group), so a timeout or shutdown stops everything
// it started, and so it has no controlling terminal: kolo runner may run
// in a terminal, and a child in a background group of that terminal's
// session is stopped (SIGTTOU or SIGTTIN) when it touches the tty (0189).
func setProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

func killGroup(cmd *exec.Cmd, sig syscall.Signal) error {
	if cmd.Process == nil {
		return nil
	}
	if err := syscall.Kill(-cmd.Process.Pid, sig); err != nil {
		return cmd.Process.Signal(sig)
	}
	return nil
}
