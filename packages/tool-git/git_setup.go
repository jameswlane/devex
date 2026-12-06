package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

func stringFromMap(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	if v, ok := m[key].(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}

func boolFromMap(m map[string]any, key string) bool {
	if m == nil {
		return false
	}
	if v, ok := m[key].(bool); ok {
		return v
	}
	return false
}

func (p *GitPlugin) resolveSetupIdentity(items []GitItem, settings GitSettings) (fullName, email string) {
	for _, candidate := range []string{
		settings.GitFullName,
		settings.Name,
		stringFromMap(settings.Parameters, "git_full_name"),
		stringFromMap(settings.Config, "name"),
	} {
		if strings.TrimSpace(candidate) != "" {
			fullName = strings.TrimSpace(candidate)
			break
		}
	}
	for _, candidate := range []string{
		settings.GitEmail,
		settings.Email,
		stringFromMap(settings.Parameters, "git_email"),
		stringFromMap(settings.Config, "email"),
	} {
		if strings.TrimSpace(candidate) != "" {
			email = strings.TrimSpace(candidate)
			break
		}
	}
	if len(items) > 0 {
		if fullName == "" && strings.TrimSpace(items[0].Name) != "" {
			fullName = strings.TrimSpace(items[0].Name)
		}
		if email == "" && strings.TrimSpace(items[0].Email) != "" {
			email = strings.TrimSpace(items[0].Email)
		}
	}
	return fullName, email
}

// handleSetup configures Git user identity and optional recommended defaults via protocol v2.
func (p *GitPlugin) handleSetup(ctx context.Context, cc *sdk.CommandContext, items []GitItem, settings GitSettings) ([]sdk.Result, error) {
	if err := p.ensureGitAvailable(); err != nil {
		return nil, err
	}

	fullName, email := p.resolveSetupIdentity(items, settings)
	if err := p.validateValues(fullName, email); err != nil {
		return nil, err
	}
	if fullName == "" || email == "" {
		return nil, fmt.Errorf("git configuration requires both name and email")
	}

	applyDefaults := settings.Defaults ||
		boolFromMap(settings.Config, "defaults") ||
		boolFromMap(settings.Parameters, "defaults")

	if cc.Options.DryRun {
		changes := []sdk.Change{
			{Kind: "git-config", Action: "set", Name: "user.name"},
			{Kind: "git-config", Action: "set", Name: "user.email"},
		}
		if applyDefaults {
			changes = append(changes, sdk.Change{Kind: "git-config", Action: "set", Name: "defaults"})
		}
		return []sdk.Result{{
			Item:    "git",
			Status:  sdk.StatusPlanned,
			Changes: changes,
		}}, nil
	}

	cc.Progress("git", "Configuring Git...", 10)
	cc.Progress("git", "Setting user configuration...", 30)

	if err := p.SetUserConfig(ctx, fullName, email); err != nil {
		return nil, fmt.Errorf("failed to set user config: %w", err)
	}

	changes := []sdk.Change{
		{Kind: "git-config", Action: "set", Name: "user.name"},
		{Kind: "git-config", Action: "set", Name: "user.email"},
	}

	if applyDefaults {
		cc.Progress("git", "Applying sensible defaults...", 60)
		if err := p.SetSensibleDefaults(ctx); err != nil {
			return nil, fmt.Errorf("failed to set defaults: %w", err)
		}
		changes = append(changes, sdk.Change{Kind: "git-config", Action: "set", Name: "defaults"})
	}

	cc.Progress("git", "Git configured successfully", 100)

	payload, _ := json.Marshal(map[string]any{
		"user_name":  fullName,
		"user_email": email,
		"configured": true,
	})

	return []sdk.Result{{
		Item:    "git",
		Status:  sdk.StatusInstalled,
		Changes: changes,
		Data:    payload,
	}}, nil
}
