//go:build unix

package keepawake

import (
	"context"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"syscall"

	"github.com/jameswlane/devex/apps/cli/internal/log"
)

// caffeinateCommand prevents idle sleep (-i) and, on AC power, system sleep
// (-s) until the process pid is gone (-w). Tests replace the program it runs.
var caffeinateCommand = func(ctx context.Context, pid string) *exec.Cmd {
	return exec.CommandContext(ctx, "/usr/bin/caffeinate", "-i", "-s", "-w", pid)
}

func init() {
	if runtime.GOOS == "darwin" {
		hold = caffeinate
	}
}

// caffeinate runs macOS's own tool. Because it waits for this process, it also
// ends by itself when this process crashes or is killed.
func caffeinate(ctx context.Context) (func(), error) {
	// A canceled install still cleans up, so only the release ends the hold.
	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	cmd := caffeinateCommand(ctx, strconv.Itoa(os.Getpid()))
	// Ctrl-C in the terminal must not end it before that cleanup.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		cancel()
		return nil, err
	}
	log.Debug("Keeping the Mac awake during the install", "pid", cmd.Process.Pid)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := cmd.Wait(); ctx.Err() == nil {
			log.Warn("caffeinate stopped early; the Mac may go to sleep during the install", "error", err)
		}
	}()
	return func() {
		cancel()
		<-done
	}, nil
}
