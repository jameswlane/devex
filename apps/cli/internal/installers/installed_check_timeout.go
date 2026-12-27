package installers

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"time"
)

// ErrInstalledCheckTimeout marks an installed-state query whose plugin did not
// answer before the CLI's own deadline expired.
var ErrInstalledCheckTimeout = errors.New("plugin did not answer the installed check")

// InstalledCheckTimeout returns the deadline for an installed-state query over
// appCount apps. It is a package variable so specs can shorten it.
var InstalledCheckTimeout = func(appCount int) time.Duration {
	if appCount < 0 {
		appCount = 0
	}
	return time.Minute + time.Duration(appCount)*3*time.Second
}

type installedCheckTimeoutError struct {
	plugin string
	limit  time.Duration
}

func (e *installedCheckTimeoutError) Error() string {
	return fmt.Sprintf("plugin %s did not answer the installed check within %s", e.plugin, e.limit)
}

func (e *installedCheckTimeoutError) Unwrap() error {
	return ErrInstalledCheckTimeout
}

var unansweredPlugins = struct {
	mu      sync.Mutex
	plugins map[string]time.Duration
	warned  map[string]bool
}{
	plugins: make(map[string]time.Duration),
	warned:  make(map[string]bool),
}

// RunInstalledCheck runs fn under InstalledCheckTimeout(appCount). When
// pluginName is non-empty and our own limit expires while ctx is still live,
// pluginName is recorded for the rest of the process so later checks return
// immediately instead of waiting again. A cancelled or expired parent context
// is returned as ctx.Err() and is never recorded.
func RunInstalledCheck(ctx context.Context, pluginName string, appCount int, fn func(context.Context) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if pluginName != "" {
		unansweredPlugins.mu.Lock()
		limit, timedOut := unansweredPlugins.plugins[pluginName]
		unansweredPlugins.mu.Unlock()
		if timedOut {
			return &installedCheckTimeoutError{plugin: pluginName, limit: limit}
		}
	}

	limit := InstalledCheckTimeout(appCount)
	queryCtx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()

	err := fn(queryCtx)
	if err == nil {
		return nil
	}
	// Only our own deadline counts as a silent plugin; a cancelled or expired
	// parent context must surface as that context's error without recording.
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(queryCtx.Err(), context.DeadlineExceeded) {
		if pluginName != "" {
			unansweredPlugins.mu.Lock()
			unansweredPlugins.plugins[pluginName] = limit
			unansweredPlugins.mu.Unlock()
			return &installedCheckTimeoutError{plugin: pluginName, limit: limit}
		}
		return fmt.Errorf("installed check did not answer within %s: %w", limit, ErrInstalledCheckTimeout)
	}
	return err
}

// UnansweredPlugins returns the sorted names of plugins whose installed check
// did not answer within the CLI's limit during this process.
func UnansweredPlugins() []string {
	unansweredPlugins.mu.Lock()
	defer unansweredPlugins.mu.Unlock()
	names := make([]string, 0, len(unansweredPlugins.plugins))
	for name := range unansweredPlugins.plugins {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// WarnUnansweredPluginOnce writes message to w at most once per key in this
// process so plain and automated paths surface a silent plugin without
// repeating the warning for every application.
func WarnUnansweredPluginOnce(w io.Writer, key, message string) {
	if w == nil || message == "" {
		return
	}
	if key == "" {
		key = message
	}
	unansweredPlugins.mu.Lock()
	if unansweredPlugins.warned[key] {
		unansweredPlugins.mu.Unlock()
		return
	}
	unansweredPlugins.warned[key] = true
	unansweredPlugins.mu.Unlock()
	_, _ = fmt.Fprintln(w, message)
}

// ResetUnansweredPluginsForTesting clears the recorded unanswered plugins and
// stderr warning deduplication state.
func ResetUnansweredPluginsForTesting() {
	unansweredPlugins.mu.Lock()
	clear(unansweredPlugins.plugins)
	clear(unansweredPlugins.warned)
	unansweredPlugins.mu.Unlock()
}
