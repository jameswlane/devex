package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// userPrivilege runs an operation as the invoking user.
var userPrivilege = sdk.OperationPrivilege{Scope: sdk.ScopeUser}

// invokingUser returns the account behind sudo, or nil when the process already
// runs as the right account. Under sudo this process is root, so Git would read
// and write root's global configuration, or leave root owning the user's. Plain
// root, with no SUDO_USER, keeps its own configuration.
func invokingUser() (*sdk.UserIdentity, error) {
	resolver := sdk.NewPrivilegeResolver()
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

// runGit runs a git command on the invoking user's global configuration.
func runGit(ctx context.Context, args ...string) error {
	return execGit(ctx, sdk.OperationIO{Stdout: os.Stdout, Stderr: os.Stderr}, args...)
}

// gitOutput returns the stdout of a git command that reads or changes the
// invoking user's global configuration.
func gitOutput(ctx context.Context, args ...string) (string, error) {
	var stdout bytes.Buffer
	err := execGit(ctx, sdk.OperationIO{Stdout: &stdout, Stderr: io.Discard}, args...)
	return stdout.String(), err
}

func execGit(ctx context.Context, streams sdk.OperationIO, args ...string) error {
	user, err := invokingUser()
	if err != nil {
		return err
	}
	if user == nil {
		cmd := sdk.NewCommandContext(ctx, "git", args...)
		cmd.Stdout, cmd.Stderr = streams.Stdout, streams.Stderr
		err = cmd.Run()
	} else {
		err = sdk.RunOperation(ctx, sdk.ExecutionRequest{
			Privilege: userPrivilege,
			Name:      "git",
			Args:      args,
			// Git fails in a directory the user cannot enter, such as one in /root.
			Dir: "/",
			Env: gitLocationEnv(user.HomeDir),
		}, streams)
	}
	if err != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

// gitLocationEnv keeps the variables that choose the global configuration file,
// which sudo drops when it switches back to the invoking user.
func gitLocationEnv(home string) []string {
	var env []string
	if file, ok := os.LookupEnv("GIT_CONFIG_GLOBAL"); ok {
		env = append(env, "GIT_CONFIG_GLOBAL="+file)
	}
	if dir := sdk.EnvForHome(home)("XDG_CONFIG_HOME"); dir != "" {
		env = append(env, "XDG_CONFIG_HOME="+dir)
	}
	return env
}

// gitExited reports whether git itself exited with status. A sudo refusal also
// exits with 1, which for git config means that a key is unset.
func gitExited(err error, status int) bool {
	var auth *sdk.AuthorizationError
	var exit interface{ ExitCode() int }
	return !errors.As(err, &auth) && errors.As(err, &exit) && exit.ExitCode() == status
}

// runAsInvokingUser re-executes this plugin as the invoking user, for a command
// that creates files itself. The child is not elevated, so it doesn't recurse.
func runAsInvokingUser(ctx context.Context, req sdk.Request) ([]sdk.Result, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("locate plugin executable: %w", err)
	}
	resp, err := sdk.RunBinary(ctx, exe, req, &userPrivilege, sdk.PluginRunOptions{
		IO:  sdk.OperationIO{Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr},
		Dir: "/",
	})
	return resp.Results, err
}
