package sdk

import (
	"context"
	"errors"
	"syscall"
	"time"
)

// maxBusyDelay is the longest wait between attempts to start a busy file.
const maxBusyDelay = 512 * time.Millisecond

// downloadedPluginInfo asks a plugin that was just written for its metadata.
//
// Closing the file isn't enough to run it when plugins download side by side: a
// process started for another plugin holds a copy of the open file until it
// becomes that plugin, and the system refuses to run a file open for writing.
// That takes moments, so the start is tried again.
func downloadedPluginInfo(ctx context.Context, path string) ([]byte, error) {
	for delay := time.Millisecond; ; delay *= 2 {
		output, err := NewCommandContext(ctx, path, "--plugin-info").Output()
		if !errors.Is(err, syscall.ETXTBSY) || delay > maxBusyDelay {
			return output, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(delay):
		}
	}
}
