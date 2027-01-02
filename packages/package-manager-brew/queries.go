package main

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

func (p *BrewPlugin) handleRepositoryStatus(ctx context.Context, _ *sdk.CommandContext, name string, item BrewItem, settings BrewSettings) ([]string, error) {
	selector, err := resolveSelector(item, settings)
	if err != nil {
		return nil, err
	}
	if err := p.ensureBrew(); err != nil {
		return nil, err
	}
	declared := settings.Taps
	if tap := item.Tap; tap != nil {
		declared = append(slices.Clone(declared), *tap)
	}
	return p.repositoryStatus(ctx, selector, name, declared, settings)
}

// brewInfo is the part of `brew info --json=v2` that names a package's tap.
// Homebrew leaves tap null for a package it cannot trace to one.
type brewInfo struct {
	Formulae []struct {
		Tap       string            `json:"tap"`
		Installed []json.RawMessage `json:"installed"`
	} `json:"formulae"`
	Casks []struct {
		Tap       string `json:"tap"`
		Installed string `json:"installed"`
	} `json:"casks"`
}

// unavailable matches Homebrew's answer for a package that no tap has.
var unavailable = regexp.MustCompile(`(?m)^Error: (?:No available formula|No available formula or cask) with the name |: No Cask with this name exists\.`)

func (p *BrewPlugin) repositoryStatus(ctx context.Context, selector, packageName string, declared []BrewTap, settings BrewSettings) ([]string, error) {
	args := selectionArgs("info", selector, []string{"--json=v2", packageName})
	settings.NoAutoUpdate = true
	output, stderr, err := sdk.RunQueryWithEnv(ctx, brewSettingsEnv(settings, false, false), p.brew, args...)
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
	taps := info.installedTaps()
	if len(taps) == 0 {
		return nil, fmt.Errorf("brew info %s: no formula or cask in the output for the installed package", packageName)
	}
	for _, tap := range taps {
		source := normalizeTapName(tap)
		if source == "" {
			return []string{fmt.Sprintf("Package %s is not in an installed tap", packageName)}, nil
		}
		ok, err := p.expectedTap(ctx, settings, source, declared)
		if err != nil {
			return nil, err
		}
		if !ok {
			return []string{fmt.Sprintf("Package %s installed from third-party tap", packageName)}, nil
		}
	}
	return nil, nil
}

// A bare name can describe both a formula and a cask. Only the installed
// kind matters when Homebrew answers with both.
func (info brewInfo) installedTaps() []string {
	single := len(info.Formulae)+len(info.Casks) == 1
	var taps []string
	for _, formula := range info.Formulae {
		if single || len(formula.Installed) > 0 {
			taps = append(taps, formula.Tap)
		}
	}
	for _, cask := range info.Casks {
		if single || cask.Installed != "" {
			taps = append(taps, cask.Tap)
		}
	}
	return taps
}

func (p *BrewPlugin) expectedTap(ctx context.Context, settings BrewSettings, source string, declared []BrewTap) (bool, error) {
	matched := source == "homebrew/core" || source == "homebrew/cask"
	for _, tap := range declared {
		if normalizeTapName(tap.Name) != source {
			continue
		}
		matched = true
		if tap.URL != "" {
			remote, err := p.tapRemote(ctx, settings, source)
			return normalizeTapRemote(remote) == normalizeTapRemote(tap.URL), err
		}
	}
	return matched, nil
}
