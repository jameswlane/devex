package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// exitNotFound is ENOENT, which xbps-query returns when no package matches.
const exitNotFound = 2

func (p *XbpsPlugin) listInstalledSet(ctx context.Context, requested []string) (map[string]bool, error) {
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
		installed[name] = true // a request can name one version, such as git-2.40_1
		if i := strings.LastIndex(name, "-"); i >= 0 {
			installed[name[:i]] = true
		}
	}
	// A version relation such as git>=2.40 needs xbps to compare versions.
	for _, pkg := range requested {
		end := strings.IndexAny(pkg, "<>")
		if end < 0 || !installed[pkg[:end]] {
			continue
		}
		err := sdk.RunOperation(ctx, sdk.ExecutionRequest{
			Privilege: sdk.OperationPrivilege{Scope: sdk.ScopeUser},
			Name:      native,
			Args:      []string{"--property", "pkgver", pkg},
			Dir:       dir,
		}, sdk.OperationIO{Stdout: io.Discard, Stderr: os.Stderr})
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil && sdk.ExitStatus(err) != exitNotFound {
			return nil, err
		}
		installed[pkg] = err == nil
	}
	return installed, nil
}

// handleIsInstalled distinguishes a successful empty query from native failures.
func (p *XbpsPlugin) handleIsInstalled(ctx context.Context, _ *sdk.CommandContext, items []XbpsItem, _ XbpsSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	packages, err := collectXbpsPackages(items)
	if err != nil {
		return nil, err
	}
	installed, err := p.listInstalledSet(ctx, packages)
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
