// Package sdktest provides isolated fakes for testing plugin command contracts.
package sdktest

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
)

var recordedEnvKeys = []string{sdk.UnattendedEnv, "NONINTERACTIVE", "DEBIAN_FRONTEND", "HOMEBREW_NO_AUTO_UPDATE", "HOMEBREW_NO_ANALYTICS"}

// TestingT is the test environment used by Recorder.
type TestingT interface {
	Helper()
	Cleanup(func())
	TempDir() string
	Setenv(key, value string)
	Fatalf(format string, args ...any)
}

// Call is one invocation of a fake executable.
type Call struct {
	Args               []string
	ElevationRequested bool
}

// Response describes the result of one exact executable and argv match.
type Response struct {
	ExitCode int
	Stdout   string
	Stderr   string
}

type scriptedResponse struct {
	args     []string
	response Response
}

// Recorder installs fake executables and records their invocations.
type Recorder struct {
	t         TestingT
	binDir    string
	logDir    string
	responses map[string][]scriptedResponse
	fallbacks map[string]Response
	stdin     map[string][][]string
}

// desktopSessionEnv lists variables that identify or connect to a live desktop
// session. Recorder clears them so specs opt in to a fixture session explicitly.
var desktopSessionEnv = []string{
	"XDG_CURRENT_DESKTOP", "XDG_SESSION_DESKTOP", "XDG_SESSION_TYPE", "DESKTOP_SESSION",
	"DBUS_SESSION_BUS_ADDRESS", "DISPLAY", "WAYLAND_DISPLAY",
}

// NewRecorder isolates the process environment and installs fakes for commands.
// A fake sudo executable is always installed to record elevation requests.
func NewRecorder(t TestingT, commands ...string) *Recorder {
	t.Helper()

	root := t.TempDir()
	recorder := &Recorder{
		t:         t,
		binDir:    filepath.Join(root, "bin"),
		logDir:    filepath.Join(root, "logs"),
		responses: make(map[string][]scriptedResponse),
		fallbacks: make(map[string]Response),
		stdin:     make(map[string][][]string),
	}

	home := filepath.Join(root, "home")
	tmpDir := filepath.Join(root, "tmp")
	roaming := filepath.Join(home, "AppData", "Roaming")
	local := filepath.Join(home, "AppData", "Local")
	xdg := map[string]string{
		"XDG_CONFIG_HOME": filepath.Join(home, ".config"),
		"XDG_DATA_HOME":   filepath.Join(home, ".local", "share"),
		"XDG_STATE_HOME":  filepath.Join(home, ".local", "state"),
		"XDG_CACHE_HOME":  filepath.Join(home, ".cache"),
		"XDG_RUNTIME_DIR": filepath.Join(root, "run"),
		"TMPDIR":          tmpDir,
		"TEMP":            tmpDir,
		"TMP":             tmpDir,
	}
	dirs := slices.AppendSeq([]string{recorder.binDir, recorder.logDir, home, roaming, local}, maps.Values(xdg))
	for _, dir := range dirs {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatalf("create recorder directory: %v", err)
		}
	}

	// Runs before the TempDir cleanup, which does not retry.
	t.Cleanup(recorder.removeFakes)

	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("APPDATA", roaming)
	t.Setenv("LOCALAPPDATA", local)
	for key, dir := range xdg {
		t.Setenv(key, dir)
	}
	// These win over HOME and XDG, so an inherited one would reach a real folder.
	for _, key := range []string{"DEVEX_CONFIG_DIR", "DEVEX_DATA_DIR", "DEVEX_STATE_DIR", "DEVEX_CACHE_DIR"} {
		t.Setenv(key, "")
	}
	// No live desktop or session bus: desktop plugins see only what a spec sets.
	for _, key := range desktopSessionEnv {
		t.Setenv(key, "")
	}
	t.Setenv("PATH", recorder.binDir)
	t.Setenv(sdk.UnattendedEnv, "")
	t.Setenv("CI", "")
	// Recorded execution variables start empty so a spec sees only what plugin code sets.
	t.Setenv("HOMEBREW_NO_AUTO_UPDATE", "")
	t.Setenv("HOMEBREW_NO_ANALYTICS", "")
	t.Setenv("NONINTERACTIVE", "")
	t.Setenv("DEBIAN_FRONTEND", "")
	t.Setenv("USER", "devex-test-user")
	t.Setenv("LOGNAME", "devex-test-user")
	t.Setenv("DEVEX_SDKTEST_LOG_DIR", recorder.logDir)
	t.Setenv("DEVEX_SDKTEST_ELEVATED", "0")

	for _, command := range commands {
		recorder.install(command)
	}

	recorder.installSudo()
	recorder.installExecutionBoundary()

	return recorder
}

// Script configures a response for an exact executable and argv match.
// Unmatched invocations succeed without output.
func (r *Recorder) Script(command string, args []string, response Response) {
	r.t.Helper()

	if _, ok := r.responses[command]; !ok {
		r.t.Fatalf("script unknown fake executable %q", command)
	}
	if response.ExitCode < 0 || response.ExitCode > 255 {
		r.t.Fatalf("invalid exit code %d for %q", response.ExitCode, command)
	}

	for i := range r.responses[command] {
		if equalArgs(r.responses[command][i].args, args) {
			r.responses[command][i].response = response
			r.writeCommand(command)
			return
		}
	}

	r.responses[command] = append(r.responses[command], scriptedResponse{
		args:     append([]string(nil), args...),
		response: response,
	})
	r.writeCommand(command)
}

// Fallback configures the response for invocations of command that match no
// Script entry, for argv that embeds nondeterministic paths. Without a fallback,
// unmatched invocations succeed without output. The fake sudo has no fallback.
func (r *Recorder) Fallback(command string, response Response) {
	r.t.Helper()

	if _, ok := r.responses[command]; !ok || command == "sudo" {
		r.t.Fatalf("fallback for unknown fake executable %q", command)
	}
	if response.ExitCode < 0 || response.ExitCode > 255 {
		r.t.Fatalf("invalid exit code %d for %q", response.ExitCode, command)
	}
	r.fallbacks[command] = response
	r.writeCommand(command)
}

// CaptureStdin opts one exact executable and argv into recording its standard
// input. Only opted-in invocations read stdin, and they read it to end of file,
// so supply finite input (such as a strings.Reader or a fixture file); input
// from a pipe that is never closed blocks the fake. Other invocations never
// read stdin. Payloads are text: a NUL byte ends the recorded payload early.
func (r *Recorder) CaptureStdin(command string, args []string) {
	r.t.Helper()

	if _, ok := r.responses[command]; !ok || command == "sudo" {
		r.t.Fatalf("capture stdin for unknown fake executable %q", command)
	}
	for _, captured := range r.stdin[command] {
		if equalArgs(captured, args) {
			r.t.Fatalf("stdin for %q %q captured twice", command, args)
		}
	}
	r.stdin[command] = append(r.stdin[command], append([]string(nil), args...))
	r.writeCommand(command)
}

// Stdin returns, in invocation order, the standard input of each invocation of
// command with exactly args. The argv must have been opted in with CaptureStdin.
func (r *Recorder) Stdin(command string, args []string) []string {
	r.t.Helper()

	for i, captured := range r.stdin[command] {
		if !equalArgs(captured, args) {
			continue
		}
		data, err := os.ReadFile(r.stdinLog(command, i))
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			r.t.Fatalf("read stdin for %q: %v", command, err)
		}
		payloads := strings.Split(string(data), "\x00")
		return payloads[:len(payloads)-1]
	}
	r.t.Fatalf("stdin for %q %q was not captured", command, args)
	return nil
}

// stdinLog is the file holding NUL-terminated stdin payloads for the index-th
// CaptureStdin registration of command.
func (r *Recorder) stdinLog(command string, index int) string {
	return filepath.Join(r.logDir, fmt.Sprintf("%s.stdin.%d", command, index))
}

// Calls returns invocations in execution order for this executable only.
func (r *Recorder) Calls(command string) []Call {
	r.t.Helper()

	data, err := os.ReadFile(filepath.Join(r.logDir, command))
	if err != nil {
		r.t.Fatalf("read calls for %q: %v", command, err)
	}
	if len(data) == 0 {
		return nil
	}

	fields := bytes.Split(data, []byte{0})
	if len(fields[len(fields)-1]) != 0 {
		r.t.Fatalf("invalid call log for %q", command)
	}
	fields = fields[:len(fields)-1]
	if len(fields) == 0 {
		r.t.Fatalf("missing elevation marker for %q", command)
	}

	var calls []Call
	for len(fields) > 0 {
		if len(fields) < 2 {
			r.t.Fatalf("incomplete call record for %q", command)
		}
		var argCount int
		if _, scanErr := fmt.Sscanf(string(fields[1]), "%d", &argCount); scanErr != nil || argCount < 0 || len(fields) < argCount+2 {
			r.t.Fatalf("invalid argument count for %q", command)
		}

		call := Call{
			Args:               make([]string, argCount),
			ElevationRequested: string(fields[0]) == "1",
		}
		for i, field := range fields[2 : argCount+2] {
			call.Args[i] = string(field)
		}
		calls = append(calls, call)
		fields = fields[argCount+2:]
	}
	return calls
}

// CancelAfter returns a context that is cancelled once command has been called
// the given number of times, as when the user presses Ctrl-C during a series of
// native commands. The last of these calls may be killed while it runs, and no
// command starts after it.
func (r *Recorder) CancelAfter(command string, calls int) context.Context {
	r.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	r.t.Cleanup(cancel)
	return &cancelAfter{Context: ctx, cancel: cancel, log: filepath.Join(r.logDir, command), calls: calls}
}

// RunCancelled runs a request that is cancelled during the second call of
// command, so after one that worked. It returns what the handler wrote to stdout
// and its error.
func (r *Recorder) RunCancelled(handler sdk.RequestHandler, req sdk.Request, command string) (output string, err error) {
	r.t.Helper()
	ctx := r.CancelAfter(command, 2)
	output = CaptureStdout(r.t, func() { _, err = handler.ExecuteRequest(ctx, req, nil) })
	return output, err
}

// cancelAfter looks at the call log whenever it is asked for its state.
type cancelAfter struct {
	context.Context
	cancel context.CancelFunc
	log    string
	calls  int
}

func (c *cancelAfter) Done() <-chan struct{} {
	c.update()
	return c.Context.Done()
}

func (c *cancelAfter) Err() error {
	c.update()
	return c.Context.Err()
}

func (c *cancelAfter) update() {
	if data, err := os.ReadFile(c.log); err == nil && loggedCalls(data) >= c.calls {
		c.cancel()
	}
}

// loggedCalls counts the calls in a log that a command may still be writing to.
// A call is an elevation marker, the number of arguments and the arguments.
func loggedCalls(data []byte) int {
	fields := bytes.Split(data, []byte{0})
	fields = fields[:len(fields)-1]
	calls := 0
	for len(fields) >= 2 {
		args, err := strconv.Atoi(string(fields[1]))
		if err != nil || len(fields) < args+2 {
			break
		}
		fields = fields[args+2:]
		calls++
	}
	return calls
}

// Reset removes all recorded invocations while retaining scripted responses.
func (r *Recorder) Reset() {
	r.t.Helper()

	for command := range r.responses {
		for _, key := range recordedEnvKeys {
			if err := os.Remove(filepath.Join(r.logDir, command+".env."+key)); err != nil && !os.IsNotExist(err) {
				r.t.Fatalf("reset environment for %q: %v", command, err)
			}
		}
		if err := os.WriteFile(filepath.Join(r.logDir, command), nil, 0o600); err != nil {
			r.t.Fatalf("reset calls for %q: %v", command, err)
		}
		for i := range r.stdin[command] {
			if err := os.Remove(r.stdinLog(command, i)); err != nil && !os.IsNotExist(err) {
				r.t.Fatalf("reset stdin for %q: %v", command, err)
			}
		}
	}
}

func (r *Recorder) install(command string) {
	r.t.Helper()

	if command == "" || command == "." || command == ".." || command == "sudo" || filepath.Base(command) != command {
		r.t.Fatalf("invalid fake executable name %q", command)
	}
	if _, exists := r.responses[command]; exists {
		r.t.Fatalf("fake executable %q installed twice", command)
	}

	r.responses[command] = nil
	if err := os.WriteFile(filepath.Join(r.logDir, command), nil, 0o600); err != nil {
		r.t.Fatalf("create call log for %q: %v", command, err)
	}
	r.writeCommand(command)
}

func (r *Recorder) installSudo() {
	r.responses["sudo"] = nil
	if err := os.WriteFile(filepath.Join(r.logDir, "sudo"), nil, 0o600); err != nil {
		r.t.Fatalf("create sudo call log: %v", err)
	}

	r.writeCommand("sudo")
}

// Install process-global hooks alongside the environment; cleanup restores both.
func (r *Recorder) installExecutionBoundary() {
	originalCommand := sdk.NewCommandContext
	originalResolver := sdk.NewPrivilegeResolver
	originalAdapter := sdk.DefaultPrivilegeAdapter
	r.t.Cleanup(func() {
		sdk.NewCommandContext = originalCommand
		sdk.NewPrivilegeResolver = originalResolver
		sdk.DefaultPrivilegeAdapter = originalAdapter
	})
	sdk.NewCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		for command := range r.responses {
			fake := r.fakePath(command)
			bare := filepath.Join(r.binDir, command)
			if name == command || name == fake || name == bare {
				return exec.CommandContext(ctx, fake, args...)
			}
		}
		// Construct no process for an unregistered name, even if it is absolute.
		return &exec.Cmd{Args: append([]string{name}, args...), Err: fmt.Errorf("sdktest: executable %q is not a registered fake", name)}
	}
	sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
		account := func() (*user.User, error) {
			return &user.User{Username: "devex-test-user", Uid: "1000", Gid: "1000", HomeDir: os.Getenv("HOME")}, nil
		}
		return sdk.PrivilegeResolver{
			Elevated:    false,
			CurrentUser: account,
			LookupUser: func(name string) (*user.User, error) {
				if name != "devex-test-user" {
					return nil, fmt.Errorf("sdktest: account %q is not registered", name)
				}
				return account()
			},
			Getenv: os.Getenv,
		}
	}
	// An explicit lookup lets the fake sudo run on Windows too.
	sdk.DefaultPrivilegeAdapter = sdk.UnixSudoAdapter{LookPath: exec.LookPath}
}

// UnderSudo makes the spec run as root behind sudo, started by the user alice.
// Both accounts get an empty temporary home, and HOME is root's. The adapter
// stands in for sudo: it receives every command that runs as alice. Set
// SUDO_USER to "" for plain root. Call it after NewRecorder, which sets a home
// and an adapter of its own.
func UnderSudo(t TestingT, adapter sdk.PrivilegeAdapter) (rootHome, userHome string) {
	t.Helper()
	rootHome, userHome = t.TempDir(), t.TempDir()
	testhost.SetHome(t, rootHome)
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("SUDO_USER", "alice")
	accounts := map[string]*user.User{
		"root":  {Username: "root", Uid: "0", Gid: "0", HomeDir: rootHome},
		"alice": {Username: "alice", Uid: "1000", Gid: "1000", HomeDir: userHome},
	}
	lookup := func(name string) (*user.User, error) {
		if account, ok := accounts[name]; ok {
			return account, nil
		}
		return nil, user.UnknownUserError(name)
	}
	originalResolver, originalAdapter := sdk.NewPrivilegeResolver, sdk.DefaultPrivilegeAdapter
	t.Cleanup(func() {
		sdk.NewPrivilegeResolver, sdk.DefaultPrivilegeAdapter = originalResolver, originalAdapter
	})
	sdk.DefaultPrivilegeAdapter = adapter
	sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
		return sdk.PrivilegeResolver{
			Elevated:    true,
			CurrentUser: func() (*user.User, error) { return lookup("root") },
			LookupUser:  lookup,
			Getenv:      os.Getenv,
		}
	}
	return rootHome, userHome
}

// equalArgs reports whether two argv slices have the same elements in order.
func equalArgs(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}

// ProvideStdin replaces the test process's stdin with input until cleanup, for
// operations that read an interactive confirmation.
func ProvideStdin(t TestingT, input string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "stdin")
	if err := os.WriteFile(path, []byte(input), 0o600); err != nil {
		t.Fatalf("write stdin fixture: %v", err)
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatalf("open stdin fixture: %v", err)
	}
	original := os.Stdin
	os.Stdin = file
	t.Cleanup(func() { os.Stdin = original; _ = file.Close() })
}

// CaptureStdout runs fn with the process's stdout redirected and returns what it
// wrote. Like the other helpers it changes process-global state; do not use it
// concurrently.
func CaptureStdout(t TestingT, fn func()) string {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatalf("create stdout pipe: %v", err)
	}
	output := make(chan []byte, 1)
	go func() {
		data, _ := io.ReadAll(reader)
		_ = reader.Close()
		output <- data
	}()
	original := os.Stdout
	os.Stdout = writer
	func() {
		defer func() { os.Stdout = original; _ = writer.Close() }()
		fn()
	}()
	return string(<-output)
}

// CloseStdin replaces the test process's stdin with the null device until cleanup.
func CloseStdin(t TestingT) {
	t.Helper()
	input, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatalf("open null stdin: %v", err)
	}
	original := os.Stdin
	os.Stdin = input
	t.Cleanup(func() { os.Stdin = original; _ = input.Close() })
}

// Environment returns each invocation's value of a recorded execution variable.
// Recorder captures the keys in recordedEnvKeys.
func (r *Recorder) Environment(command, key string) []string {
	r.t.Helper()
	if !slices.Contains(recordedEnvKeys, key) {
		r.t.Fatalf("unrecorded environment key %q", key)
	}
	data, err := os.ReadFile(filepath.Join(r.logDir, command+".env."+key))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		r.t.Fatalf("read environment: %v", err)
	}
	values := strings.Split(string(data), "\x00")
	return values[:len(values)-1]
}

// CommandNames returns the advertised command names in declaration order, for
// comparing a plugin's advertised operations with its covered contracts.
func CommandNames(info sdk.PluginInfo) []string {
	names := make([]string, 0, len(info.Commands))
	for _, command := range info.Commands {
		names = append(names, command.Name)
	}
	return names
}
