package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

func (p *NixflakePlugin) installedSet(ctx context.Context, req sdk.Request) (map[string]bool, error) {
	var output, diagnostic bytes.Buffer
	err := p.runWithIO(ctx, req, sdk.OperationIO{Stdout: &output, Stderr: &diagnostic}, "profile", "list", "--json")
	if unsupportedProfileJSON(err, diagnostic.String()) {
		return p.plainInstalledSet(ctx, req)
	}
	_, _ = io.Copy(os.Stderr, &diagnostic)
	if err != nil {
		return nil, err
	}
	installed := make(map[string]bool)
	var profile struct {
		Version  int             `json:"version"`
		Elements json.RawMessage `json:"elements"`
	}
	if err := json.Unmarshal(output.Bytes(), &profile); err != nil {
		return nil, fmt.Errorf("read profile: %w", err)
	}
	var elements []profileElement
	switch profile.Version {
	case 1, 2:
		if err := json.Unmarshal(profile.Elements, &elements); err != nil {
			return nil, err
		}
		if elements == nil {
			return nil, fmt.Errorf("invalid indexed profile")
		}
	case 3:
		var named map[string]profileElement
		if err := json.Unmarshal(profile.Elements, &named); err != nil {
			return nil, err
		}
		if named == nil {
			return nil, fmt.Errorf("invalid named profile")
		}
		for name, e := range named {
			installed[name] = true
			elements = append(elements, e)
		}
	default:
		return nil, fmt.Errorf("unsupported Nix profile version %d", profile.Version)
	}
	markInstalledAttrPaths(installed, elements)
	return installed, nil
}

// plainInstalledSet answers from the plain-text `nix profile list` of
// Nix releases (2.8) that predate `--json`; the same listing drives removal.
func (p *NixflakePlugin) plainInstalledSet(ctx context.Context, req sdk.Request) (map[string]bool, error) {
	var output bytes.Buffer
	if err := p.runWithIO(ctx, req, sdk.OperationIO{Stdout: &output, Stderr: os.Stderr}, "profile", "list"); err != nil {
		return nil, err
	}
	elements, err := plainProfileElements(output.String())
	if err != nil {
		return nil, err
	}
	installed := make(map[string]bool)
	markInstalledAttrPaths(installed, elements)
	return installed, nil
}

// handleIsInstalled distinguishes a successful empty query from native failures.
func (p *NixflakePlugin) handleIsInstalled(ctx context.Context, cc *sdk.CommandContext, items []NixflakeItem, _ NixflakeSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if _, err := collectNixflakePackages(items); err != nil {
		return nil, err
	}
	installed, err := p.installedSet(ctx, cc.Request)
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

func markInstalledAttrPaths(installed map[string]bool, elements []profileElement) {
	for _, e := range elements {
		if e.AttrPath != "" {
			installed[e.AttrPath] = true
			parts := strings.Split(e.AttrPath, ".")
			installed[parts[len(parts)-1]] = true
		}
	}
}
