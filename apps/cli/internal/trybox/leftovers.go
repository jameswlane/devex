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
		containers, inspectErr := e.inspectContainers(ctx, cfg, ids)
		if inspectErr != nil {
			return 0, inspectErr
		}
		if mkErr := os.MkdirAll(lockDir, 0o700); mkErr != nil {
			return 0, fmt.Errorf("prepare try lock directory: %w", mkErr)
		}
		for _, ctr := range containers {
			if ctx.Err() != nil {
				return removed, ctx.Err()
			}
			labels := ctr.Config.Labels
			if labels[labelOwner] != owner {
				continue
			}
			if labels[labelKeep] == "true" {
				continue
			}
			runID := labels[labelRun]
			if !isSafeRunID(runID) {
				continue
			}
			release, lockErr := filelock.Try(filepath.Join(lockDir, runID+".lock"))
			if errors.Is(lockErr, filelock.ErrHeld) {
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

	cleanStaleLocks(lockDir)
	return removed, errors.Join(errs...)
}

func (e *Engine) listOwnedContainers(ctx context.Context, cfg *engineConfig, owner string) ([]string, error) {
	var stdout, stderr bytes.Buffer
	args := []string{"ps", "-a", "-q", "--filter", fmt.Sprintf("label=%s=%s", labelOwner, owner)}
	_, err := e.deps.runner.Run(ctx, e.isolatedSpec(cfg, args, nil, &stdout, &stderr))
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

func (e *Engine) inspectContainers(ctx context.Context, cfg *engineConfig, ids []string) ([]containerInspect, error) {
	args := make([]string, 0, len(ids)+1)
	args = append(args, "inspect")
	args = append(args, ids...)
	var stdout, stderr bytes.Buffer
	_, err := e.deps.runner.Run(ctx, e.isolatedSpec(cfg, args, nil, &stdout, &stderr))
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("inspect leftover containers: %s", explainEngineError(e.Name(), stderr.String(), err))
	}
	var items []containerInspect
	if err := json.Unmarshal(stdout.Bytes(), &items); err != nil {
		return nil, fmt.Errorf("parse leftover container details: %w", err)
	}
	return items, nil
}

func (e *Engine) removeContainerByID(ctx context.Context, cfg *engineConfig, id string) error {
	var stderr bytes.Buffer
	_, err := e.deps.runner.Run(ctx, e.isolatedSpec(cfg, e.removeArgs(id), nil, nil, &stderr))
	if err == nil || isAlreadyGoneError(stderr.String()) {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return fmt.Errorf("remove leftover container %s (%s): %s", id, e.removeCommandText(id), explainEngineError(e.Name(), stderr.String(), err))
}

func cleanStaleLocks(lockDir string) {
	entries, err := os.ReadDir(lockDir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".lock") {
			continue
		}
		release, lockErr := filelock.Try(filepath.Join(lockDir, entry.Name()))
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
