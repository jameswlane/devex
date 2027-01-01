package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// handleBackup creates timestamped backups of shell configuration files.
func (p *ShellPlugin) handleBackup(ctx context.Context, cc *sdk.CommandContext, items []ShellItem, settings ShellSettings) ([]sdk.Result, error) {
	if err := p.validatePayload(items, settings); err != nil {
		return nil, err
	}

	currentShell, err := resolveShellTarget(cc.Request.Command, items, settings)
	if err != nil {
		return nil, err
	}

	fmt.Println("Backing up shell configuration...")

	if currentShell == "" {
		currentShell = p.DetectCurrentShell()
	}
	if currentShell == "unknown" {
		return nil, fmt.Errorf("could not detect current shell")
	}
	if currentShell == psShellName {
		return p.handlePowerShellBackup(ctx, cc)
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

	backedUpFiles, skipped := p.backupFiles(filesToBackup, backupPath, sdk.PathsForHome(homeDir).Backups())
	if len(backedUpFiles) == 0 && len(skipped) > 0 {
		return nil, fmt.Errorf("no files were backed up; could not copy %s", strings.Join(skipped, ", "))
	}

	p.reportBackupResults(len(backedUpFiles), len(skipped), backupPath)

	changes := make([]sdk.Change, 0, len(backedUpFiles))
	for _, dst := range backedUpFiles {
		changes = append(changes, sdk.Change{
			Kind:   "file",
			Action: "create",
			Name:   dst,
		})
	}
	resultData := map[string]any{
		"shell":       currentShell,
		"backup_path": backupPath,
		"files":       backedUpFiles,
		"count":       len(backedUpFiles),
	}
	if len(skipped) > 0 {
		resultData["skipped"] = skipped
	}
	data, _ := json.Marshal(resultData)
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

// createBackupDirectory creates a new timestamped backup directory. A number is
// added when another backup already took the name in the same second.
func (p *ShellPlugin) createBackupDirectory(homeDir string) (string, error) {
	backupDir := filepath.Join(sdk.PathsForHome(homeDir).Backups(), "shell")
	timestamp := time.Now().Format("20060102-150405")
	backupPath := filepath.Join(backupDir, timestamp)

	err := os.MkdirAll(backupDir, 0755)
	if err == nil {
		err = os.Mkdir(backupPath, 0755)
	}
	for n := 2; errors.Is(err, fs.ErrExist); n++ {
		backupPath = filepath.Join(backupDir, fmt.Sprintf("%s-%d", timestamp, n))
		err = os.Mkdir(backupPath, 0755)
	}
	if err != nil {
		if errors.Is(err, fs.ErrPermission) {
			return "", fmt.Errorf("failed to create backup directory: %w; if an earlier sudo run owns it, run: sudo chown -R \"$USER\" %s",
				err, shellSingleQuote(sdk.PathsForHome(homeDir).Backups()))
		}
		return "", fmt.Errorf("failed to create backup directory: %w", err)
	}

	return backupPath, nil
}

// backupFiles copies each path that exists into backupPath, leaving out the
// directory that holds all backups. It returns the files it wrote and the source
// paths it could not copy.
func (p *ShellPlugin) backupFiles(filesToBackup []string, backupPath, backupsDir string) (copied, skipped []string) {
	for _, src := range filesToBackup {
		if _, err := os.Lstat(src); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		c, s := backupTree(src, filepath.Join(backupPath, filepath.Base(src)), backupsDir)
		copied = append(copied, c...)
		skipped = append(skipped, s...)
	}
	return copied, skipped
}

// backupTree copies a file, or a directory and everything below it, to dst. An
// entry that cannot be copied is reported and skipped. src may be a symlink, but
// symlinked directories below it are skipped, because they can form cycles. The
// directory exclude is left out, so a backup below src can't copy itself.
func backupTree(src, dst, exclude string) (copied, skipped []string) {
	skip := func(path string, err error) {
		fmt.Printf("Warning: could not back up %s: %v\n", path, err)
		skipped = append(skipped, path)
	}

	root, err := filepath.EvalSymlinks(src)
	if err != nil {
		skip(src, err)
		return copied, skipped
	}
	excluded, err := os.Stat(exclude)
	if err != nil {
		skip(src, err)
		return copied, skipped
	}

	_ = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && entry.IsDir() {
			if info, infoErr := entry.Info(); infoErr == nil && os.SameFile(info, excluded) {
				return filepath.SkipDir
			}
		}
		rel := strings.TrimPrefix(path, root)
		if err == nil {
			err = copyEntry(path, filepath.Join(dst, rel), entry.IsDir())
		}
		switch {
		case err != nil:
			skip(filepath.Join(src, rel), err)
		case !entry.IsDir():
			fmt.Printf("✅ Backed up %s\n", filepath.Join(src, rel))
			copied = append(copied, filepath.Join(dst, rel))
		}
		return nil
	})
	return copied, skipped
}

// copyEntry copies one file, or creates one directory, with the source's
// permissions, so a private shell file stays private in the backup.
func copyEntry(src, dst string, isDir bool) error {
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	if isDir {
		return os.MkdirAll(dst, info.Mode().Perm()|0o700)
	}
	if !info.Mode().IsRegular() {
		return errors.New("not a regular file")
	}
	content, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	if err := os.WriteFile(dst, content, info.Mode().Perm()); err != nil { // #nosec G703 -- the shell files and backup folder of the user who runs this
		return err
	}
	// WriteFile applies the umask and keeps the mode of an existing file.
	return os.Chmod(dst, info.Mode().Perm())
}

// reportBackupResults reports the backup operation results.
func (p *ShellPlugin) reportBackupResults(backedUpCount, skippedCount int, backupPath string) {
	if backedUpCount == 0 {
		fmt.Println("\n⚠️  No configuration files found to backup")
		fmt.Println("💡 Run 'shell setup' to create configuration files first")
		return
	}
	if skippedCount > 0 {
		fmt.Printf("\n⚠️  Backup incomplete: %d skipped (see the warnings above)\n", skippedCount)
	} else {
		fmt.Printf("\n🎉 Backup completed successfully!\n")
	}
	fmt.Printf("📁 %d files backed up to: %s\n", backedUpCount, backupPath)
	fmt.Println("💡 You can restore these files manually if needed")
}
