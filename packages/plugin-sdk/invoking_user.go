package sdk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// invokingUserEnvFile names the file RunAsInvokingUser hands the environment
// over in. sudo drops most variables, and assignments on its command line would
// show tokens and proxy passwords to every account on the machine.
const invokingUserEnvFile = "DEVEX_INVOKING_USER_ENV_FILE"

// accountVariables describe the account a process runs as. sudo sets them for
// the invoking user, so root's values are not passed on. RunBinary passes PATH.
var accountVariables = []string{"HOME", "USER", "LOGNAME", "MAIL", "SHELL", "PATH", "PWD", "OLDPWD", invokingUserEnvFile}

// InvokingUser returns the account that ran sudo, or nil when the process keeps
// its own account: without root, as plain root, and when root ran sudo.
func InvokingUser() (*UserIdentity, error) {
	resolver := NewPrivilegeResolver()
	if !resolver.Elevated || resolver.Getenv == nil || resolver.Getenv("SUDO_USER") == "" {
		return nil, nil
	}
	identity, err := resolver.ResolveUser(nil)
	if err != nil {
		return nil, err
	}
	if identity.UID == "0" {
		return nil, nil
	}
	return identity, nil
}

// UseOwnHome sets HOME to root's home for work that stays root under sudo.
// sudo can keep the invoking user's HOME, as it does on macOS, and root would
// then leave files of its own in that user's home.
func UseOwnHome() error {
	resolver := NewPrivilegeResolver()
	if !resolver.Elevated || resolver.Getenv == nil || resolver.Getenv("SUDO_USER") == "" {
		return nil
	}
	account, err := resolver.CurrentUser()
	if err != nil {
		return fmt.Errorf("find root's home: %w", err)
	}
	return os.Setenv("HOME", account.HomeDir)
}

// CheckHomePath returns the deepest existing ancestor of dir (possibly dir
// itself) and whether dir is in the account's home. Check both spellings:
// on Silverblue /home is a link to /var/home.
func (u *UserIdentity) CheckHomePath(dir string) (ancestor string, inHome bool) {
	switch {
	case dir == "":
		return "", false
	case dir == "~":
		dir = u.HomeDir
	case strings.HasPrefix(dir, "~/"), strings.HasPrefix(dir, `~\`):
		dir = filepath.Join(u.HomeDir, dir[2:])
	}
	ancestor, err := filepath.Abs(dir)
	if err != nil {
		return "", false
	}
	inHome = insideHome(u.HomeDir, ancestor)
	for {
		_, err = os.Stat(ancestor)
		if err == nil {
			break
		}
		parent := filepath.Dir(ancestor)
		if parent == ancestor || !errors.Is(err, os.ErrNotExist) {
			return "", inHome
		}
		ancestor = parent
	}
	if inHome {
		return ancestor, true
	}
	home, err := filepath.EvalSymlinks(u.HomeDir)
	if err != nil {
		return ancestor, false
	}
	resolved, err := filepath.EvalSymlinks(ancestor)
	return ancestor, err == nil && insideHome(home, resolved)
}

// RunAsInvokingUser runs req in a second copy of this plugin as the account that
// ran sudo, so that everything the plugin reads and writes is in that account's
// home and belongs to it. A plugin whose work is all in the user's home calls it
// first in ExecuteRequest, and handles req itself when handled is false:
//
//   - there is no such account, which includes the second copy
//   - the request has scope "system"
//   - the request is a dry run, which RunBinary never runs as another account,
//     or only asks about the plugin. HOME then names the invoking user's home,
//     so a dry run looks at the same files.
func RunAsInvokingUser(ctx context.Context, req Request, emitter *EventEmitter) (results []Result, handled bool, err error) {
	// Only the second copy gets the file, and it never runs as root.
	if !NewPrivilegeResolver().Elevated {
		if err := loadInvokingUserEnv(); err != nil {
			return nil, true, err
		}
	}
	if req.Options.Scope == string(ScopeSystem) {
		return nil, false, nil
	}
	user, err := InvokingUser()
	if err != nil {
		return nil, true, err
	}
	if user == nil {
		return nil, false, nil
	}
	if req.Command == CommandDescribe {
		// Describing changes nothing, but the shell and the paths it reports are
		// the user's.
		req.Options.DryRun = false
	}
	if req.Options.DryRun || req.Command == CommandSchema || req.Command == CommandItemFromOperand {
		return nil, false, os.Setenv("HOME", user.HomeDir)
	}

	exe, err := os.Executable()
	if err != nil {
		return nil, true, fmt.Errorf("locate plugin executable: %w", err)
	}
	privilege := &OperationPrivilege{Scope: ScopeUser}
	envFile, err := writeInvokingUserEnv(user, privilege)
	if err != nil {
		return nil, true, err
	}
	defer func() { _ = os.RemoveAll(filepath.Dir(envFile)) }()

	resp, err := RunBinary(ctx, exe, req, privilege, PluginRunOptions{
		IO:  OperationIO{Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr},
		Dir: InvokingUserDir(ctx),
		Env: []string{invokingUserEnvFile + "=" + envFile},
		OnProgress: func(progress ProgressEvent) {
			if emitter == nil {
				return
			}
			// The second copy already printed the message.
			_ = emitter.Emit(Event{Type: EventProgress, Item: progress.Item, Message: progress.Message, Percent: progress.Percent})
		},
	})
	if err != nil && req.Command == CommandDescribe && ExitStatus(err) == DescribeUnsupportedExitCode {
		return nil, true, ErrDescribeUnsupported
	}
	return resp.Results, true, err
}

// InvokingUserDir is the directory to run commands in as the account that ran
// sudo: the working directory, or / when that account cannot enter it, as with
// root's home after sudo -i.
func InvokingUserDir(ctx context.Context) string {
	dir, err := os.Getwd()
	if err != nil {
		return "/"
	}
	probe := ExecutionRequest{Privilege: OperationPrivilege{Scope: ScopeUser}, Name: "true", Dir: dir}
	if err := RunOperation(ctx, probe, OperationIO{}); err != nil {
		return "/"
	}
	return dir
}

// writeInvokingUserEnv saves this process's environment in a file that only the
// invoking user can read, in a directory of its own.
func writeInvokingUserEnv(user *UserIdentity, privilege *OperationPrivilege) (path string, err error) {
	getenv := EnvForHome(user.HomeDir)
	env := map[string]string{}
	for _, entry := range os.Environ() {
		name, value, _ := strings.Cut(entry, "=")
		if name == "" || slices.Contains(accountVariables, name) || strings.HasPrefix(name, "SUDO_") {
			continue
		}
		if value != "" && getenv(name) == "" {
			continue // an XDG folder in root's home
		}
		env[name] = value
	}
	data, err := json.Marshal(env)
	if err != nil {
		return "", fmt.Errorf("save the environment for %s: %w", user.Username, err)
	}
	dir, err := os.MkdirTemp("", "devex-env-*")
	if err != nil {
		return "", fmt.Errorf("save the environment for %s: %w", user.Username, err)
	}
	path = filepath.Join(dir, "env.json")
	// The directory goes last: once it is the user's, they can replace the file.
	if err := errors.Join(os.WriteFile(path, data, 0o600), chownTransportFiles(privilege, path, dir)); err != nil {
		_ = os.RemoveAll(dir)
		return "", fmt.Errorf("save the environment for %s: %w", user.Username, err)
	}
	return path, nil
}

// loadInvokingUserEnv applies the environment writeInvokingUserEnv saved, in the
// second copy of the plugin.
func loadInvokingUserEnv() error {
	path := os.Getenv(invokingUserEnvFile)
	if path == "" {
		return nil
	}
	if err := os.Unsetenv(invokingUserEnvFile); err != nil {
		return err
	}
	dir, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return fmt.Errorf("read the environment sudo was run with: %w", err)
	}
	defer func() { _ = dir.Close() }()
	data, err := dir.ReadFile(filepath.Base(path))
	if err != nil {
		return fmt.Errorf("read the environment sudo was run with: %w", err)
	}
	var env map[string]string
	if err := json.Unmarshal(data, &env); err != nil {
		return fmt.Errorf("read the environment sudo was run with: %w", err)
	}
	// sudoers can keep an XDG folder in root's home that the file leaves out.
	for _, name := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME"} {
		if err := os.Unsetenv(name); err != nil {
			return err
		}
	}
	for name, value := range env {
		if err := os.Setenv(name, value); err != nil {
			return fmt.Errorf("restore %s: %w", name, err)
		}
	}
	return nil
}
