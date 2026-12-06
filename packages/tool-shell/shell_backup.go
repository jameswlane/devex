package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// handleBackup creates timestamped backups of shell configuration files.
func (p *ShellPlugin) handleBackup(_ context.Context, cc *sdk.CommandContext, items []ShellItem, settings ShellSettings) ([]sdk.Result, error) {
	if err := p.validatePayload(items, settings); err != nil {
		return nil, err
	}

	fmt.Println("Backing up shell configuration...")

	currentShell := p.resolveSetupShell(items, settings)
	if currentShell == "" {
		currentShell = p.DetectCurrentShell()
	}
	if currentShell == "unknown" {
		return nil, fmt.Errorf("could not detect current shell")
	}

	identity, err := sdk.NewPrivilegeResolver().ResolveUser(nil)
	if err != nil {
		return nil, fmt.Errorf("failed to get home directory: %w", err)
	}

	homeDir := identity.HomeDir

	filesToBackup := p.getFilesToBackup(currentShell, homeDir)
	if len(filesToBackup) == 0 {
		return nil, fmt.Errorf("unsupported shell: %s", currentShell)
	}

	if cc.Options.DryRun {
		data, _ := json.Marshal(map[string]any{
			"shell":   currentShell,
			"files":   filesToBackup,
			"dry_run": true,
		})
		return []sdk.Result{{
			Item:   currentShell,
			Status: sdk.StatusPlanned,
			Data:   data,
		}}, nil
	}

	backupPath, err := p.createBackupDirectory(homeDir)
	if err != nil {
		return nil, err
	}

	backedUpFiles, err := p.backupFiles(filesToBackup, backupPath)
	if err != nil {
		return nil, err
	}

	p.reportBackupResults(len(backedUpFiles), backupPath)

	changes := make([]sdk.Change, 0, len(backedUpFiles))
	for _, dst := range backedUpFiles {
		changes = append(changes, sdk.Change{
			Kind:   "file",
			Action: "create",
			Name:   dst,
		})
	}
	data, _ := json.Marshal(map[string]any{
		"shell":       currentShell,
		"backup_path": backupPath,
		"files":       backedUpFiles,
		"count":       len(backedUpFiles),
	})
	return []sdk.Result{{
		Item:    currentShell,
		Status:  sdk.StatusInstalled,
		Changes: changes,
		Data:    data,
	}}, nil
}

// getFilesToBackup returns the list of files to back up for the given shell.
func (p *ShellPlugin) getFilesToBackup(shell, homeDir string) []string {
	switch shell {
	case "bash":
		return []string{
			filepath.Join(homeDir, ".bashrc"),
			filepath.Join(homeDir, ".bash_profile"),
			filepath.Join(homeDir, ".profile"),
		}
	case "zsh":
		return []string{
			filepath.Join(homeDir, ".zshrc"),
			filepath.Join(homeDir, ".zprofile"),
			filepath.Join(homeDir, ".zshenv"),
		}
	case "fish":
		return []string{
			filepath.Join(homeDir, ".config", "fish", "config.fish"),
			filepath.Join(homeDir, ".config", "fish", "functions"),
		}
	default:
		return []string{}
	}
}

// createBackupDirectory creates a timestamped backup directory.
func (p *ShellPlugin) createBackupDirectory(homeDir string) (string, error) {
	backupDir := filepath.Join(sdk.PathsForHome(homeDir).Backups(), "shell")
	timestamp := time.Now().Format("20060102-150405")
	backupPath := filepath.Join(backupDir, timestamp)

	if err := os.MkdirAll(backupPath, 0755); err != nil {
		return "", fmt.Errorf("failed to create backup directory: %w", err)
	}

	return backupPath, nil
}

// backupFiles backs up each file to the backup directory and returns backup file paths.
func (p *ShellPlugin) backupFiles(filesToBackup []string, backupPath string) ([]string, error) {
	var backedUp []string

	for _, file := range filesToBackup {
		dst, ok, err := p.backupSingleFile(file, backupPath)
		if err != nil {
			fmt.Printf("Warning: %v\n", err)
			continue
		}
		if ok {
			backedUp = append(backedUp, dst)
		}
	}

	return backedUp, nil
}

// backupSingleFile backs up a single file if it exists.
func (p *ShellPlugin) backupSingleFile(file, backupPath string) (string, bool, error) {
	if _, err := os.Stat(file); os.IsNotExist(err) {
		return "", false, nil
	}

	content, err := os.ReadFile(file)
	if err != nil {
		return "", false, fmt.Errorf("failed to read %s: %w", file, err)
	}

	backupFile := filepath.Join(backupPath, filepath.Base(file))
	if err := os.WriteFile(backupFile, content, 0644); err != nil {
		return "", false, fmt.Errorf("failed to backup %s: %w", file, err)
	}

	fmt.Printf("✅ Backed up %s\n", file)
	return backupFile, true, nil
}

// reportBackupResults reports the backup operation results.
func (p *ShellPlugin) reportBackupResults(backedUpCount int, backupPath string) {
	if backedUpCount > 0 {
		fmt.Printf("\n🎉 Backup completed successfully!\n")
		fmt.Printf("📁 %d files backed up to: %s\n", backedUpCount, backupPath)
		fmt.Println("💡 You can restore these files manually if needed")
	} else {
		fmt.Println("\n⚠️  No configuration files found to backup")
		fmt.Println("💡 Run 'shell setup' to create configuration files first")
	}
}
