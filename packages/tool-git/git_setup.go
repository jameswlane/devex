package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/gitsettings"
)

func validateIdentityItems(command string, items []GitItem, settings GitSettings) error {
	if len(items) == 0 {
		return nil
	}
	if len(items) > 1 {
		return fmt.Errorf("%s takes at most one item with name or email; use --name and --email", command)
	}
	item := items[0]
	hasName := strings.TrimSpace(item.Name) != ""
	hasEmail := strings.TrimSpace(item.Email) != ""
	if !hasName && !hasEmail {
		return fmt.Errorf("%s takes no positional arguments; use --name and --email", command)
	}
	if item.ID != "" && item.ID != "git" {
		return fmt.Errorf("%s takes no positional arguments; use --name and --email", command)
	}
	if len(item.Packages) > 0 || item.Alias != "" || item.Command != "" || item.Key != "" || item.Value != "" || item.Installed != "" || item.Unset {
		return fmt.Errorf("%s accepts only name and email on an item; use --name and --email", command)
	}
	if hasName && strings.TrimSpace(settings.Name) != "" && strings.TrimSpace(settings.Name) != strings.TrimSpace(item.Name) {
		return fmt.Errorf("%s received conflicting name values in item and settings", command)
	}
	if hasEmail && strings.TrimSpace(settings.Email) != "" && strings.TrimSpace(settings.Email) != strings.TrimSpace(item.Email) {
		return fmt.Errorf("%s received conflicting email values in item and settings", command)
	}
	return nil
}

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
// configuration supplies defaults, so existing aliases and settings win.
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
	values := make(map[string]string, len(settings.Settings))
	var errs []error
	for _, key := range slices.Sorted(maps.Keys(settings.Settings)) {
		value, err := decodeGitSettingScalar(key, settings.Settings[key])
		if err != nil {
			errs = append(errs, err)
			continue
		}
		values[key] = value
	}
	if err := gitsettings.Check(values); err != nil {
		errs = append(errs, err)
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	for _, key := range slices.Sorted(maps.Keys(values)) {
		pairs = append(pairs, aliasPair{name: key, command: values[key]})
	}
	return pairs, nil
}

func decodeGitSettingScalar(key string, raw json.RawMessage) (string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", fmt.Errorf("settings.%s cannot be null", key)
	}
	switch trimmed[0] {
	case '{':
		return "", fmt.Errorf("settings.%s must be a single value; write nested settings as one key, such as \"pull.rebase: true\"", key)
	case '[':
		return "", fmt.Errorf("settings.%s must be a single value, not a list", key)
	case '"':
		var value string
		if err := json.Unmarshal(trimmed, &value); err != nil {
			return "", fmt.Errorf("settings.%s must be a valid string", key)
		}
		return value, nil
	case 't', 'f':
		if bytes.Equal(trimmed, []byte("true")) || bytes.Equal(trimmed, []byte("false")) {
			return string(trimmed), nil
		}
	default:
		if trimmed[0] == '-' || (trimmed[0] >= '0' && trimmed[0] <= '9') {
			dec := json.NewDecoder(bytes.NewReader(trimmed))
			dec.UseNumber()
			var num json.Number
			if err := dec.Decode(&num); err == nil {
				if err := dec.Decode(&struct{}{}); err == io.EOF {
					return num.String(), nil
				}
			}
		}
	}
	return "", fmt.Errorf("settings.%s must be a single value", key)
}

func (p *GitPlugin) handleSetup(ctx context.Context, cc *sdk.CommandContext, items []GitItem, settings GitSettings) ([]sdk.Result, error) {
	if err := validateIdentityItems(cc.Request.Command, items, settings); err != nil {
		return nil, err
	}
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
			report.record(identityChange{Kind: "git-config", Description: "Global Git " + pair.name, Key: pair.name, Unset: true, Installed: pair.command}, "set")
		}
		add(pair.name)
	}
	if settings.Defaults {
		if !cc.Options.DryRun {
			if err := p.SetSensibleDefaults(ctx); err != nil {
				// The aliases and settings set above still need their undo records.
				result.Status = sdk.StatusFailed
				result.Error = err.Error()
				result.Data, _ = json.Marshal(report)
				return []sdk.Result{result}, nil //nolint:nilerr // the result carries the error
			}
		}
		add("defaults")
	}
	if !cc.Options.DryRun {
		cc.Progress("git", "Git configured successfully", 100)
	}
	result.Data, _ = json.Marshal(report)
	return []sdk.Result{result}, nil
}
