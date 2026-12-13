package main

import (
	"bytes"
	"context"
	"io"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// switchToInvokingUser reports whether a --user command must run as the account
// behind sudo. Under sudo this process is root, so flatpak --user would use
// root's installation instead of the invoking user's. Plain root, with no
// SUDO_USER, keeps its own user installation.
func switchToInvokingUser() bool {
	resolver := sdk.NewPrivilegeResolver()
	if !resolver.Elevated || resolver.Getenv == nil {
		return false
	}
	invoking := resolver.Getenv("SUDO_USER")
	return invoking != "" && invoking != "root"
}

// userPrivilege runs an operation as the invoking user.
var userPrivilege = sdk.OperationPrivilege{Scope: sdk.ScopeUser}

// execScopedFlatpak runs a flatpak command against the system installation,
// elevated, or else against the invoking user's installation.
func execScopedFlatpak(ctx context.Context, system bool, args ...string) error {
	if system || !switchToInvokingUser() {
		return sdk.ExecCommandWithContext(ctx, system, "flatpak", args...)
	}
	return sdk.ExecOperationWithContext(ctx, userPrivilege, "flatpak", args...)
}

// scopedFlatpakOutput returns a flatpak command's stdout. Reads need no
// elevation, so system reads run as this process; user reads run as the
// invoking user.
func scopedFlatpakOutput(ctx context.Context, system bool, args ...string) (string, error) {
	if system || !switchToInvokingUser() {
		return sdk.ExecCommandOutputWithContext(ctx, "flatpak", args...)
	}
	var stdout bytes.Buffer
	err := sdk.RunOperation(ctx, sdk.ExecutionRequest{
		Privilege: userPrivilege,
		Name:      "flatpak",
		Args:      args,
	}, sdk.OperationIO{Stdout: &stdout, Stderr: io.Discard})
	return stdout.String(), err
}
