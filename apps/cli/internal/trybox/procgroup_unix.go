//go:build unix

package trybox

import (
	"os/exec"
	"syscall"
	"time"
)

// configureProcessGroup isolates the engine child in its own process group so
// terminal SIGINT reaches only DevEx while DevEx controls container teardown.
func configureProcessGroup(cmd *exec.Cmd, withContext bool) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if withContext {
		cmd.Cancel = func() error {
			return terminateProcessGroup(cmd)
		}
	}
	cmd.WaitDelay = 3 * time.Second
}

func terminateProcessGroup(cmd *exec.Cmd) error {
	return signalProcessGroup(cmd, syscall.SIGTERM)
}

func killProcessGroup(cmd *exec.Cmd) error {
	return signalProcessGroup(cmd, syscall.SIGKILL)
}

func signalProcessGroup(cmd *exec.Cmd, signal syscall.Signal) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	if err := syscall.Kill(-cmd.Process.Pid, signal); err != nil && err != syscall.ESRCH {
		return cmd.Process.Kill()
	}
	return nil
}
