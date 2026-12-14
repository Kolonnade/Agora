package runtime

import (
	"fmt"
	"syscall"
	"time"
)

// StoppedCheckInterval is how often a runtime's process is checked for
// being stopped (state T, 0189).
var StoppedCheckInterval = 2 * time.Second

// watchStopped checks the process every StoppedCheckInterval until it
// exits. A stopped process (a CLI stopped by a terminal it touched, or
// someone's SIGSTOP) does nothing and says nothing, so its coder sits idle
// (0189): it is resumed with SIGCONT to its group, and reported through
// alert (the first three times, then every 30th, so a process that keeps
// being stopped doesn't flood the view).
func (p *Process) watchStopped(alert func(string)) {
	t := time.NewTicker(StoppedCheckInterval)
	defer t.Stop()
	pid := p.Cmd.Process.Pid
	n := 0
	for {
		select {
		case <-p.done:
			return
		case <-t.C:
		}
		if stopped, err := processStopped(pid); err != nil || !stopped || p.Exited() {
			continue
		}
		n++
		if n <= 3 || n%30 == 0 {
			alert(fmt.Sprintf("the CLI (pid %d) was stopped (state T: SIGTTOU, SIGTTIN or SIGSTOP); resumed it with SIGCONT (%d so far)", pid, n))
		}
		_ = killGroup(p.Cmd, syscall.SIGCONT)
	}
}
