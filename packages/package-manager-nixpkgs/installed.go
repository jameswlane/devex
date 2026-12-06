package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var derivationVersion = regexp.MustCompile(`-[^a-zA-Z].*$`)

func (p *NixpkgsPlugin) installedSet(ctx context.Context) (map[string]bool, error) {
	native, err := exec.LookPath("nix-env")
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
	query := []string{"--query", "--installed", "--json"}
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
	var entries map[string]struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(output.Bytes(), &entries); err != nil {
		return nil, fmt.Errorf("read installed packages: %w", err)
	}
	if entries == nil {
		return nil, fmt.Errorf("invalid installed packages JSON")
	}
	for _, entry := range entries {
		if entry.Name == "" {
			return nil, fmt.Errorf("installed package has no name")
		}
		installed[entry.Name] = true
		installed[derivationVersion.ReplaceAllString(entry.Name, "")] = true
	}
	return installed, nil
}

// handleIsInstalled distinguishes a successful empty query from native failures.
func (p *NixpkgsPlugin) handleIsInstalled(ctx context.Context, _ *sdk.CommandContext, items []NixpkgsItem, _ NixpkgsSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if _, err := collectNixpkgsPackages(items); err != nil {
		return nil, err
	}
	installed, err := p.installedSet(ctx)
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
