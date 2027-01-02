package main

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// handleRepositoryStatus reports problems with where one package comes from.
// Both settings and the item can select a package kind and declare taps.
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
	if err := p.ensureBrew(); err != nil {
		return nil, err
	}
	declared := settings.Taps
	if tap := items[0].Tap; tap != nil {
		declared = append(slices.Clone(declared), *tap)
	}
	issues, err := p.repositoryStatus(ctx, selector, name, declared)
	return sdk.QueryResult(name, issues, err)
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

// unavailable matches Homebrew's answer for a package that no tap has.
var unavailable = regexp.MustCompile(`(?m)^Error: (?:No available formula|No available formula or cask) with the name |: No Cask with this name exists\.`)

func (p *BrewPlugin) repositoryStatus(ctx context.Context, selector, packageName string, declared []BrewTap) ([]string, error) {
	args := selectionArgs("info", selector, []string{"--json=v2", packageName})
	output, stderr, err := sdk.RunQuery(ctx, p.brew, args...)
	if err != nil {
		if sdk.ExitStatus(err) == 1 && unavailable.MatchString(stderr) {
			return []string{fmt.Sprintf("Package %s is not in an installed tap", packageName)}, nil
		}
		return nil, err
	}
	var info brewInfo
	if err := json.Unmarshal([]byte(output), &info); err != nil {
		return nil, fmt.Errorf("brew info %s: %w", packageName, err)
	}
	var taps []string
	for _, formula := range info.Formulae {
		taps = append(taps, formula.Tap)
	}
	for _, cask := range info.Casks {
		taps = append(taps, cask.Tap)
	}
	if len(taps) == 0 {
		return nil, fmt.Errorf("brew info %s: no formula or cask in the output", packageName)
	}
	for _, tap := range taps {
		source := normalizeTapName(tap)
		switch source {
		case "", "homebrew/core", "homebrew/cask":
			continue
		}
		if !slices.ContainsFunc(declared, func(t BrewTap) bool { return normalizeTapName(t.Name) == source }) {
			return []string{fmt.Sprintf("Package %s installed from third-party tap", packageName)}, nil
		}
	}
	return nil, nil
}
