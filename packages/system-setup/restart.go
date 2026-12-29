package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// A changed preference only takes effect once its app restarts, but the next run
// can only see the preference. restartMarker is the file that exists from before
// the change until the app restarted, so an interrupted or failed restart is
// done again instead of being taken for a finished change.
func restartMarker(paths sdk.Paths, app string) string {
	return filepath.Join(paths.State, "system-setup", "restart-"+app)
}

// restartPending counts a marker that can't be checked as present: one restart
// too many does no harm.
func restartPending(paths sdk.Paths, app string) bool {
	return markerPresent(restartMarker(paths, app))
}

func markerPresent(path string) bool {
	_, err := os.Lstat(path)
	return !errors.Is(err, os.ErrNotExist)
}

func markRestart(paths sdk.Paths, app string) error {
	marker := restartMarker(paths, app)
	if err := os.MkdirAll(filepath.Dir(marker), 0o755); err != nil {
		return fmt.Errorf("record that %s has to restart: %w", app, err)
	}
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		return fmt.Errorf("record that %s has to restart: %w", app, err)
	}
	return nil
}

func clearRestart(paths sdk.Paths, app string) error {
	if err := os.Remove(restartMarker(paths, app)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("record that %s restarted: %w", app, err)
	}
	return nil
}

// restartUserApp quits an app that macOS starts again. An app that is not
// running, or is between restarts, reads its preferences when it starts.
func restartUserApp(ctx context.Context, app string) error {
	var stderr bytes.Buffer
	err := sdk.RunOperation(ctx, sdk.ExecutionRequest{Privilege: sdk.OperationPrivilege{Scope: sdk.ScopeUser}, Name: "killall", Args: []string{app}}, sdk.OperationIO{Stdout: os.Stdout, Stderr: &stderr})
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if strings.Contains(stderr.String()+err.Error(), "No matching processes") {
		return nil
	}
	if detail := strings.TrimSpace(stderr.String()); detail != "" {
		return fmt.Errorf("%w: %s", err, detail)
	}
	return err
}
