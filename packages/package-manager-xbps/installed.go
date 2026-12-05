package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

func (p *XbpsPlugin) listInstalledSet(ctx context.Context) (map[string]bool, error) {
	native, err := exec.LookPath("xbps-query")
	if err != nil {
		return nil, err
	}
	native, err = filepath.Abs(native)
	if err != nil {
		return nil, err
	}
	dir, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	query := []string{"--list-pkgs"}
	var output bytes.Buffer
	err = sdk.RunOperation(ctx, sdk.ExecutionRequest{
		Privilege: sdk.OperationPrivilege{Scope: sdk.ScopeUser},
		Name:      native,
		Args:      query,
		Dir:       dir,
	}, sdk.OperationIO{Stdout: &output, Stderr: os.Stderr})
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, err
	}
	installed := make(map[string]bool)
	for _, line := range strings.Split(output.String(), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[0] != "ii" {
			continue
		}
		name := fields[1]
		if i := strings.LastIndex(name, "-"); i >= 0 {
			installed[name[:i]] = true
		}
	}
	return installed, nil
}

// handleIsInstalled distinguishes a successful empty query from native failures.
func (p *XbpsPlugin) handleIsInstalled(ctx context.Context, _ *sdk.CommandContext, items []XbpsItem, _ XbpsSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if _, err := collectXbpsPackages(items); err != nil {
		return nil, err
	}
	installed, err := p.listInstalledSet(ctx)
	if err != nil {
		return nil, err
	}
	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		allPresent := true
		for _, pkg := range item.effectivePackages() {
			if !installed[pkg] {
				allPresent = false
				break
			}
		}
		status := sdk.StatusInstalled
		if !allPresent {
			status = sdk.StatusNotInstalled
		}
		results = append(results, sdk.Result{
			Item:   item.itemID(),
			Status: status,
		})
	}
	return results, nil
}
