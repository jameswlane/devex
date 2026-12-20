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

// listInstalledSnaps runs `snap list` without sudo and returns the set of installed snap names.
func (p *SnapPlugin) listInstalledSnaps(ctx context.Context) (map[string]string, error) {
	native, err := exec.LookPath("snap")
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
	var output bytes.Buffer
	err = sdk.RunOperation(ctx, sdk.ExecutionRequest{
		Privilege: sdk.OperationPrivilege{Scope: sdk.ScopeUser},
		Name:      native,
		Args:      []string{"list"},
		Dir:       dir,
	}, sdk.OperationIO{Stdout: &output, Stderr: os.Stderr})
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, err
	}
	installed := make(map[string]string)
	for _, line := range strings.Split(output.String(), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		if fields[0] != "Name" {
			installed[fields[0]] = fields[1]
		}
	}
	return installed, nil
}

// handleIsInstalled reports per-item installed or not_installed status with exit 0,
// while propagating native snap failures.
func (p *SnapPlugin) handleIsInstalled(ctx context.Context, _ *sdk.CommandContext, items []SnapItem, settings SnapSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	resolved, err := resolveSnapItems(items, settings)
	if err != nil {
		return nil, err
	}
	installed, err := p.listInstalledSnaps(ctx)
	if err != nil {
		return nil, err
	}
	results := make([]sdk.Result, 0, len(resolved))
	for _, item := range resolved {
		allInstalled := true
		for _, pkg := range item.packages {
			if installed[pkg] == "" {
				allInstalled = false
				break
			}
		}
		status := sdk.StatusInstalled
		if !allInstalled {
			status = sdk.StatusNotInstalled
		}
		var version string
		if len(item.packages) == 1 {
			version = installed[item.packages[0]]
		}
		results = append(results, sdk.Result{
			Item: item.id, Version: version,
			Status: status,
		})
	}
	return results, nil
}
