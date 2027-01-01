package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

const (
	// exitNotFound is ZYPPER_EXIT_INF_CAP_NOT_FOUND, which search and info
	// return when nothing matches.
	exitNotFound = 104
	// exitReposSkipped is ZYPPER_EXIT_INF_REPOS_SKIPPED: zypper could not read a
	// repository and answered from the others.
	exitReposSkipped = 106
)

func (p *ZypperPlugin) isResolvableInstalled(ctx context.Context, privilege sdk.OperationPrivilege, kind, name string) (bool, error) {
	var stderr bytes.Buffer
	err := sdk.RunOperation(ctx, sdk.ExecutionRequest{
		Privilege: privilege,
		Name:      "zypper",
		Args:      isInstalledArgs(kind, name),
	}, sdk.OperationIO{Stdout: io.Discard, Stderr: &stderr})
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if err == nil {
		return true, nil
	}
	var auth *sdk.AuthorizationError
	if !errors.As(err, &auth) && sdk.ExitStatus(err) == exitNotFound {
		return false, nil
	}
	if diagnostic := strings.TrimSpace(stderr.String()); diagnostic != "" {
		return false, fmt.Errorf("zypper query failed for %s %q: %s: %w", kind, name, diagnostic, err)
	}
	return false, fmt.Errorf("zypper query failed for %s %q: %w", kind, name, err)
}

// handleIsInstalled checks each package or pattern with an exact,
// installed-only search of the local system, in which zypper also compares a
// version relation such as git>=2.40 with the installed version. It reads no
// repository metadata, so it runs as the invoking user and needs no network
// access. Zypper exits 104 when nothing matches; any other failure is a failed
// query, not absence.
func (p *ZypperPlugin) handleIsInstalled(ctx context.Context, cc *sdk.CommandContext, items []ZypperItem, settings ZypperSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sel, err := parseSelection(items, settings)
	if err != nil {
		return nil, err
	}
	if !p.IsAvailable() {
		return nil, fmt.Errorf("zypper is not available on this system; this plugin requires openSUSE or SUSE Linux")
	}
	privilege := sdk.PluginOperationPrivilege(p.Info(), cc.Request)
	if privilege == nil {
		privilege = &sdk.OperationPrivilege{Scope: sdk.ScopeUser}
	}

	cache := make(map[string]bool, len(sel.names))
	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		allPresent := true
		for _, name := range item.effectivePackages() {
			present, checked := cache[name]
			if !checked {
				var queryErr error
				present, queryErr = p.isResolvableInstalled(ctx, *privilege, sel.kind, name)
				if queryErr != nil {
					return results, queryErr
				}
				cache[name] = present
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

func isInstalledArgs(kind, name string) []string {
	return []string{"--non-interactive", "--quiet", "--no-refresh", "--disable-repositories",
		"search", "--installed-only", "--match-exact", "--type", kind, "--", name}
}
