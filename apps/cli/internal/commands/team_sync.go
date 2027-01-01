package commands

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/fatih/color"

	"github.com/jameswlane/devex/apps/cli/internal/cache"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/dotfiles"
)

// syncTeamConfig syncs team configuration from a repository
func syncTeamConfig(ctx context.Context, settings config.CrossPlatformSettings, repoURL, branch string, force bool) error {
	teamDir := settings.GetTeamConfigDir()
	if repoURL == "" {
		return pullTeamConfig(ctx, teamDir, branch)
	}
	green := color.New(color.FgGreen).SprintFunc()
	cyan := color.New(color.FgCyan).SprintFunc()
	fmt.Printf("%s Syncing team configuration from repository\n\n", cyan("🔄"))
	fmt.Printf("Repository: %s\n", dotfiles.Redact(repoURL))
	fmt.Printf("Branch: %s\n", branch)
	fmt.Printf("Target: %s\n\n", teamDir)

	entries, err := os.ReadDir(teamDir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("failed to read team config: %w", err)
	}
	if len(entries) > 0 && !force {
		return fmt.Errorf("nothing was synced, because %s is not empty; use --force to replace it and keep it as a backup, or leave out the address to pull into it", teamDir)
	}
	if err := cache.CheckRecursiveDelete(settings.HomeDir, teamDir); err != nil {
		return fmt.Errorf("failed to replace team config: %w", err)
	}
	if dryRunRequested() {
		fmt.Printf("Would clone %s (branch %s) next to %s\n", dotfiles.Redact(repoURL), branch, teamDir)
		if len(entries) > 0 {
			fmt.Printf("Would move %s to a backup folder %s\n", teamDir, teamBackupDir(teamDir, "<date>"))
		}
		fmt.Printf("Would move the complete clone to %s\n", teamDir)
		return nil
	}

	backup, err := replaceWithClone(ctx, repoURL, branch, teamDir, force)
	if err != nil {
		return err
	}
	fmt.Printf("\n%s Team configuration synced successfully!\n", green("🎉"))
	fmt.Printf("\nTeam configuration is now available at: %s\n", teamDir)
	if backup != "" {
		fmt.Printf("The previous team configuration is kept in: %s\n", backup)
	}
	fmt.Printf("Run 'devex config inheritance' to see the full hierarchy\n")
	return nil
}

// pullTeamConfig updates the clone that an earlier sync made.
func pullTeamConfig(ctx context.Context, teamDir, branch string) error {
	if _, err := os.Stat(filepath.Join(teamDir, ".git")); os.IsNotExist(err) {
		return fmt.Errorf("no repository URL provided and team config is not a git repository")
	}
	if dryRunRequested() {
		fmt.Printf("Would pull branch %s from the origin repository into %s\n", branch, teamDir)
		return nil
	}
	fmt.Printf("%s Syncing team configuration from existing repository\n\n", color.New(color.FgCyan).Sprint("🔄"))
	if err := runGit(ctx, os.Stdout, os.Stderr, "-C", teamDir, "pull", "origin", branch); err != nil {
		return fmt.Errorf("failed to pull from repository: %w", err)
	}
	fmt.Printf("\n%s Team configuration synced successfully!\n", color.New(color.FgGreen).Sprint("✅"))
	return nil
}

// teamSyncSwapHook runs when dir is out of the way and the clone isn't there
// yet. Specs use it to make the swap fail.
var teamSyncSwapHook = func() {}

// replaceWithClone clones a repository next to dir and then moves the clone to
// dir. What was in dir is moved to a folder beside it, whose path is returned.
// Without force, files in dir make it fail. If anything fails, dir stays as it was.
func replaceWithClone(ctx context.Context, repoURL, branch, dir string, force bool) (backup string, err error) {
	parent := filepath.Dir(dir)
	if err := os.MkdirAll(parent, 0o750); err != nil {
		return "", fmt.Errorf("failed to create %s: %w", parent, err)
	}
	staging, err := os.MkdirTemp(parent, "."+filepath.Base(dir)+".sync-*")
	if err != nil {
		return "", fmt.Errorf("failed to create a folder for the clone: %w", err)
	}
	defer func() { _ = os.RemoveAll(staging) }()
	clone := filepath.Join(staging, "clone")
	err = runGit(ctx, os.Stdout, os.Stderr, "clone", "-b", branch, "--", repoURL, clone)
	if err = errors.Join(err, ctx.Err()); err != nil {
		return "", fmt.Errorf("failed to clone repository, so %s was not changed: %w", dir, err)
	}

	switch entries, err := os.ReadDir(dir); {
	case errors.Is(err, fs.ErrNotExist):
	case err == nil && len(entries) == 0:
		// An empty folder needs no backup. Remove never deletes one with files.
		if err := os.Remove(dir); err != nil {
			return "", fmt.Errorf("failed to replace %s: %w", dir, err)
		}
	case err == nil && !force:
		return "", fmt.Errorf("nothing was synced, because files were added to %s during the clone; use --force to replace it and keep it as a backup", dir)
	default:
		if backup, err = moveToBackup(dir); err != nil {
			return "", fmt.Errorf("failed to keep a backup of %s, so it was not changed: %w", dir, err)
		}
	}
	teamSyncSwapHook()
	if err := renameNoReplace(clone, dir); err != nil {
		if backup == "" {
			return "", fmt.Errorf("failed to move the clone to %s: %w", dir, err)
		}
		if restoreErr := renameNoReplace(backup, dir); restoreErr != nil {
			return "", fmt.Errorf("failed to move the clone to %s: %w; the previous configuration is in %s, because moving it back also failed: %w", dir, err, backup, restoreErr)
		}
		return "", fmt.Errorf("failed to move the clone to %s, so the previous configuration was put back: %w", dir, err)
	}
	return backup, nil
}

// moveToBackup renames dir to a new folder beside it.
func moveToBackup(dir string) (string, error) {
	date := time.Now().Format("20060102-150405")
	backup := teamBackupDir(dir, date)
	err := renameNoReplace(dir, backup)
	for n := 2; errors.Is(err, fs.ErrExist) && n < 100; n++ {
		backup = teamBackupDir(dir, fmt.Sprintf("%s-%d", date, n))
		err = renameNoReplace(dir, backup)
	}
	return backup, err
}

func teamBackupDir(dir, date string) string { return dir + ".backup-" + date }

func runGit(ctx context.Context, out, errOut io.Writer, args ...string) error {
	git, err := exec.LookPath("git")
	if err != nil {
		return fmt.Errorf("git is required; install it, for example with \"devex install git\": %w", err)
	}
	cmd := exec.CommandContext(ctx, "/usr/bin/git", args...)
	cmd.Path, cmd.Err = git, nil // where this computer has it
	cmd.Stdout = out
	cmd.Stderr = errOut
	return cmd.Run()
}
