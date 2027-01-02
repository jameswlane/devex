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

func (e *Engine) removeLeftovers(ctx context.Context) (removed int, err error) {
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

	// Runs that hold no lock are dead. Finding them before the containers means
	// that the list has every container they left.
	locks := takeDeadLocks(lockDir, e.scope())
	defer func() { locks.release(err == nil) }()

	ids, err := e.listOwnedContainers(ctx, cfg, owner)
	if err != nil {
		return 0, err
	}
	if len(ids) > 0 {
		if err := os.MkdirAll(lockDir, 0o700); err != nil {
			return 0, fmt.Errorf("prepare try lock directory: %w", err)
		}
	}
	var errs []error
	for _, id := range ids {
		if ctx.Err() != nil {
			return removed, ctx.Err()
		}
		ok, rmErr := e.removeLeftover(ctx, cfg, id, owner, locks)
		if ok {
			removed++
		}
		errs = append(errs, rmErr)
	}
	return removed, errors.Join(errs...)
}

// removeLeftover removes one container, unless its run is active or finished
// with Options.Keep.
func (e *Engine) removeLeftover(ctx context.Context, cfg *engineConfig, id, owner string, locks deadLocks) (bool, error) {
	ctr, exists, err := e.inspectContainer(ctx, cfg, id)
	if err != nil || !exists {
		return false, err
	}
	labels := ctr.Config.Labels
	runID, scope := labels[labelRun], labels[labelScope]
	if labels[labelOwner] != owner || !isSafeRunID(runID) || !isSafeRunID(scope) {
		return false, nil
	}
	dead, err := locks.take(lockName(runID, scope), labels[labelKeep] == "true")
	if err != nil {
		return false, fmt.Errorf("check lock for leftover run %s: %w", runID, err)
	}
	if !dead {
		return false, nil
	}
	if err := e.removeContainerByID(ctx, cfg, ctr.ID); err != nil {
		return false, err
	}
	return true, nil
}

// deadLocks holds the locks of runs that were killed.
type deadLocks struct {
	dir  string
	held map[string]func()
}

// takeDeadLocks takes only locks of the engine in scope. Another lock may mark
// a container that this engine can't see.
func takeDeadLocks(dir, scope string) deadLocks {
	locks := deadLocks{dir: dir, held: map[string]func(){}}
	entries, _ := os.ReadDir(dir)
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), lockName("", scope)) {
			_, _ = locks.take(entry.Name(), true)
		}
	}
	return locks
}

// take reports whether the run of the lock is dead. A finished run removes its
// lock file, so a kept container without one is there on purpose.
func (l deadLocks) take(name string, kept bool) (bool, error) {
	if l.held[name] != nil {
		return true, nil
	}
	try := filelock.Try
	if kept {
		try = filelock.TryExisting
	}
	release, err := try(filepath.Join(l.dir, name))
	if errors.Is(err, filelock.ErrHeld) || errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	l.held[name] = release
	return true, nil
}

// release removes the lock files. After an error they stay for the next run,
// because a container may be left.
func (l deadLocks) release(clean bool) {
	for name, release := range l.held {
		release()
		if !clean {
			_ = os.WriteFile(filepath.Join(l.dir, name), nil, 0o600)
		}
	}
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

func isAlreadyGoneError(stderr string) bool {
	lower := strings.ToLower(stderr)
	return isNotFoundError(lower) ||
		strings.Contains(lower, "already in progress") ||
		strings.Contains(lower, "is being removed")
}
