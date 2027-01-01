// Command oldwinget simulates a plugin that considers the installer alone sufficient.
package main

import (
	"context"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

func main() {
	user := &sdk.OperationPrivilege{Scope: sdk.ScopeUser}
	query := user
	if sdk.NewPrivilegeResolver().Elevated {
		query = &sdk.OperationPrivilege{Scope: sdk.ScopeSystem}
	}
	info := sdk.PluginInfo{Name: "package-manager-winget", Version: "1.0.0", Provides: []string{"winget"}, Commands: []sdk.PluginCommand{
		{Name: sdk.CommandInstall, Privilege: user, ScopePrivileges: map[string]*sdk.OperationPrivilege{"system": {Scope: sdk.ScopeSystem}}},
		{Name: sdk.CommandIsInstalled, Privilege: query},
	}}
	p := sdk.NewProvider[sdk.PackagesItem, struct{}](info)
	p.Handle(sdk.CommandIsInstalled, func(_ context.Context, _ *sdk.CommandContext, items []sdk.PackagesItem, _ struct{}) ([]sdk.Result, error) {
		return []sdk.Result{{Item: items[0].ID, Status: sdk.StatusInstalled}}, nil
	})
	p.HandleDescribe(func(_ context.Context, _ *sdk.CommandContext, command string, _ []sdk.PackagesItem, _ struct{}) (sdk.Description, error) {
		return sdk.Description{SchemaVersion: sdk.DescriptionSchemaVersion, Plugin: info.Name, Command: command, Actions: []sdk.PlannedAction{{Kind: sdk.ActionPackage, Scope: sdk.ScopeSystem, Target: "BuildTools", Detail: "winget install BuildTools"}}}, nil
	})
	sdk.Serve(p)
}
