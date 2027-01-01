package main

import (
	"context"
	"fmt"
	"runtime"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// On Windows list --scope filters inventory. It does not change the
// machine, so both the plugin and winget can run with the current token.
func queryPrivilege(req request) sdk.OperationScope {
	if runtime.GOOS != "windows" {
		return req.privilege()
	}
	if sdk.NewPrivilegeResolver().Elevated {
		return sdk.ScopeSystem
	}
	return sdk.ScopeUser
}

func (p *WingetPlugin) isPackageInstalled(ctx context.Context, req request, id string) (bool, error) {
	argv := append([]string{"list", "--id", id, "--exact"}, req.scopeArgs()...)
	argv = append(argv, sourceAgreement...)
	err := p.run(ctx, queryPrivilege(req), argv...)
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if err == nil {
		return true, nil
	}
	if code, ok := hresult(err); ok && code == hrNoApplicationsFound {
		return false, nil
	}
	return false, fmt.Errorf("failed to check installation status of winget package %s: %w", id, err)
}

// handleIsInstalled queries each identifier separately: winget list --id
// --exact exits with NO_APPLICATIONS_FOUND for a package that is absent.
func (p *WingetPlugin) handleIsInstalled(ctx context.Context, cc *sdk.CommandContext, items []WingetItem, settings WingetSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	req, err := parseRequest(cc, items, settings)
	if err != nil {
		return nil, err
	}
	if !p.IsAvailable() && !hasStudio(items) {
		return nil, fmt.Errorf("%s", errMissingWinget)
	}

	cache := make(map[string]bool, len(req.ids))
	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		if item.VisualStudio != nil {
			state, err := item.inspectStudio(ctx)
			if err != nil {
				return results, err
			}
			result := sdk.Result{Item: item.itemID(), Status: sdk.StatusNotInstalled}
			if state.installed() {
				result.Status = sdk.StatusInstalled
				if state.current.Restart {
					restartNotice(result.Item)
					result.Data = []byte(`{"restart_required":true}`)
				}
			}
			results = append(results, result)
			continue
		}
		allPresent := true
		for _, id := range item.effectivePackages() {
			present, checked := cache[id]
			if !checked {
				var queryErr error
				present, queryErr = p.isPackageInstalled(ctx, req, id)
				if queryErr != nil {
					return results, queryErr
				}
				cache[id] = present
			}
			if !present {
				allPresent = false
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
