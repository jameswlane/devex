package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// BackupManager handles GNOME settings backup and restore
type BackupManager struct{}

// NewBackupManager creates a new backup manager instance
func NewBackupManager() *BackupManager {
	return &BackupManager{}
}

// CreateBackup creates a backup of GNOME settings and returns the backup file path.
func (bm *BackupManager) CreateBackup(_ context.Context, dir string) (string, error) {
	backupDir := bm.getBackupDirectory(dir)

	if err := os.MkdirAll(backupDir, 0755); err != nil {
		return "", fmt.Errorf("failed to create backup directory: %w", err)
	}

	timestamp := bm.generateTimestamp()
	backupFile := filepath.Join(backupDir, fmt.Sprintf("gnome-settings-%s.conf", timestamp))

	fmt.Printf("Creating backup at: %s\n", backupFile)

	cmd := exec.Command("dconf", "dump", "/")
	output, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("failed to dump dconf settings: %w", err)
	}

	if err := os.WriteFile(backupFile, output, 0644); err != nil {
		return "", fmt.Errorf("failed to write backup file: %w", err)
	}

	fmt.Printf("✓ Backup created successfully: %s\n", backupFile)
	return backupFile, nil
}

// RestoreBackup restores GNOME settings from backup.
func (bm *BackupManager) RestoreBackup(_ context.Context, backupFile string) error {
	if backupFile == "" {
		return fmt.Errorf("please provide path to backup file")
	}

	if _, err := os.Stat(backupFile); err != nil {
		return fmt.Errorf("backup file not found: %s", backupFile)
	}

	fmt.Printf("Restoring from backup: %s\n", backupFile)
	fmt.Println("WARNING: This will overwrite your current GNOME settings!")

	if !bm.confirmRestore() {
		fmt.Println("Restore cancelled.")
		return nil
	}

	data, err := os.ReadFile(backupFile)
	if err != nil {
		return fmt.Errorf("failed to read backup file: %w", err)
	}

	cmd := exec.Command("dconf", "load", "/")
	cmd.Stdin = strings.NewReader(string(data))
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("failed to restore dconf settings: %w", err)
	}

	fmt.Println("✓ Settings restored successfully!")
	fmt.Println("You may need to log out and back in for all changes to take effect.")
	return nil
}

// ListBackups lists available backup files.
func (bm *BackupManager) ListBackups(_ context.Context, dir string) error {
	backupDir := bm.getBackupDirectory(dir)

	fmt.Printf("Backup files in %s:\n", backupDir)

	if entries, err := os.ReadDir(backupDir); err == nil {
		for _, entry := range entries {
			if !entry.IsDir() && strings.HasPrefix(entry.Name(), "gnome-settings-") {
				info, _ := entry.Info()
				fmt.Printf("  - %s (%s)\n", entry.Name(), info.ModTime().Format("2006-01-02 15:04:05"))
			}
		}
	} else {
		fmt.Printf("No backup directory found or unable to read: %v\n", err)
	}

	return nil
}

// getBackupDirectory determines the backup directory to use.
func (bm *BackupManager) getBackupDirectory(dir string) string {
	if dir != "" {
		return dir
	}
	return filepath.Join(sdk.PathsForHome("").Backups(), "gnome")
}

// generateTimestamp creates a timestamp string for backup files
func (bm *BackupManager) generateTimestamp() string {
	return strings.ReplaceAll(
		strings.ReplaceAll(
			strings.Split(time.Now().Format(time.RFC3339), "T")[0],
			":", "-"),
		" ", "_")
}

// confirmRestore prompts user for confirmation before restore
func (bm *BackupManager) confirmRestore() bool {
	fmt.Print("Continue? [y/N]: ")

	var response string
	if _, err := fmt.Scanln(&response); err != nil {
		return false
	}

	return strings.ToLower(response) == "y"
}
