package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

func useUserNPM(ctx context.Context, user *sdk.UserIdentity, req sdk.Request) bool {
	if ctx.Err() != nil {
		return false
	}
	var settings NPMSettings
	_ = json.Unmarshal(req.Settings, &settings) // the provider reports bad input
	dir := strings.TrimSpace(settings.GlobalDir)
	if dir == "" {
		return userHasMiseNPM(ctx, user) || userHasHomePrefix(ctx, user)
	}
	ancestor, inHome := user.CheckHomePath(dir)
	if inHome || !userHasMiseNPM(ctx, user) {
		return inHome
	}
	// Only root's npm can install into a protected system prefix.
	if _, err := exec.LookPath("npm"); err != nil {
		return true
	}
	return ancestor != "" && sdk.RunOperation(ctx, sdk.ExecutionRequest{
		Privilege: sdk.OperationPrivilege{Scope: sdk.ScopeUser},
		Name:      "test",
		Args:      []string{"-w", ancestor},
		Dir:       "/",
	}, sdk.OperationIO{}) == nil
}

func userHasHomePrefix(ctx context.Context, user *sdk.UserIdentity) bool {
	if ctx.Err() != nil {
		return false
	}
	// sudo shows these assignments on its command line. Pass only paths.
	env := []string{"PATH=" + os.Getenv("PATH")}
	for _, key := range []string{"npm_config_prefix", "npm_config_userconfig", "npm_config_globalconfig"} {
		for _, name := range []string{key, strings.ToUpper(key)} {
			if value, ok := os.LookupEnv(name); ok {
				env = append(env, name+"="+value)
			}
		}
	}
	var prefix strings.Builder
	err := sdk.RunOperation(ctx, sdk.ExecutionRequest{
		Privilege: sdk.OperationPrivilege{Scope: sdk.ScopeUser},
		Name:      "npm",
		Args:      []string{"prefix", "-g"},
		Dir:       sdk.InvokingUserDir(ctx),
		Env:       env,
	}, sdk.OperationIO{Stdout: &prefix})
	if err != nil {
		return false
	}
	_, inHome := user.CheckHomePath(strings.TrimSpace(prefix.String()))
	return inHome
}
