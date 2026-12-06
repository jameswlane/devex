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

func (p *EmergePlugin) queryInstalled(ctx context.Context, packages []string) (map[string]bool, error) {
	native, err := exec.LookPath("portageq")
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
	installed := make(map[string]bool, len(packages))
	for _, pkg := range packages {
		output.Reset()
		query := []string{"match", "/", pkg}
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
		installed[pkg] = strings.TrimSpace(output.String()) != ""
	}
	return installed, nil
}

// handleIsInstalled distinguishes a successful empty query from native failures.
func (p *EmergePlugin) handleIsInstalled(ctx context.Context, _ *sdk.CommandContext, items []EmergeItem, _ EmergeSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	packages, err := collectEmergePackages(items)
	if err != nil {
		return nil, err
	}
	installed, err := p.queryInstalled(ctx, packages)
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
