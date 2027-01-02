package sdk

import (
	"context"
	"os/exec"
	"sync/atomic"
)

// NewCommandContext constructs all subprocesses launched by the SDK. It defaults
// to exec.CommandContext with graceful Unix cancellation and may be replaced
// before concurrent use, for example
// by sdktest to reject commands outside its fake-executable allowlist.
// A replacement must preserve context cancellation and return a non-nil Cmd;
// rejected commands carry Cmd.Err so Start, Run, and Output fail before execution.
var NewCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	configureCancellation(cmd)
	return cmd
}

// TrackCancellation wraps a context command before it starts. The returned
// function reports whether cancellation actually signalled the process.
func TrackCancellation(cmd *exec.Cmd) func() bool {
	var stopped atomic.Bool
	if cancel := cmd.Cancel; cancel != nil {
		cmd.Cancel = func() error {
			err := cancel()
			if err == nil {
				stopped.Store(true)
			}
			return err
		}
	}
	return stopped.Load
}
