package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// userPrivilege runs an operation as the invoking user.
var userPrivilege = sdk.OperationPrivilege{Scope: sdk.ScopeUser}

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
	user, err := sdk.InvokingUser()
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
