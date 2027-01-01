package utils

import (
	"bytes"
	"context"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// ExecOperationWithContext shares the SDK's identity and authorization decisions.
func ExecOperationWithContext(ctx context.Context, privilege sdk.OperationPrivilege, name string, args ...string) (string, error) {
	request := sdk.ExecutionRequest{Privilege: privilege, Name: name, Args: args}
	if _, ok := sdk.DefaultPrivilegeAdapter.(sdk.CommandPrivilegeAdapter); !ok {
		var output bytes.Buffer
		err := sdk.RunOperation(ctx, request, sdk.OperationIO{Stdout: &output, Stderr: &output})
		return output.String(), err
	}
	cmd, err := sdk.PrepareOperation(ctx, request)
	if err != nil {
		return "", err
	}
	return CommandExec.RunCommand(ctx, cmd.Path, cmd.Args[1:]...)
}
