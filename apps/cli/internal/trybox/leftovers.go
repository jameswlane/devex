package trybox

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/filelock"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

const (
	labelRun   = "dev.devex.try"
	labelOwner = "dev.devex.try.owner"
	labelKeep  = "dev.devex.try.keep"
	labelScope = "dev.devex.try.engine"
)

func defaultStateDir() (string, error) {
	paths, err := sdk.ResolvePaths()
	if err != nil {
		return "", err
	}
	return paths.State, nil
}

func generateRunID() (string, error) {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate run ID: %w", err)
	}
	return hex.EncodeToString(raw[:]), nil
}

func ownerID(stateDir string) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("uid=%d\x00state=%s", os.Getuid(), filepath.Clean(stateDir))))
	return hex.EncodeToString(sum[:8])
}

func tryLocksDir(stateDir string) string {
	return filepath.Join(stateDir, "try")
}

// scope identifies the engine that a run uses. Only that engine can tell
// whether a run left its container behind.
func (e *Engine) scope() string {
	sum := sha256.Sum256([]byte(string(e.kind) + "\x00" + e.endpoint))
	return hex.EncodeToString(sum[:4])
}

func lockName(runID, scope string) string {
	return runID + "." + scope + ".lock"
}

func isSafeRunID(id string) bool {
	if id == "" || len(id) > 64 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || c == '-'
		if !isHex {
			return false
		}
	}
	return true
}

func (e *Engine) removeLeftovers(ctx context.Context) (int, error) {
	stateDir, err := e.deps.stateDir()
	if err != nil {
		return 0, fmt.Errorf("resolve DevEx state directory: %w", err)
	}
	owner := ownerID(stateDir)
	lockDir := tryLocksDir(stateDir)

	cfg, err := makeEngineConfig(e.kind)
	if err != nil {
		return 0, err
	}
	defer cfg.cleanup()

	ids, err := e.listOwnedContainers(ctx, cfg, owner)
	if err != nil {
		return 0, err
	}

	var removed int
	var errs []error
	if len(ids) > 0 {
		if mkErr := os.MkdirAll(lockDir, 0o700); mkErr != nil {
			return 0, fmt.Errorf("prepare try lock directory: %w", mkErr)
		}
		for _, id := range ids {
			if ctx.Err() != nil {
				return removed, ctx.Err()
			}
			ctr, exists, inspectErr := e.inspectContainer(ctx, cfg, id)
			if inspectErr != nil {
				errs = append(errs, inspectErr)
				continue
			}
			if !exists {
				continue
			}
			labels := ctr.Config.Labels
			if labels[labelOwner] != owner {
				continue
			}
			runID, scope := labels[labelRun], labels[labelScope]
			if !isSafeRunID(runID) || !isSafeRunID(scope) {
				continue
			}
			lockPath := filepath.Join(lockDir, lockName(runID, scope))
			take := filelock.Try
			if labels[labelKeep] == "true" {
				// A finished run removes its lock file. One that is still there
				// belongs to a run that was killed, so nobody was told about the
				// container.
				take = filelock.TryExisting
			}
			release, lockErr := take(lockPath)
			if errors.Is(lockErr, filelock.ErrHeld) || errors.Is(lockErr, fs.ErrNotExist) {
				continue
			}
			if lockErr != nil {
				errs = append(errs, fmt.Errorf("check lock for leftover run %s: %w", runID, lockErr))
				continue
			}
			rmErr := e.removeContainerByID(ctx, cfg, ctr.ID)
			release()
			if rmErr != nil {
				errs = append(errs, rmErr)
				continue
			}
			removed++
		}
	}

	if len(errs) == 0 {
		cleanStaleLocks(lockDir, e.scope())
	}
	return removed, errors.Join(errs...)
}

func (e *Engine) listOwnedContainers(ctx context.Context, cfg *engineConfig, owner string) ([]string, error) {
	var stdout, stderr bytes.Buffer
	args := []string{"ps", "-a", "-q", "--filter", fmt.Sprintf("label=%s=%s", labelOwner, owner)}
	_, err := e.deps.runner.Run(ctx, e.isolatedSpec(cfg, args, &stdout, &stderr))
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("list leftover containers: %s", explainEngineError(e.Name(), stderr.String(), err))
	}
	var ids []string
	for _, line := range strings.Split(strings.TrimSpace(stdout.String()), "\n") {
		if id := strings.TrimSpace(line); id != "" {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

// inspectContainer returns false when the container is gone, because another run
// may end at any time.
func (e *Engine) inspectContainer(ctx context.Context, cfg *engineConfig, id string) (containerInspect, bool, error) {
	var stdout, stderr bytes.Buffer
	_, err := e.deps.runner.Run(ctx, e.isolatedSpec(cfg, []string{"inspect", id}, &stdout, &stderr))
	if err != nil {
		if ctx.Err() != nil {
			return containerInspect{}, false, ctx.Err()
		}
		if isNotFoundError(stderr.String()) {
			return containerInspect{}, false, nil
		}
		return containerInspect{}, false, fmt.Errorf("inspect leftover container %s: %s", id, explainEngineError(e.Name(), stderr.String(), err))
	}
	var items []containerInspect
	if err := json.Unmarshal(stdout.Bytes(), &items); err != nil || len(items) != 1 {
		return containerInspect{}, false, fmt.Errorf("parse details of leftover container %s", id)
	}
	return items[0], true, nil
}

func (e *Engine) removeContainerByID(ctx context.Context, cfg *engineConfig, id string) error {
	var stderr bytes.Buffer
	_, err := e.deps.runner.Run(ctx, e.isolatedSpec(cfg, e.removeArgs(id), nil, &stderr))
	if err == nil || isAlreadyGoneError(stderr.String()) {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return fmt.Errorf("remove leftover container %s (%s): %s", id, e.removeCommandText(id), explainEngineError(e.Name(), stderr.String(), err))
}

// cleanStaleLocks leaves the locks of other engines alone: one may mark a
// container that only its own engine can find.
func cleanStaleLocks(lockDir, scope string) {
	entries, err := os.ReadDir(lockDir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), lockName("", scope)) {
			continue
		}
		release, lockErr := filelock.TryExisting(filepath.Join(lockDir, entry.Name()))
		if lockErr == nil {
			// release removes the lock file before unlocking.
			release()
		}
	}
}

func isAlreadyGoneError(stderr string) bool {
	lower := strings.ToLower(stderr)
	return isNotFoundError(lower) ||
		strings.Contains(lower, "already in progress") ||
		strings.Contains(lower, "is being removed")
}
