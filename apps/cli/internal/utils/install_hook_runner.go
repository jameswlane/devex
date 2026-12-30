package utils

import (
	"context"
	"fmt"
	"time"

	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// InstallHookRunOptions configures caller-specific behavior for RunInstallHooks.
type InstallHookRunOptions struct {
	Policy        InstallHookPolicy
	ShellTimeout  time.Duration
	OnCancel      func()
	OnShell       func(script string)
	OnShellOutput func(output string)
	OnShellError  func(err error, output string) error
	OnCopy        func(source, destination string)
	OnCopyError   func(source, destination string, err error) error
	OnSleep       func(seconds int)
}

// RunInstallHooks executes each install hook in order: context check, privilege
// validation, declarative shell actions, shell execution, user file copy, and
// context-aware sleep.
func RunInstallHooks(ctx context.Context, commands []types.InstallCommand, opts InstallHookRunOptions) error {
	if len(commands) == 0 {
		return nil
	}

	var invokingUser sdk.UserIdentity
	var hasUser bool

	for _, cmd := range commands {
		if err := ctx.Err(); err != nil {
			if opts.OnCancel != nil {
				opts.OnCancel()
			}
			return err
		}
		if _, err := InstallHookPrivilege(cmd); err != nil {
			return err
		}
		if err := ApplyShellActions(ctx, opts.Policy.AppName, cmd); err != nil {
			return err
		}
		if cmd.Shell != "" {
			if opts.OnShell != nil {
				opts.OnShell(cmd.Shell)
			}
			hookCtx := ctx
			var cancel context.CancelFunc
			if opts.ShellTimeout > 0 {
				hookCtx, cancel = context.WithTimeout(ctx, opts.ShellTimeout)
			}
			output, err := ExecInstallHookWithContext(hookCtx, cmd, opts.Policy)
			if cancel != nil {
				cancel()
			}
			if output != "" && opts.OnShellOutput != nil {
				opts.OnShellOutput(output)
			}
			if err != nil {
				if opts.OnShellError != nil {
					return opts.OnShellError(err, output)
				}
				return err
			}
		}
		if cmd.Copy != nil {
			if !hasUser {
				plan, err := sdk.NewPrivilegeResolver().Plan(sdk.ExecutionRequest{
					Privilege: sdk.OperationPrivilege{Scope: sdk.ScopeUser},
					Name:      "install-hooks",
				})
				if err != nil {
					return err
				}
				invokingUser = *plan.IntendedUser
				hasUser = true
			}
			source := ExpandUserPlaceholders(cmd.Copy.Source, invokingUser)
			destination := ExpandUserPlaceholders(cmd.Copy.Destination, invokingUser)
			if opts.OnCopy != nil {
				opts.OnCopy(source, destination)
			}
			err := guardHookScope(invokingUser.HomeDir, opts.Policy.AppName, func() error {
				if err := checkCopyDestination(invokingUser.HomeDir, destination); err != nil {
					return err
				}
				return CopyUserFileWithContext(ctx, source, destination)
			})
			if err != nil {
				if opts.OnCopyError != nil {
					return opts.OnCopyError(source, destination, err)
				}
				return fmt.Errorf("failed to copy file from %s to %s: %w", source, destination, err)
			}
		}
		if cmd.Sleep > 0 {
			if opts.OnSleep != nil {
				opts.OnSleep(cmd.Sleep)
			}
			if err := sleepWithContext(ctx, time.Duration(cmd.Sleep)*time.Second); err != nil {
				return err
			}
		}
	}
	return nil
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
