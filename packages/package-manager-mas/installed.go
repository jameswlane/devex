package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

func (p *MasPlugin) isAppInstalled(ctx context.Context, id string) (bool, error) {
	// One query per ID: mas exits 1 for the whole call when any ID is
	// absent, so a batched query cannot say which ones are missing.
	var stderr bytes.Buffer
	err := p.runWithIO(ctx, sdk.NewRequest(sdk.CommandIsInstalled), os.Stdout, io.MultiWriter(os.Stderr, &stderr), "list", id)
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if err == nil {
		return true, nil
	}
	if masAppAbsent(id, err, stderr.String()) {
		return false, nil
	}
	return false, fmt.Errorf("failed to check installation status of App Store app %s: %w", id, err)
}

func (p *MasPlugin) handleIsInstalled(ctx context.Context, _ *sdk.CommandContext, items []MasItem, _ MasSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if _, err := collectAppIDs(items); err != nil {
		return nil, err
	}
	if !p.IsAvailable() {
		return nil, fmt.Errorf("%s", errMissingMas)
	}

	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		allPresent := true
		for _, id := range item.effectivePackages() {
			present, err := p.isAppInstalled(ctx, id)
			if err != nil {
				return results, err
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

// masAppAbsent recognizes mas's answer for an app ID with no installed app:
// exit status 1 and "No installed apps with ADAM ID <id>" on stderr.
func masAppAbsent(id string, err error, stderr string) bool {
	var exitErr *exec.ExitError
	return errors.As(err, &exitErr) && exitErr.ExitCode() == 1 && strings.Contains(stderr, "No installed apps with ADAM ID "+id)
}

func isAuthorization(err error) bool {
	var auth *sdk.AuthorizationError
	return errors.As(err, &auth)
}
