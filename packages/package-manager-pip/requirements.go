package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// handleFreeze generates a requirements.txt file from installed packages.
func (p *PipPlugin) handleFreeze(ctx context.Context, cc *sdk.CommandContext, items []PipItem, settings PipSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	filePath := "requirements.txt"
	if settings.File != "" {
		filePath = settings.File
	} else if len(items) > 0 {
		if items[0].File != "" {
			filePath = items[0].File
		} else if pkgs := items[0].effectivePackages(); len(pkgs) > 0 {
			filePath = pkgs[0]
		}
	}

	if err := p.validateFilePath(filePath); err != nil {
		return nil, fmt.Errorf("invalid file path: %w", err)
	}

	if cc != nil && cc.Options.DryRun {
		return []sdk.Result{{Item: filePath, Status: sdk.StatusPlanned}}, nil
	}

	if err := p.checkAvailable(ctx); err != nil {
		return nil, err
	}

	p.logger.Printf("Generating %s...\n", filePath)
	output, err := sdk.ExecCommandOutputWithContext(ctx, "pip", "freeze")
	if err != nil {
		return nil, fmt.Errorf("failed to generate requirements: %w", err)
	}

	file, err := os.Create(filepath.Clean(filePath))
	if err != nil {
		return nil, fmt.Errorf("failed to create requirements file: %w", err)
	}
	defer func() {
		if err := file.Close(); err != nil {
			p.logger.Warning("Failed to close file: %v", err)
		}
	}()

	if _, err := file.WriteString(output); err != nil {
		return nil, fmt.Errorf("failed to write requirements: %w", err)
	}

	p.logger.Success("Requirements saved to %s", filePath)
	return []sdk.Result{{Item: filePath, Status: sdk.StatusInstalled}}, nil
}

// installFromRequirements installs packages from a requirements.txt file.
func (p *PipPlugin) installFromRequirements(ctx context.Context, cc *sdk.CommandContext, requirementsFile string, items []PipItem, settings PipSettings) ([]sdk.Result, error) {
	if requirementsFile == "" {
		return nil, fmt.Errorf("no requirements file specified")
	}

	if err := p.validateFilePath(requirementsFile); err != nil {
		return nil, fmt.Errorf("invalid requirements file path: %w", err)
	}

	if cc != nil && cc.Options.DryRun {
		return []sdk.Result{{Item: requirementsFile, Status: sdk.StatusPlanned}}, nil
	}
	if err := p.checkAvailable(ctx); err != nil {
		return nil, err
	}

	if _, err := os.Stat(requirementsFile); os.IsNotExist(err) {
		return nil, fmt.Errorf("requirements file not found: %s", requirementsFile)
	}

	p.logger.Printf("Installing from %s...\n", requirementsFile)
	userMode, upgradeMode := resolvePipInstallFlags(cc, items, settings)
	cmdArgs := []string{"install"}
	if userMode {
		cmdArgs = append(cmdArgs, "--user")
	}
	if upgradeMode {
		cmdArgs = append(cmdArgs, "--upgrade")
	}
	cmdArgs = append(cmdArgs, "-r", requirementsFile)
	if err := execPip(ctx, cc, !userMode, cmdArgs...); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: requirementsFile, Status: sdk.StatusInstalled}}, nil
}
