//go:build !unix

package trybox

import (
	"os/exec"
	"time"
)

func configureProcessGroup(cmd *exec.Cmd, _ bool) {
	cmd.WaitDelay = 3 * time.Second
}

func terminateProcessGroup(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	return cmd.Process.Kill()
}

func killProcessGroup(cmd *exec.Cmd) error { return terminateProcessGroup(cmd) }
