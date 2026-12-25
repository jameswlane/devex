//go:build !unix

package sdk

import (
	"os/exec"
	"time"
)

// A background process that keeps the command's output open must not block Wait.
func configureCancellation(cmd *exec.Cmd) {
	cmd.WaitDelay = 2 * time.Second
}
