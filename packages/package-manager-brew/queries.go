package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// handleRepositoryStatus reports problems with where one package comes from.
// It is not an sdk package query, because those do not receive the item, whose
// cask or formula field decides which of two same-named packages is meant.
func (p *BrewPlugin) handleRepositoryStatus(ctx context.Context, _ *sdk.CommandContext, items []BrewItem, settings BrewSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) != 1 {
		return nil, fmt.Errorf("%s requires one package", sdk.CommandRepositoryStatus)
	}
	name := items[0].ID
	if name == "" || strings.HasPrefix(name, "-") || strings.ContainsAny(name, "\x00\r\n") {
		return nil, fmt.Errorf("invalid package name %q", name)
	}
	selector, err := resolveSelector(items[0], settings)
	if err != nil {
		return nil, err
	}
	issues := repositoryStatus(ctx, selector, name)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	data, err := json.Marshal(issues)
	if err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: name, Status: sdk.StatusPlanned, Data: data}}, nil
}

// brewInfo is the part of `brew info --json=v2` that names a package's tap.
// Homebrew leaves tap null for a package it cannot trace to one.
type brewInfo struct {
	Formulae []struct {
		Tap string `json:"tap"`
	} `json:"formulae"`
	Casks []struct {
		Tap string `json:"tap"`
	} `json:"casks"`
}

func repositoryStatus(ctx context.Context, selector, packageName string) []string {
	failed := []string{fmt.Sprintf("Failed to check Homebrew repository status for %s", packageName)}

	output, err := sdk.NewCommandContext(ctx, "brew", selectionArgs("info", selector, []string{"--json=v2", packageName})...).Output()
	if err != nil {
		return failed
	}
	var info brewInfo
	if err := json.Unmarshal(output, &info); err != nil {
		return failed
	}
	var taps []string
	for _, formula := range info.Formulae {
		taps = append(taps, formula.Tap)
	}
	for _, cask := range info.Casks {
		taps = append(taps, cask.Tap)
	}
	if len(taps) == 0 {
		return failed
	}
	for _, tap := range taps {
		switch normalizeTapName(tap) {
		case "", "homebrew/core", "homebrew/cask":
		default:
			return []string{fmt.Sprintf("Package %s installed from third-party tap", packageName)}
		}
	}
	return []string{}
}
