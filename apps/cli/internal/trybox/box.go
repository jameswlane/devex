package trybox

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/jameswlane/devex/apps/cli/internal/filelock"
)

const (
	// Together these end a run within 30 seconds, whatever the engine does.
	// The runner allows a stopped command another 3 seconds.
	removeTimeout  = 20 * time.Second
	mainExitGrace  = 5 * time.Second
	killedExitWait = 2 * time.Second

	lockWait           = 2 * time.Second
	mainProcessScript  = "echo ready; cat >/dev/null; exit 0"
	keptProcessScript  = "trap 'exit 0' TERM INT; while :; do sleep 3600 & wait $!; done"
	bytesPerMegabyte   = 1000 * 1000
	readNotFoundMarker = "no such file or directory"
)

func (e *Engine) startBox(ctx context.Context, opts Options) (*Box, error) {
	if strings.TrimSpace(opts.Image.Ref) == "" {
		return nil, errors.New("container image reference is empty")
	}
	staged, err := validateAndStageFiles(opts.Files, opts.Env)
	if err != nil {
		return nil, err
	}

	stateDir, err := e.deps.stateDir()
	if err != nil {
		return nil, fmt.Errorf("resolve DevEx state directory: %w", err)
	}
	runID, err := e.deps.newRunID()
	if err != nil {
		return nil, err
	}
	if !isSafeRunID(runID) {
		return nil, fmt.Errorf("invalid run ID %q", runID)
	}

	lockDir := tryLocksDir(stateDir)
	if err := os.MkdirAll(lockDir, 0o700); err != nil {
		return nil, fmt.Errorf("create try lock directory: %w", err)
	}
	// The sweep of another run may hold the new file for a moment.
	releaseLock, err := filelock.Acquire(ctx, filepath.Join(lockDir, lockName(runID, e.scope())), lockWait)
	if err != nil {
		return nil, fmt.Errorf("acquire run lock: %w", err)
	}

	cfg, err := makeEngineConfig(e.kind)
	if err != nil {
		releaseLock()
		return nil, err
	}

	owner := ownerID(stateDir)
	box := &Box{
		engine:       e,
		name:         "devex-try-" + runID,
		runID:        runID,
		keep:         opts.Keep,
		cfg:          cfg,
		releaseLock:  releaseLock,
		closeBaseCtx: context.WithoutCancel(ctx),
	}

	containerStarted := false
	cleanupOnError := func(startErr error) error {
		if containerStarted {
			// On an error, always remove the container even when Options.Keep is set.
			box.keep = false
		}
		return errors.Join(startErr, box.closeInternal(context.WithoutCancel(ctx), containerStarted))
	}

	meta, err := e.ensureImage(ctx, cfg, opts)
	if err != nil {
		return nil, cleanupOnError(err)
	}

	created, err := box.launchContainer(ctx, opts, owner)
	if err != nil {
		containerStarted = created
		return nil, cleanupOnError(err)
	}
	containerStarted = true

	if err := verifyIsolation(ctx, e, cfg, box.name, meta); err != nil {
		return nil, cleanupOnError(err)
	}
	if err := prepareContainer(ctx, e, cfg, box.name, opts); err != nil {
		return nil, cleanupOnError(err)
	}
	if err := copyFiles(ctx, e, cfg, box.name, staged, opts); err != nil {
		return nil, cleanupOnError(err)
	}
	return box, nil
}

func (e *Engine) ensureImage(ctx context.Context, cfg *engineConfig, opts Options) (imageMeta, error) {
	meta, exists, err := inspectImage(ctx, e, cfg, opts.Image.Ref)
	if err != nil {
		return imageMeta{}, err
	}
	if exists {
		return meta, nil
	}

	writeProgress(opts.Progress, fmt.Sprintf("Downloading %s (%s)...", opts.Image.Name, opts.Image.Ref))
	var errBuf bytes.Buffer
	stderr := combineWriters(opts.Log, &errBuf)
	_, err = e.deps.runner.Run(ctx, e.pullSpec(cfg, opts.Image.Ref, opts.Log, stderr))
	if err != nil {
		if ctx.Err() != nil {
			return imageMeta{}, ctx.Err()
		}
		return imageMeta{}, fmt.Errorf("download image %s: %s", opts.Image.Ref, explainEngineError(e.Name(), errBuf.String(), err))
	}

	meta, exists, err = inspectImage(ctx, e, cfg, opts.Image.Ref)
	if err != nil {
		return imageMeta{}, err
	}
	if !exists {
		return imageMeta{}, fmt.Errorf("image %s was downloaded but is not available for %s", opts.Image.Ref, e.platform())
	}
	if meta.size > 0 {
		writeProgress(opts.Progress, fmt.Sprintf("Downloaded %s (%s)", opts.Image.Name, formatSizeMB(meta.size)))
	}
	return meta, nil
}

func formatSizeMB(sizeBytes int64) string {
	mb := (sizeBytes + bytesPerMegabyte/2) / bytesPerMegabyte
	if mb < 1 {
		return "<1 MB"
	}
	return fmt.Sprintf("%d MB", mb)
}

func (b *Box) buildRunArgs(opts Options, owner string) []string {
	args := make([]string, 0, 32)
	args = append(args, "run")
	if opts.Keep {
		args = append(args, "-d")
	} else {
		args = append(args, "--rm", "-i")
	}
	args = append(args,
		"--pull=never",
		"--platform", b.engine.platform(),
		"--label", labelRun+"="+b.runID,
		"--label", labelOwner+"="+owner,
		"--label", labelScope+"="+b.engine.scope(),
	)
	if opts.Keep {
		args = append(args, "--label", labelKeep+"=true")
	}
	args = append(args, "--name", b.name)
	if b.engine.kind == enginePodman {
		args = append(args, "--http-proxy=false", "--env-host=false")
	}
	args = append(args, "--cap-drop=ALL")
	for _, capName := range requiredCapabilities {
		args = append(args, "--cap-add="+capName)
	}
	args = append(args, opts.Image.Ref, "sh", "-c")
	if opts.Keep {
		args = append(args, keptProcessScript)
	} else {
		args = append(args, mainProcessScript)
	}
	return args
}

func (b *Box) launchContainer(ctx context.Context, opts Options, owner string) (bool, error) {
	args := b.buildRunArgs(opts, owner)
	if opts.Keep {
		var errBuf bytes.Buffer
		stderr := combineWriters(opts.Log, &errBuf)
		_, err := b.engine.deps.runner.Run(ctx, b.engine.isolatedStreamSpec(b.cfg, args, nil, opts.Log, stderr))
		if err != nil {
			if ctx.Err() != nil {
				return true, ctx.Err()
			}
			// The engine may have created the container before it failed.
			return true, fmt.Errorf("start container: %s", explainEngineError(b.engine.Name(), errBuf.String(), err))
		}
		return true, nil
	}

	spec := b.engine.isolatedStreamSpec(b.cfg, args, nil, nil, nil)
	proc, err := b.engine.deps.runner.Start(spec)
	if err != nil {
		return false, fmt.Errorf("start container: %w", err)
	}

	b.mainProc = proc
	b.stdin = proc.Stdin()
	b.waitDone = make(chan struct{})

	var stderrBuf bytes.Buffer
	stderrDone := make(chan struct{})
	go func() {
		defer close(stderrDone)
		_, _ = io.Copy(&stderrBuf, proc.Stderr())
	}()

	readyCh := make(chan bool, 1)
	stdoutDone := make(chan struct{})
	go func() {
		defer close(stdoutDone)
		scanner := bufio.NewScanner(proc.Stdout())
		sentReady := false
		for scanner.Scan() {
			if !sentReady && strings.TrimSpace(scanner.Text()) == "ready" {
				sentReady = true
				readyCh <- true
			}
		}
		if !sentReady {
			readyCh <- false
		}
	}()

	go func() {
		defer close(b.waitDone)
		// Wait closes the pipes, so it must come after the last read.
		<-stdoutDone
		<-stderrDone
		_ = proc.Wait()
	}()

	select {
	case ok := <-readyCh:
		if ok {
			return true, nil
		}
		b.endMainProcess()
		if ctx.Err() != nil {
			return true, ctx.Err()
		}
		text := ""
		select {
		case <-stderrDone:
			text = stderrBuf.String()
		default:
		}
		return true, fmt.Errorf("container exited before becoming ready: %s", explainEngineError(b.engine.Name(), text, errors.New("container exited")))
	case <-ctx.Done():
		// The engine must not create the container after it was removed.
		_ = proc.Terminate()
		b.endMainProcess()
		return true, ctx.Err()
	}
}

// endMainProcess waits for the engine's run command, and kills it when it
// doesn't end.
func (b *Box) endMainProcess() {
	if b.mainProc == nil {
		return
	}
	proc := b.mainProc
	b.mainProc = nil
	_ = b.stdin.Close()
	select {
	case <-b.waitDone:
		return
	case <-time.After(mainExitGrace):
	}
	_ = proc.Kill()
	select {
	case <-b.waitDone:
	case <-time.After(killedExitWait):
	}
}

func (b *Box) runCommand(ctx context.Context, args []string, stdout, stderr io.Writer) (int, error) {
	if len(args) == 0 {
		return 0, errors.New("command arguments are empty")
	}
	b.mu.Lock()
	closed := b.closed
	b.mu.Unlock()
	if closed {
		return 0, errors.New("container is already closed")
	}

	execArgs := make([]string, 0, len(args)+7)
	execArgs = append(execArgs, "exec", "-u", User, "-w", Home, b.name, runWrapperPath)
	execArgs = append(execArgs, args...)

	code, err := b.engine.deps.runner.Run(ctx, b.engine.isolatedStreamSpec(b.cfg, execArgs, nil, stdout, stderr))
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}
	if err == nil {
		return 0, nil
	}
	if code >= 0 {
		return code, nil
	}
	return 0, fmt.Errorf("run command in container: %w", err)
}

func (b *Box) readFile(ctx context.Context, containerPath string, limit int64) ([]byte, error) {
	cleanPath, err := validateContainerPath(containerPath)
	if err != nil {
		return nil, err
	}
	if limit < 0 {
		return nil, fmt.Errorf("read limit must be non-negative, got %d", limit)
	}
	b.mu.Lock()
	closed := b.closed
	b.mu.Unlock()
	if closed {
		return nil, errors.New("container is already closed")
	}

	out := &limitedBuffer{limit: limit}
	var errBuf bytes.Buffer
	args := []string{"exec", "-u", "0", b.name, "head", "-c", strconv.FormatInt(limit, 10), "--", cleanPath}
	_, err = b.engine.deps.runner.Run(ctx, b.engine.isolatedStreamSpec(b.cfg, args, nil, out, &errBuf))
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if strings.Contains(strings.ToLower(errBuf.String()), readNotFoundMarker) {
			return nil, fmt.Errorf("read %s from container: %w", cleanPath, os.ErrNotExist)
		}
		return nil, fmt.Errorf("read %s from container: %s", cleanPath, explainCommandError(errBuf.String(), err))
	}
	return out.buf.Bytes(), nil
}

type limitedBuffer struct {
	buf   bytes.Buffer
	limit int64
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	rem := l.limit - int64(l.buf.Len())
	if rem <= 0 {
		return len(p), nil
	}
	if int64(len(p)) > rem {
		l.buf.Write(p[:rem])
		return len(p), nil
	}
	return l.buf.Write(p)
}

func (b *Box) closeInternal(parent context.Context, removeContainer bool) error {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return nil
	}
	b.closed = true
	b.mu.Unlock()

	defer func() {
		b.cfg.cleanup()
		if b.releaseLock != nil {
			b.releaseLock()
		}
	}()

	if b.keep || !removeContainer {
		return nil
	}

	closeCtx, cancel := context.WithTimeout(parent, removeTimeout)
	defer cancel()

	// Remove the container while stdin is still open so --rm does not race
	// with explicit removal. If it already exited, treat "already gone" or
	// "removal in progress" as success after waiting for the run process.
	var rmErrBuf bytes.Buffer
	_, rmErr := b.engine.deps.runner.Run(closeCtx, b.engine.isolatedSpec(b.cfg, b.engine.removeArgs(b.name), nil, &rmErrBuf))

	b.endMainProcess()

	if rmErr == nil || isAlreadyGoneError(rmErrBuf.String()) {
		return nil
	}
	return fmt.Errorf("remove container %s: %s (remove it manually with: %s)",
		b.name,
		explainEngineError(b.engine.Name(), rmErrBuf.String(), rmErr),
		b.engine.removeCommandText(b.name),
	)
}

func (b *Box) keptHelp() string {
	cli := b.engine.cliName
	if cli == "" {
		cli = strings.ToLower(string(b.engine.kind))
	}
	return fmt.Sprintf("Container %s was kept.\nOpen a shell: %s exec -it -u %s -w %s %s bash\nRemove it:    %s",
		b.name,
		cli,
		User,
		Home,
		b.name,
		b.engine.removeCommandText(b.name),
	)
}
