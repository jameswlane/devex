package sdk

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// OutputRedactor scrubs sensitive values from plugin output streams, progress
// messages, and errors at the transport boundary.
type OutputRedactor interface {
	Redact(text string) string
	Writer(w io.Writer) io.WriteCloser
}

type outputRedactorContextKey struct{}

// WithOutputRedactor attaches r to ctx so RunBinary redacts plugin output
// streams, progress messages, result errors, and returned errors.
func WithOutputRedactor(ctx context.Context, r OutputRedactor) context.Context {
	return context.WithValue(ctx, outputRedactorContextKey{}, r)
}

func outputRedactorFromContext(ctx context.Context) OutputRedactor {
	if ctx == nil {
		return nil
	}
	r, _ := ctx.Value(outputRedactorContextKey{}).(OutputRedactor)
	return r
}

type redactedTransportError struct {
	err  error
	text string
}

func (e *redactedTransportError) Error() string { return e.text }
func (e *redactedTransportError) Unwrap() error { return e.err }

func redactTransportError(err error, r OutputRedactor) error {
	if err == nil || r == nil {
		return err
	}
	text := r.Redact(err.Error())
	if text == err.Error() {
		return err
	}
	return &redactedTransportError{err: err, text: text}
}

// redactResponse scrubs display messages and error strings in a plugin
// response. It deliberately leaves Item, Status, Version, Changes, and Data
// untouched because the CLI acts on them structurally (undo records, schema
// cache, item-from-operand, and URL validation of descriptions).
func redactResponse(resp *Response, r OutputRedactor) {
	for i := range resp.Events {
		resp.Events[i].Message = r.Redact(resp.Events[i].Message)
		resp.Events[i].Error = r.Redact(resp.Events[i].Error)
	}
	for i := range resp.Progress {
		resp.Progress[i].Message = r.Redact(resp.Progress[i].Message)
	}
	for i := range resp.Results {
		resp.Results[i].Error = r.Redact(resp.Results[i].Error)
	}
}

// PluginRunOptions configures caller-owned streams, environment overrides,
// working directory, and optional progress callback for executing a plugin.
type PluginRunOptions struct {
	IO         OperationIO
	Env        []string // KEY=VALUE assignments layered on top of the inherited environment
	Dir        string
	OnProgress func(ProgressEvent)
}

// PluginProbeError reports that an installed plugin did not describe itself, so
// its protocol version is unknown rather than outdated.
type PluginProbeError struct {
	Plugin  string
	Timeout time.Duration // the limit the plugin exceeded, or 0 if it failed another way
	Err     error
}

func (e *PluginProbeError) Error() string {
	if e.TimedOut() {
		return fmt.Sprintf("plugin %s timed out: it did not report its version within %s; try again when the system is less busy", e.Plugin, e.Timeout)
	}
	return fmt.Sprintf("plugin %s could not report its version: %v; reinstall it with 'devex plugin update %s'", e.Plugin, e.Err, e.Plugin)
}

// Unwrap returns the failure of the plugin's process or output.
func (e *PluginProbeError) Unwrap() error { return e.Err }

// TimedOut reports whether the plugin was too slow, which says nothing about
// whether it works.
func (e *PluginProbeError) TimedOut() bool { return e.Timeout > 0 }

// CheckAPIVersion verifies that the plugin speaks this SDK's APIVersion. It
// returns a *PluginProbeError if the installed plugin did not say.
func (m PluginMetadata) CheckAPIVersion(pluginName string) error {
	if m.probeErr != nil {
		return m.probeErr
	}
	return CheckAPIVersion(pluginName, m.APIVersion)
}

// Run executes an installed v2 plugin using the private per-run file transport.
func (em *ExecutableManager) Run(ctx context.Context, pluginName string, req Request, opts PluginRunOptions) (Response, error) {
	if err := ctx.Err(); err != nil {
		return Response{}, err
	}
	em.mu.RLock()
	filter := em.pluginFilter
	em.mu.RUnlock()
	if filter != nil {
		if err := filter(pluginName); err != nil {
			return Response{}, err
		}
	}
	for _, entry := range opts.Env {
		if !validEnvironmentAssignment(entry) {
			return Response{}, fmt.Errorf("plugin environment requires NAME=value assignments")
		}
	}

	plugins := em.ListPluginsWithContext(ctx)
	if err := ctx.Err(); err != nil {
		return Response{}, err
	}
	pluginInfo, exists := plugins[pluginName]
	if !exists {
		return Response{}, fmt.Errorf("plugin %s is not installed", pluginName)
	}
	if err := pluginInfo.CheckAPIVersion(pluginName); err != nil {
		return Response{}, err
	}

	var privilege *OperationPrivilege
	if !req.Options.DryRun {
		privilege = PluginOperationPrivilege(pluginInfo.PluginInfo, req)
	}
	return RunBinary(ctx, pluginInfo.Path, req, privilege, opts)
}

// RunBinary executes a plugin binary directly using the v2 per-run file transport.
// The per-run directory (0700) and request/response files (0600) are always removed
// before returning, including on error or context cancellation.
func RunBinary(ctx context.Context, binaryPath string, req Request, privilege *OperationPrivilege, opts PluginRunOptions) (resp Response, err error) {
	redactor := outputRedactorFromContext(ctx)
	defer func() {
		err = redactTransportError(err, redactor)
	}()

	if err := ctx.Err(); err != nil {
		return Response{}, err
	}
	for _, entry := range opts.Env {
		if !validEnvironmentAssignment(entry) {
			return Response{}, fmt.Errorf("plugin environment requires NAME=value assignments")
		}
	}

	if req.Options.DryRun {
		privilege = nil
	}
	if req.APIVersion == 0 {
		req.APIVersion = APIVersion
	}
	unattended := unattendedContext(ctx) || req.Options.Unattended
	if unattended {
		req.Options.Unattended = true
	}

	runDir, reqPath, respPath, err := prepareTransportFiles(req, privilege)
	if err != nil {
		return Response{}, err
	}
	defer func() { _ = os.RemoveAll(runDir) }()

	transportArgs := []string{"--request", reqPath, "--response", respPath}

	streams := opts.IO
	var diagnostic diagnosticTail
	var stdoutRedactor, stderrRedactor io.WriteCloser
	if redactor != nil {
		if streams.Stdout != nil {
			stdoutRedactor = redactor.Writer(streams.Stdout)
			streams.Stdout = stdoutRedactor
		}
		stderrSink := streams.Stderr
		if stderrSink == nil {
			stderrSink = io.Discard
		}
		// Place the diagnostic tail behind the redacting writer so 64KiB tail
		// truncation cannot slice a sensitive value in half.
		stderrRedactor = redactor.Writer(io.MultiWriter(stderrSink, &diagnostic))
		streams.Stderr = stderrRedactor
	} else {
		if streams.Stderr == nil {
			streams.Stderr = io.Discard
		}
		streams.Stderr = io.MultiWriter(streams.Stderr, &diagnostic)
	}
	closeRedactors := func() {
		if stdoutRedactor != nil {
			_ = stdoutRedactor.Close()
			stdoutRedactor = nil
		}
		if stderrRedactor != nil {
			_ = stderrRedactor.Close()
			stderrRedactor = nil
		}
	}
	defer closeRedactors()

	if unattended {
		streams.Stdin = nil
	}

	var runErr error
	var stopped func() bool
	if privilege != nil {
		dir := opts.Dir
		if dir == "" {
			var dirErr error
			dir, dirErr = os.Getwd()
			if dirErr != nil {
				return Response{}, dirErr
			}
		}
		execReq := ExecutionRequest{
			Privilege:  *privilege,
			Name:       binaryPath,
			Args:       transportArgs,
			Dir:        dir,
			Unattended: unattended,
		}
		if privilege.Scope == ScopeUser {
			execReq.Env = []string{"PATH=" + os.Getenv("PATH")}
		}
		execReq.Env = append(execReq.Env, opts.Env...)
		runErr = RunOperation(ctx, execReq, streams)
	} else {
		dir := opts.Dir
		if dir != "" && !filepath.IsAbs(dir) {
			cwd, dirErr := os.Getwd()
			if dirErr != nil {
				return Response{}, fmt.Errorf("resolve plugin working directory %q: %w", dir, dirErr)
			}
			dir = filepath.Join(cwd, dir)
		}
		cmd := NewCommandContext(ctx, binaryPath, transportArgs...)
		configureOperationCommand(cmd, ExecutionRequest{
			Unattended: unattended,
			Env:        opts.Env,
			Dir:        dir,
		})
		if req.Command == CommandDescribe {
			stopped = TrackCancellation(cmd)
		}
		runErr = runPreparedCommand(cmd, streams)
	}
	closeRedactors()

	onProgress := opts.OnProgress
	if redactor != nil && onProgress != nil {
		orig := onProgress
		onProgress = func(ev ProgressEvent) {
			ev.Message = redactor.Redact(ev.Message)
			orig(ev)
		}
	}
	resp, parseErr := parseResponseFile(respPath, onProgress)
	if redactor != nil {
		redactResponse(&resp, redactor)
	}

	// Serve can write failed results on SIGTERM. Only keep an independent
	// exit (including unsupported describe) that raced the deadline.
	if cause := ctx.Err(); cause != nil {
		var exit *exec.ExitError
		if !errors.Is(cause, context.DeadlineExceeded) || stopped == nil || stopped() || !errors.As(runErr, &exit) {
			return resp, cause
		}
	}
	// The plugin itself succeeded; a background process it started, such as a
	// daemon, still holds its output.
	if errors.Is(runErr, exec.ErrWaitDelay) {
		runErr = nil
	}
	if runErr != nil {
		decoded := decodeExecutionError(diagnostic.String(), runErr)
		tail := strings.TrimSpace(diagnostic.String())
		if redactor != nil {
			decoded = redactTransportError(decoded, redactor)
		}
		if len(resp.Results) == 0 {
			// Every result below is synthesized; let callers tell a plugin
			// that never answered from one that failed its items.
			decoded = &noPluginResultsError{err: decoded}
		}
		synthesizeMissingFailures(&resp, req, decoded, tail)

		var authErr *AuthorizationError
		var manualErr *ManualRemovalRequiredError
		if errors.As(decoded, &authErr) || errors.As(decoded, &manualErr) {
			return resp, decoded
		}
		if resErr := resp.Err(); resErr != nil {
			return resp, fmt.Errorf("%w: %w", decoded, resErr)
		}
		if tail != "" {
			return resp, fmt.Errorf("%w: %s", decoded, tail)
		}
		return resp, decoded
	}
	if parseErr != nil {
		return resp, parseErr
	}
	// A plugin that exits successfully must still answer every item; a
	// missing result is a failure, not a silent success.
	if len(req.Items) > 0 && req.Command != CommandDescribe && req.Command != CommandSchema {
		synthesizeMissingFailures(&resp, req, errors.New("plugin exited without reporting a result for this item"), "")
	}
	if resErr := resp.Err(); resErr != nil {
		return resp, resErr
	}
	return resp, nil
}

func prepareTransportFiles(req Request, privilege *OperationPrivilege) (runDir, reqPath, respPath string, err error) {
	reqBytes, err := json.Marshal(req)
	if err != nil {
		return "", "", "", fmt.Errorf("marshal plugin request: %w", err)
	}

	dir, err := os.MkdirTemp("", "devex-run-*")
	if err != nil {
		return "", "", "", fmt.Errorf("create plugin run directory: %w", err)
	}
	// Error returns clear the named results, so cleanup holds its own copy.
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.RemoveAll(dir)
		}
	}()
	runDir = dir

	reqPath = filepath.Join(runDir, "request.json")
	reqFile, err := os.OpenFile(reqPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", "", "", fmt.Errorf("create request file: %w", err)
	}
	if _, err := reqFile.Write(reqBytes); err != nil {
		_ = reqFile.Close()
		return "", "", "", fmt.Errorf("write request file: %w", err)
	}
	if err := reqFile.Close(); err != nil {
		return "", "", "", fmt.Errorf("close request file: %w", err)
	}

	respPath = filepath.Join(runDir, "events.ndjson")
	respFile, err := os.OpenFile(respPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", "", "", fmt.Errorf("create response file: %w", err)
	}
	if err := respFile.Close(); err != nil {
		return "", "", "", fmt.Errorf("close response file: %w", err)
	}

	if err := chownTransportFiles(privilege, runDir, reqPath, respPath); err != nil {
		return "", "", "", err
	}

	cleanup = false
	return runDir, reqPath, respPath, nil
}

func parseResponseFile(path string, onProgress func(ProgressEvent)) (Response, error) {
	file, err := os.Open(path)
	if err != nil {
		return Response{}, fmt.Errorf("read plugin response file: %w", err)
	}
	defer func() { _ = file.Close() }()

	return ParseEvents(file, onProgress)
}

// ParseEvents decodes an NDJSON stream of plugin events into a Response.
func ParseEvents(r io.Reader, onProgress func(ProgressEvent)) (Response, error) {
	var resp Response
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 4<<20)
	lineNum := 0
	for scanner.Scan() {
		lineNum++
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var event Event
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			return resp, fmt.Errorf("decode plugin event line %d: %w", lineNum, err)
		}
		resp.Events = append(resp.Events, event)
		switch event.Type {
		case EventProgress:
			progress := ProgressEvent{
				Item:    event.Item,
				Message: event.Message,
				Percent: event.Percent,
			}
			resp.Progress = append(resp.Progress, progress)
			if onProgress != nil {
				onProgress(progress)
			}
		case EventResult:
			resp.Results = append(resp.Results, Result{
				Item:    event.Item,
				Status:  event.Status,
				Version: event.Version,
				Changes: event.Changes,
				Data:    event.Data,
				Error:   event.Error,
			})
		}
	}
	if err := scanner.Err(); err != nil {
		return resp, fmt.Errorf("scan plugin events: %w", err)
	}
	return resp, nil
}

// ErrNoPluginResults marks a RunBinary error where the plugin process failed
// before reporting any result. Results in the response are then synthesized
// by the SDK, so a caller can retry the items another way instead of treating
// them as failed by the plugin.
var ErrNoPluginResults = errors.New("plugin reported no results")

type noPluginResultsError struct{ err error }

func (e *noPluginResultsError) Error() string { return e.err.Error() }

func (e *noPluginResultsError) Unwrap() []error {
	return []error{ErrNoPluginResults, e.err}
}

func synthesizeMissingFailures(resp *Response, req Request, runErr error, stderrTail string) {
	seen := make(map[string]bool, len(resp.Results))
	for _, res := range resp.Results {
		seen[res.Item] = true
	}

	msg := runErr.Error()
	if stderrTail != "" {
		msg = fmt.Sprintf("%s: %s", msg, stderrTail)
	}

	if len(req.Items) == 0 {
		if len(resp.Results) == 0 {
			resp.Results = append(resp.Results, Result{
				Item:   "",
				Status: StatusFailed,
				Error:  msg,
			})
		}
		return
	}

	for _, raw := range req.Items {
		id := requestItemID(raw)
		shown := ShownOperand(id)
		if !seen[shown] && !seen[id] {
			resp.Results = append(resp.Results, Result{
				Item:   shown,
				Status: StatusFailed,
				Error:  msg,
			})
			seen[shown] = true
		}
	}
}
