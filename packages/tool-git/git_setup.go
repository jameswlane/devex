package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

func (p *GitPlugin) resolveSetupIdentity(items []GitItem, settings GitSettings) (string, string) {
	name, email := strings.TrimSpace(settings.Name), strings.TrimSpace(settings.Email)
	if len(items) > 0 {
		if name == "" {
			name = strings.TrimSpace(items[0].Name)
		}
		if email == "" {
			email = strings.TrimSpace(items[0].Email)
		}
	}
	return name, email
}

var aliasKey = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9-]*$`)

// Validate the entire block before writing even the first setting. The shared
// configuration supplies defaults, so existing aliases and pull policy win.
func (p *GitPlugin) setupSettings(settings GitSettings) ([]aliasPair, error) {
	var pairs []aliasPair
	for _, name := range slices.Sorted(maps.Keys(settings.Aliases)) {
		command := settings.Aliases[name]
		if !aliasKey.MatchString(name) || strings.TrimSpace(command) == "" || strings.HasPrefix(strings.TrimSpace(command), "!") || strings.ContainsAny(command, "\r\n\x00") {
			return nil, fmt.Errorf("invalid Git alias %q", name)
		}
		if err := p.validateValues(command); err != nil {
			return nil, err
		}
		pairs = append(pairs, aliasPair{name: "alias." + name, command: command})
	}
	pull := settings.Settings.Pull
	if pull.Rebase != nil {
		pairs = append(pairs, aliasPair{name: "pull.rebase", command: strconv.FormatBool(*pull.Rebase)})
	}
	if pull.FastForward != nil {
		pairs = append(pairs, aliasPair{name: "pull.ff", command: strconv.FormatBool(*pull.FastForward)})
	}
	return pairs, nil
}

func (p *GitPlugin) handleSetup(ctx context.Context, cc *sdk.CommandContext, items []GitItem, settings GitSettings) ([]sdk.Result, error) {
	if err := p.ensureGitAvailable(); err != nil {
		return nil, err
	}
	name, email := p.resolveSetupIdentity(items, settings)
	if err := p.validateValues(name, email); err != nil {
		return nil, err
	}
	pairs, err := p.setupSettings(settings)
	if err != nil {
		return nil, err
	}
	result := sdk.Result{Item: "git", Status: sdk.StatusInstalled}
	report := newGitConfigReport()
	if cc.Options.DryRun {
		result.Status = sdk.StatusPlanned
	} else {
		cc.Progress("git", "Configuring Git...", 10)
		if err := p.SetUserConfig(ctx, name, email); err != nil {
			return nil, fmt.Errorf("failed to set user config: %w", err)
		}
	}
	add := func(key string) {
		result.Changes = append(result.Changes, sdk.Change{Kind: "git-config", Action: "set", Name: key})
	}
	if name != "" {
		add("user.name")
	}
	if email != "" {
		add("user.email")
	}
	for _, pair := range pairs {
		if !cc.Options.DryRun {
			changed, err := p.setGlobalConfigIfUnset(ctx, pair.name, pair.command)
			if err != nil {
				err = fmt.Errorf("configure %s: %w", pair.name, err)
				result.Status = sdk.StatusFailed
				result.Error = err.Error()
				result.Data, _ = json.Marshal(report)
				return []sdk.Result{result}, err
			}
			if !changed {
				continue
			}
			report.record(identityChange{Kind: "git-config", Description: "Global Git " + pair.name, Key: pair.name, Unset: true}, "set")
		}
		add(pair.name)
	}
	if settings.Defaults {
		if !cc.Options.DryRun {
			if err := p.SetSensibleDefaults(ctx); err != nil {
				return nil, fmt.Errorf("failed to set defaults: %w", err)
			}
		}
		add("defaults")
	}
	var data any = report
	if !cc.Options.DryRun {
		cc.Progress("git", "Git configured successfully", 100)
		// Preserve the original result fields for standalone setup callers.
		if len(pairs) == 0 || name != "" || email != "" || settings.Defaults {
			data = map[string]any{
				"user_name": name, "user_email": email, "configured": true,
				"changes": report.Changes, "undo": report.Undo,
			}
		}
	}
	result.Data, _ = json.Marshal(data)
	return []sdk.Result{result}, nil
}
