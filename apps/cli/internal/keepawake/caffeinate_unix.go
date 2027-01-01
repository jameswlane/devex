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

// caffeinatePath is part of macOS; tests replace it.
var caffeinatePath = "/usr/bin/caffeinate"

func init() {
	if runtime.GOOS == "darwin" {
		hold = caffeinate
	}
}

// caffeinate prevents idle sleep (-i) and, on AC power, system sleep (-s). With
// -w it also ends by itself when this process crashes or is killed.
func caffeinate(ctx context.Context) (func(), error) {
	// A canceled install still cleans up, so only the release ends the hold.
	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	cmd := exec.CommandContext(ctx, caffeinatePath, "-i", "-s", "-w", strconv.Itoa(os.Getpid()))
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
