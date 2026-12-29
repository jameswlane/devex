package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

func resolveVenvName(items []PipItem, settings PipSettings) (string, error) {
	if len(items) > 1 || len(items) == 1 && len(items[0].Packages) > 1 {
		return "", fmt.Errorf("create-venv takes at most one name")
	}
	// The setting can come from the plugins block in config.yaml.
	if len(items) == 1 && settings.Name != "" {
		return "", fmt.Errorf("create-venv got a name as an argument and another from --name or your config; give only one")
	}
	if settings.Name != "" {
		return settings.Name, nil
	}
	if len(items) > 0 {
		if items[0].Name != "" {
			return items[0].Name, nil
		}
		if n, ok := items[0].Options["name"].(string); ok && n != "" {
			return n, nil
		}
		if pkgs := items[0].effectivePackages(); len(pkgs) > 0 {
			return pkgs[0], nil
		}
	}
	return "venv", nil
}

// handleCreateVenv creates a Python virtual environment.
func (p *PipPlugin) handleCreateVenv(ctx context.Context, cc *sdk.CommandContext, items []PipItem, settings PipSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	venvName, err := resolveVenvName(items, settings)
	if err != nil {
		return nil, err
	}
	if err := p.validateVenvName(venvName); err != nil {
		return nil, fmt.Errorf("invalid virtual environment name: %w", err)
	}

	if cc != nil && cc.Options.DryRun {
		return cc.ItemResults(venvName, sdk.Result{Status: sdk.StatusPlanned}), nil
	}

	p.logger.Printf("Creating virtual environment: %s\n", venvName)

	if _, err := os.Stat(venvName); err == nil {
		return nil, fmt.Errorf("virtual environment '%s' already exists", venvName)
	}

	userMode, _ := resolvePipInstallFlags(cc, items, settings)
	if err := createWithPython(ctx, !userMode, "python3", venvName); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err2 := createWithPython(ctx, !userMode, "python", venvName); err2 != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, fmt.Errorf("failed to create virtual environment: %w (also tried python: %v)", err, err2)
		}
	}

	p.logger.Success("Virtual environment '%s' created successfully", venvName)
	p.logger.Printf("To activate: source %s/bin/activate (Linux/Mac) or %s\\Scripts\\activate (Windows)\n", venvName, venvName)
	return cc.ItemResults(venvName, sdk.Result{
		Status: sdk.StatusInstalled,
		Changes: []sdk.Change{{
			Kind:   "directory",
			Action: "created",
			Name:   venvName,
		}},
	}), nil
}

// isVirtualEnvActive checks if a virtual environment is currently active.
func (p *PipPlugin) isVirtualEnvActive(ctx context.Context) bool {
	if os.Getenv("VIRTUAL_ENV") != "" {
		return true
	}

	if os.Getenv("CONDA_DEFAULT_ENV") != "" {
		return true
	}

	if output, err := sdk.ExecCommandOutputWithContext(ctx, "which", "pip"); err == nil {
		if strings.Contains(output, "venv") || strings.Contains(output, "virtualenv") || strings.Contains(output, "conda") {
			return true
		}
	}

	return false
}
