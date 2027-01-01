package main

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"os/exec"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

//go:embed metadata.yaml
var metadata []byte

var version = "dev"

const (
	pluginName = "package-manager-chocolatey"
	search     = "search"
	update     = "update"
)

func main() { sdk.Serve(newPlugin()) }

func currentScope() sdk.OperationScope {
	if sdk.NewPrivilegeResolver().Elevated {
		return sdk.ScopeSystem
	}
	return sdk.ScopeUser
}

func newPlugin() *sdk.Provider[item, settings] {
	info := sdk.PluginInfo{
		Name: pluginName, Version: version, Catalog: sdk.CatalogFromMetadata(metadata),
		Description: "Manage Windows packages with Chocolatey CLI 2 or later",
		Provides:    []string{"chocolatey"}, Roles: []string{"system-packages", "desktop-apps"},
		Schemas: []string{"item", "settings"}, Author: "DevEx Team", Repository: "https://github.com/jameswlane/devex",
		Tags: []string{"package-manager", "chocolatey", "windows"},
	}
	for _, op := range []struct{ name, description string }{
		{sdk.CommandInstall, "Install missing packages"},
		{sdk.CommandEnsureInstalled, "Ensure each package is installed"},
		{sdk.CommandUpgrade, "Upgrade named installed packages"},
		{sdk.CommandUninstall, "Remove named installed packages"},
		{sdk.CommandIsInstalled, "Check local package versions"},
		{sdk.CommandList, "List local packages"},
		{search, "Search one Chocolatey feed"},
		{update, "Unsupported: Chocolatey has no local index"},
	} {
		scope := currentScope()
		flags := map[string]string{}
		if changesPackages(op.name) {
			scope = sdk.ScopeSystem
			flags["scope"] = "system or machine (Run as administrator)"
		}
		if usesFeed(op.name) {
			flags["source"] = "HTTPS feed URL"
		}
		info.Commands = append(info.Commands, sdk.PluginCommand{Name: op.name, Description: op.description, Usage: op.description, Privilege: &sdk.OperationPrivilege{Scope: scope}, Flags: flags})
	}
	p := sdk.NewProvider[item, settings](info)
	for _, cmd := range info.Commands {
		p.Handle(cmd.Name, execute)
	}
	return p.HandleDescribe(describe)
}

func changesPackages(command string) bool {
	switch command {
	case sdk.CommandInstall, sdk.CommandEnsureInstalled, sdk.CommandUpgrade, sdk.CommandUninstall:
		return true
	}
	return false
}

func usesFeed(command string) bool {
	return command == search || (changesPackages(command) && command != sdk.CommandUninstall)
}

func execute(ctx context.Context, cc *sdk.CommandContext, items []item, defaults settings) ([]sdk.Result, error) {
	cmd := cc.Request.Command
	if err := prepare(ctx, cmd, cc.Options.Scope, items, defaults); err != nil {
		return nil, err
	}
	if cc.Options.DryRun && changesPackages(cmd) {
		return preview(cmd, items), nil
	}
	scope := currentScope()
	if changesPackages(cmd) && scope != sdk.ScopeSystem {
		return nil, sdk.NewAuthorizationRequiredError("Chocolatey changes require administrator rights. Open a terminal with Run as administrator and retry", nil)
	}
	if _, err := exec.LookPath("choco"); err != nil {
		return nil, errors.New("choco is missing from PATH. Install Chocolatey CLI 2 or later from https://chocolatey.org/install in an administrator terminal, then open a new terminal")
	}
	if err := checkVersion(ctx, scope); err != nil {
		return nil, err
	}
	if cmd == sdk.CommandList || cmd == search {
		return nil, query(ctx, scope, cmd, items)
	}
	results := make([]sdk.Result, 0, len(items))
	for _, it := range items {
		result, err := apply(ctx, scope, cmd, it)
		if err != nil {
			if ctx.Err() != nil {
				return results, ctx.Err()
			}
			return results, fmt.Errorf("%s: %w", it.ID, err)
		}
		results = append(results, result)
	}
	return results, nil
}
