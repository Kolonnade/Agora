//go:build !unix

package daemon

import (
	"os/exec"
	"syscall"
)

func setProcessGroup(*exec.Cmd) {}

func killGroup(cmd *exec.Cmd, _ syscall.Signal) error {
	if cmd.Process == nil {
		return nil
	}
	return cmd.Process.Kill()
}
