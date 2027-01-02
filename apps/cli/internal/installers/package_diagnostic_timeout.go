package installers

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

var (
	// packageDiagnosticTimeout is how long a package manager may take for one
	// read-only query of an installed package, such as where it came from.
	// Zypper alone waits a minute for each server that doesn't answer.
	packageDiagnosticTimeout = 20 * time.Second
	// packageDiagnosticPause is how long a query that took longer is not made
	// again, so that checking many apps doesn't wait for each one.
	packageDiagnosticPause = time.Minute
)

// diagnosticWaits remembers which queries took too long.
var diagnosticWaits = &diagnosticLimiter{until: map[diagnosticQuery]time.Time{}}

// diagnosticQuery is a command of a package manager's plugin. Each one counts
// on its own, because only some of them may need the network.
type diagnosticQuery struct{ method, command string }

type diagnosticLimiter struct {
	mu    sync.Mutex
	until map[diagnosticQuery]time.Time
}

// limit runs query, which is what asked says, for at most
// packageDiagnosticTimeout.
func (l *diagnosticLimiter) limit(ctx context.Context, asked diagnosticQuery, query func(context.Context) ([]string, error)) ([]string, error) {
	timeout := fmt.Errorf("%s took longer than %s, so this was not checked; the network or one of its repositories may not respond: %w", asked.method, packageDiagnosticTimeout, context.DeadlineExceeded)
	l.mu.Lock()
	paused := time.Now().Before(l.until[asked])
	l.mu.Unlock()
	if paused {
		return nil, timeout
	}

	queryCtx, cancel := context.WithTimeout(ctx, packageDiagnosticTimeout)
	defer cancel()
	lines, err := query(queryCtx)
	if err == nil || ctx.Err() != nil || !errors.Is(queryCtx.Err(), context.DeadlineExceeded) {
		return lines, err
	}
	l.mu.Lock()
	l.until[asked] = time.Now().Add(packageDiagnosticPause)
	l.mu.Unlock()
	return lines, timeout
}
