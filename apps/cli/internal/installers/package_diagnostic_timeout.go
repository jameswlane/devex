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
	// packageDiagnosticPause is how long a package manager that took longer is
	// not asked again, so that checking many apps doesn't wait for each one.
	packageDiagnosticPause = time.Minute
)

// diagnosticWaits remembers which package managers took too long.
var diagnosticWaits = &diagnosticLimiter{until: map[string]time.Time{}}

type diagnosticLimiter struct {
	mu    sync.Mutex
	until map[string]time.Time
}

// limit runs query, which asks the package manager method, for at most
// packageDiagnosticTimeout.
func (l *diagnosticLimiter) limit(ctx context.Context, method string, query func(context.Context) ([]string, error)) ([]string, error) {
	timeout := fmt.Errorf("%s took longer than %s, so this was not checked; the network or one of its repositories may not respond", method, packageDiagnosticTimeout)
	l.mu.Lock()
	paused := time.Now().Before(l.until[method])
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
	l.until[method] = time.Now().Add(packageDiagnosticPause)
	l.mu.Unlock()
	return lines, timeout
}
