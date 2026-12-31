package main

import (
	"context"
	"fmt"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// handleStatus displays the current Git configuration and version information via protocol v2.
func (p *GitPlugin) handleStatus(ctx context.Context, _ *sdk.CommandContext, items []GitItem, _ GitSettings) ([]sdk.Result, error) {
	if len(items) > 0 {
		return nil, fmt.Errorf("status takes no arguments")
	}
	if err := p.ensureGitAvailable(); err != nil {
		return nil, err
	}
	fmt.Println("Git Configuration Status:")

	// Show Git version
	if err := p.ShowGitVersion(ctx); err != nil {
		return nil, err
	}

	// Show user configuration
	p.ShowUserConfig(ctx)

	// Show key configuration settings
	p.ShowKeyConfigs(ctx)

	// Show installed aliases count
	p.ShowAliasesCount(ctx)

	return []sdk.Result{{Item: "git", Status: sdk.StatusInstalled}}, nil
}

// ShowGitVersion displays the installed Git version
func (p *GitPlugin) ShowGitVersion(ctx context.Context) error {
	output, err := sdk.ExecCommandOutputWithContext(ctx, "git", "--version")
	if err != nil {
		return fmt.Errorf("failed to get git version: %w", err)
	}
	fmt.Printf("Version: %s\n", strings.TrimSpace(output))
	return nil
}

// ShowUserConfig displays the current username and email configuration
func (p *GitPlugin) ShowUserConfig(ctx context.Context) {
	// Show user name
	if user := p.GetCurrentConfig(ctx, "user.name"); user != "" {
		fmt.Printf("User Name: %s\n", user)
	} else {
		fmt.Println("User Name: Not configured")
	}

	// Show user email
	if email := p.GetCurrentConfig(ctx, "user.email"); email != "" {
		fmt.Printf("User Email: %s\n", email)
	} else {
		fmt.Println("User Email: Not configured")
	}
}

// ShowKeyConfigs displays important Git configuration settings
func (p *GitPlugin) ShowKeyConfigs(ctx context.Context) {
	keyConfigs := []string{
		"init.defaultBranch",
		"core.editor",
		"color.ui",
		"pull.rebase",
		"push.default",
	}

	fmt.Println("\nKey Configuration Settings:")
	for _, key := range keyConfigs {
		if value := p.GetCurrentConfig(ctx, key); value != "" {
			fmt.Printf("  %s: %s\n", key, value)
		} else {
			fmt.Printf("  %s: Not set\n", key)
		}
	}
}

// ShowAliasesCount displays the number of configured Git aliases
func (p *GitPlugin) ShowAliasesCount(ctx context.Context) {
	output, err := gitOutput(ctx, "config", "--global", "--get-regexp", "^alias\\.")
	if err != nil {
		fmt.Println("\nAliases: None configured")
		return
	}

	lines := strings.Split(strings.TrimSpace(output), "\n")
	aliasCount := 0
	for _, line := range lines {
		if strings.TrimSpace(line) != "" {
			aliasCount++
		}
	}

	fmt.Printf("\nAliases: %d configured\n", aliasCount)
	if aliasCount > 0 {
		fmt.Println("  Use 'git la' to list all aliases")
	}
}
