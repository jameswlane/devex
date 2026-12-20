package main

import (
	"context"
	"errors"
	"fmt"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// handleConfig configures Git user info and explicitly requested defaults via protocol v2.
func (p *GitPlugin) handleConfig(ctx context.Context, cc *sdk.CommandContext, items []GitItem, settings GitSettings) ([]sdk.Result, error) {
	if err := p.ensureGitAvailable(); err != nil {
		return nil, err
	}

	// Validate all incoming settings and item fields before running git.
	if err := p.validateValues(settings.Name, settings.Email); err != nil {
		return nil, err
	}
	for _, item := range items {
		if err := p.validateValues(item.ID, item.Name, item.Email, item.Key, item.Value); err != nil {
			return nil, err
		}
		if err := p.validateValues(item.Packages...); err != nil {
			return nil, err
		}
	}

	fullName, email := p.resolveSetupIdentity(items, settings)

	if cc.Options.DryRun {
		var changes []sdk.Change
		if fullName != "" {
			changes = append(changes, sdk.Change{Kind: "git-config", Action: "set", Name: "user.name"})
		}
		if email != "" {
			changes = append(changes, sdk.Change{Kind: "git-config", Action: "set", Name: "user.email"})
		}
		if settings.Defaults {
			changes = append(changes, sdk.Change{Kind: "git-config", Action: "set", Name: "defaults"})
		}
		return []sdk.Result{{
			Item:    "git",
			Status:  sdk.StatusPlanned,
			Changes: changes,
		}}, nil
	}

	fmt.Println("Configuring Git...")

	hasInput := fullName != "" || email != "" || settings.Defaults || len(items) > 0

	if fullName == "" {
		if currentName := p.GetCurrentConfig("user.name"); currentName != "" {
			fmt.Printf("Current user name: %s\n", currentName)
			fullName = currentName
		} else {
			fmt.Println("No git user name configured")
			if !hasInput {
				fmt.Println("Use: git config --name \"Your Name\" --email \"your@email.com\"")
				return []sdk.Result{{Item: "git", Status: sdk.StatusSkipped}}, nil
			}
		}
	}

	if email == "" {
		if currentEmail := p.GetCurrentConfig("user.email"); currentEmail != "" {
			fmt.Printf("Current user email: %s\n", currentEmail)
			email = currentEmail
		} else {
			fmt.Println("No git user email configured")
			if !hasInput {
				fmt.Println("Use: git config --name \"Your Name\" --email \"your@email.com\"")
				return []sdk.Result{{Item: "git", Status: sdk.StatusSkipped}}, nil
			}
		}
	}

	if err := p.SetUserConfig(ctx, fullName, email); err != nil {
		return nil, err
	}

	var changes []sdk.Change
	if fullName != "" {
		changes = append(changes, sdk.Change{Kind: "git-config", Action: "set", Name: "user.name"})
	}
	if email != "" {
		changes = append(changes, sdk.Change{Kind: "git-config", Action: "set", Name: "user.email"})
	}

	if settings.Defaults {
		if err := p.SetSensibleDefaults(ctx); err != nil {
			return nil, err
		}
		changes = append(changes, sdk.Change{Kind: "git-config", Action: "set", Name: "defaults"})
	}

	fmt.Println("\nGit configuration complete!")
	return []sdk.Result{{
		Item:    "git",
		Status:  sdk.StatusInstalled,
		Changes: changes,
	}}, nil
}

// GetCurrentConfig gets the current value of a git configuration key.
func (p *GitPlugin) GetCurrentConfig(key string) string {
	output, err := sdk.ExecCommandOutputWithTimeoutAndOperation(p.GetTimeout("shell"), "shell", "git", "config", "--global", key)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(output)
}

// SetUserConfig sets the Git username and email.
func (p *GitPlugin) SetUserConfig(ctx context.Context, fullName, email string) error {
	if fullName != "" {
		if err := sdk.ExecCommandWithTimeoutAndOperation(p.GetTimeout("shell"), "shell", false, "git", "config", "--global", "user.name", fullName); err != nil {
			return fmt.Errorf("failed to set git user name: %w", err)
		}
		fmt.Printf("Set git user name: %s\n", fullName)
	}

	if email != "" {
		if err := sdk.ExecCommandWithTimeoutAndOperation(p.GetTimeout("shell"), "shell", false, "git", "config", "--global", "user.email", email); err != nil {
			return fmt.Errorf("failed to set git user email: %w", err)
		}
		fmt.Printf("Set git user email: %s\n", email)
	}

	return nil
}

// SetSensibleDefaults sets recommended Git configuration defaults that are unset.
func (p *GitPlugin) SetSensibleDefaults(ctx context.Context) error {
	configs := map[string]string{
		"init.defaultBranch":  "main",
		"core.editor":         "vim",
		"color.ui":            "auto",
		"pull.rebase":         "false",
		"push.default":        "simple",
		"credential.helper":   "cache --timeout=3600",
		"merge.conflictstyle": "diff3",
		"diff.colorMoved":     "default",
		"fetch.prune":         "true",
	}

	for key, value := range configs {
		if _, err := p.setGlobalConfigIfUnset(ctx, key, value); err != nil {
			fmt.Printf("Warning: failed to set %s: %v\n", key, err)
		}
	}

	return nil
}

func (p *GitPlugin) setGlobalConfigIfUnset(ctx context.Context, key, value string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, p.GetTimeout("shell"))
	defer cancel()

	// --includes: with --global, Git skips [include] sections unless asked, so
	// a value from an included file would otherwise look unset and be shadowed.
	_, err := sdk.ExecCommandOutputWithContext(ctx, "git", "config", "--global", "--includes", "--get", key)
	if err == nil {
		fmt.Printf("Kept %s\n", key)
		return false, nil
	}
	// Only Git's "no value" status means unset. Anything else (several values,
	// an unreadable config) leaves the key alone.
	var exit interface{ ExitCode() int }
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		return false, fmt.Errorf("read %s before setting it: %w", key, err)
	}

	if err := sdk.ExecCommandWithContext(ctx, false, "git", "config", "--global", key, value); err != nil {
		return false, err
	}
	fmt.Printf("Set %s\n", key)
	return true, nil
}
