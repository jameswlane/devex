package recovery

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/state"
)

// LastFailedRun describes the most recent failed install or template run in the
// local run history (`devex runs list`), or returns nil when none failed.
// Canceled runs are not failures. The recorded error is already redacted.
func LastFailedRun(ctx context.Context) (*RecoveryContext, error) {
	path, err := state.ConfiguredDBPath()
	if err != nil {
		return nil, err
	}
	// Opening the store creates it, and looking must not.
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	store, err := state.OpenBoltStore(path, 0o600)
	if err != nil {
		return nil, err
	}
	defer store.Close()

	runs, err := store.ListRuns(ctx, state.RunFilter{Status: state.RunStatusFailed})
	if err != nil {
		return nil, fmt.Errorf("failed to read the run history: %w", err)
	}
	var last *RecoveryContext
	for _, run := range runs {
		failedAt := run.StartedAt
		if run.CompletedAt != nil {
			failedAt = *run.CompletedAt
		}
		if last != nil && !failedAt.After(last.Timestamp) {
			continue
		}
		target := "template " + run.TemplateID
		if len(run.ApplicationNames) > 0 {
			target = strings.Join(run.ApplicationNames, ", ")
		}
		last = &RecoveryContext{
			Operation: string(run.Action),
			Error:     run.Error,
			Timestamp: failedAt,
			RunID:     run.ID,
			Target:    target,
		}
	}
	return last, nil
}
