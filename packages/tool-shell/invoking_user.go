package main

import (
	"context"
	"fmt"
	"os"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// invokingUser returns the non-root account behind sudo, or nil when running
// unelevated or as plain root without SUDO_USER.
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

// runAsInvokingUser re-executes this plugin as the invoking user so files
// created under sudo are owned by that user. The child is not elevated, so it
// executes in process without recursing.
func runAsInvokingUser(ctx context.Context, user *sdk.UserIdentity, req sdk.Request, emitter *sdk.EventEmitter) ([]sdk.Result, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("locate plugin executable: %w", err)
	}

	var env []string
	getenv := sdk.EnvForHome(user.HomeDir)
	for _, key := range []string{"XDG_DATA_HOME", "DEVEX_DATA_DIR"} {
		if value := getenv(key); value != "" {
			env = append(env, key+"="+value)
		}
	}

	resp, err := sdk.RunBinary(ctx, exe, req, &sdk.OperationPrivilege{Scope: sdk.ScopeUser}, sdk.PluginRunOptions{
		IO:  sdk.OperationIO{Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr},
		Dir: user.HomeDir,
		Env: env,
		OnProgress: func(progress sdk.ProgressEvent) {
			// Emit directly; the child already mirrors progress messages to stderr.
			_ = emitter.Emit(sdk.Event{
				Type:    sdk.EventProgress,
				Item:    progress.Item,
				Message: progress.Message,
				Percent: progress.Percent,
			})
		},
	})
	return resp.Results, err
}

// userHome is the invoking user's home, so a dry run under sudo names the file
// the real run writes.
func userHome() (string, error) {
	user, err := invokingUser()
	if err != nil {
		return "", err
	}
	if user != nil {
		return user.HomeDir, nil
	}
	return os.UserHomeDir()
}
