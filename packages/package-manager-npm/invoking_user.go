package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// useUserNPM reports whether npm acts for the user behind sudo. It stays root
// only for a prefix that this user cannot write to, and root then uses that prefix.
func useUserNPM(ctx context.Context, user *sdk.UserIdentity, req sdk.Request) bool {
	if ctx.Err() != nil {
		return false
	}
	var settings NPMSettings
	_ = json.Unmarshal(req.Settings, &settings) // the provider reports bad input
	dir, ownPrefix := strings.TrimSpace(settings.GlobalDir), ""
	if dir == "" {
		if userHasMiseNPM(ctx, user) {
			return true
		}
		if _, err := exec.LookPath("npm"); err != nil {
			return false // the provider reports the missing npm
		}
		prefix, err := userNPMPrefix(ctx)
		if err != nil {
			return true // root would use another prefix; the user's npm reports what is wrong
		}
		dir, ownPrefix = prefix, prefix
	}
	ancestor, inHome := user.CheckHomePath(dir)
	if inHome {
		return true
	}
	if _, err := exec.LookPath("npm"); err != nil {
		return userHasMiseNPM(ctx, user) // root has no npm to use
	}
	if ancestor != "" && sdk.RunOperation(ctx, sdk.ExecutionRequest{
		Privilege: sdk.OperationPrivilege{Scope: sdk.ScopeUser},
		Name:      "test",
		Args:      []string{"-w", ancestor},
		Dir:       "/",
	}, sdk.OperationIO{}) == nil {
		return true
	}
	if ownPrefix != "" {
		_ = os.Setenv("npm_config_prefix", ownPrefix) // root's npm has a prefix of its own
	}
	return false
}

// userNPMPrefix asks npm, as the user, where it installs global packages.
func userNPMPrefix(ctx context.Context) (string, error) {
	if ctx.Err() != nil {
		return "", ctx.Err()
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
	return strings.TrimSpace(prefix.String()), err
}
