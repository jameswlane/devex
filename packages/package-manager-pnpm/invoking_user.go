package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

func runPNPMAsUser(ctx context.Context, req sdk.Request, emit *sdk.EventEmitter) ([]sdk.Result, bool, error) {
	if ctx.Err() != nil {
		return nil, false, ctx.Err()
	}
	switch req.Command {
	case sdk.CommandDescribe, sdk.CommandSchema, sdk.CommandItemFromOperand:
		return nil, false, nil
	}
	if req.Options.Scope == string(sdk.ScopeSystem) {
		return nil, false, sdk.UseOwnHome()
	}
	user, err := sdk.InvokingUser()
	if err != nil {
		return nil, false, err
	}
	if user == nil {
		// The second copy loads its environment here.
		return sdk.RunAsInvokingUser(ctx, req, emit)
	}
	var settings PNPMSettings
	_ = json.Unmarshal(req.Settings, &settings) // the provider reports bad input
	dir := strings.TrimSpace(settings.GlobalDir)
	if dir != "" && !req.Options.DryRun && needsRootPNPM(ctx, user, dir) {
		return nil, false, errors.Join(ctx.Err(), sdk.UseOwnHome())
	}
	home, err := rootPNPMHome()
	if err != nil {
		return nil, false, err
	}
	if home != "" {
		if err := os.Unsetenv("PNPM_HOME"); err != nil {
			return nil, false, err
		}
		defer func() { _ = os.Setenv("PNPM_HOME", home) }()
	}
	return sdk.RunAsInvokingUser(ctx, req, emit)
}

// The SDK drops root's XDG folders, but pnpm checks PNPM_HOME first.
func rootPNPMHome() (string, error) {
	home := os.Getenv("PNPM_HOME")
	if !filepath.IsAbs(home) {
		return "", nil
	}
	root, err := sdk.NewPrivilegeResolver().CurrentUser()
	if err != nil {
		return "", err
	}
	account := sdk.UserIdentity{HomeDir: root.HomeDir}
	if _, inRoot := account.CheckHomePath(home); inRoot {
		return home, nil
	}
	return "", nil
}

func needsRootPNPM(ctx context.Context, user *sdk.UserIdentity, dir string) bool {
	parent, inHome := user.CheckHomePath(dir)
	if inHome {
		return false
	}
	if _, err := exec.LookPath("pnpm"); err != nil && !hasExecutable(dir, "pnpm") && !hasExecutable(filepath.Join(dir, "bin"), "pnpm") {
		return false
	}
	probe := sdk.ExecutionRequest{
		Privilege: sdk.OperationPrivilege{Scope: sdk.ScopeUser},
		Name:      "test",
		Args:      []string{"-w", parent},
		Dir:       "/",
	}
	return parent == "" || sdk.RunOperation(ctx, probe, sdk.OperationIO{}) != nil
}
