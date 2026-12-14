//go:build unix

package daemon

import (
	"os/exec"
	"syscall"
)

// setProcessGroup starts the command in a session of its own (also its
// own process group), so a timeout or shutdown stops everything it
// started, and it has no controlling terminal to be stopped by when the
// daemon runs in one (0189).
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
