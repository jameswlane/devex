package utils

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/jameswlane/devex/apps/cli/internal/log"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// ErrShellChangeUnsupportedOnWindows is returned on Windows, where there is no
// login shell to switch with chsh.
var ErrShellChangeUnsupportedOnWindows = errors.New("changing the login shell is not supported on Windows (Windows has no login shell to change); pick the shell in your terminal instead (Windows Terminal: Settings > Startup > Default profile)")

// ChangeUserShell changes the user's default shell to the specified shell
func ChangeUserShell(shell string) error {
	if runtime.GOOS == "windows" {
		return ErrShellChangeUnsupportedOnWindows
	}
	targetUser, err := sdk.NewPrivilegeResolver().ResolveUser(nil)
	if err != nil {
		return fmt.Errorf("resolve the user whose shell to change: %w", err)
	}
	currentUser := targetUser.Username

	log.Info("Changing user shell", "shell", shell)

	// Validate that the shell exists and is executable
	if _, err := exec.LookPath(shell); err != nil {
		return fmt.Errorf("shell %s not found or not executable: %w", shell, err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// chsh asks for a password also when it has nothing to change.
	if current := loginShell(ctx, currentUser); current != "" && sameFile(current, shell) {
		log.Info("Shell is already the login shell", "user", currentUser, "shell", shell)
		return nil
	}

	// Check if shell is in /etc/shells
	if err := validateShellInEtcShells(shell); err != nil {
		log.Warn("Shell not found in /etc/shells, attempting to add it", "shell", shell)
		if err := addShellToEtcShells(shell); err != nil {
			return fmt.Errorf("failed to add shell to /etc/shells: %w", err)
		}
	}

	// Change shell using chsh
	log.Info("Executing chsh to change shell", "user", currentUser, "shell", shell)
	cmd := exec.CommandContext(ctx, "chsh", "-s", shell, currentUser) // #nosec G702 -- shell checked with LookPath and /etc/shells above

	// Run the command
	output, err := cmd.CombinedOutput()
	if err != nil {
		log.Error("Failed to change shell", err, "output", string(output))
		return fmt.Errorf("failed to change shell to %s: %w, output: %s", shell, err, string(output))
	}

	log.Info("Shell changed successfully", "user", currentUser, "shell", shell)
	return nil
}

// sameFile also matches /bin/zsh and /usr/bin/zsh where one folder is a link.
// A shell can act on its name, so sh that links to zsh is another shell.
func sameFile(a, b string) bool {
	if a == b {
		return true
	}
	if filepath.Base(a) != filepath.Base(b) {
		return false
	}
	first, err := os.Stat(a)
	if err != nil {
		return false
	}
	second, err := os.Stat(b)
	return err == nil && os.SameFile(first, second)
}

// validateShellInEtcShells checks if the shell is listed in /etc/shells
func validateShellInEtcShells(shell string) error {
	content, err := os.ReadFile("/etc/shells")
	if err != nil {
		return fmt.Errorf("failed to read /etc/shells: %w", err)
	}

	lines := strings.Split(string(content), "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == shell {
			return nil
		}
	}

	return fmt.Errorf("shell %s not found in /etc/shells", shell)
}

// addShellToEtcShells adds the shell to /etc/shells if it's not already there
func addShellToEtcShells(shell string) error {
	log.Info("Adding shell to /etc/shells", "shell", shell)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var cmd *exec.Cmd
	if sdk.NewPrivilegeResolver().Elevated {
		cmd = exec.CommandContext(ctx, "/bin/sh", "-c", `printf '%s\n' "$1" >> /etc/shells`, "sh", shell)
		cmd.Path, cmd.Err = exec.LookPath("sh")
	} else {
		cmd = exec.CommandContext(ctx, "/usr/bin/sudo", "sh", "-c", `printf '%s\n' "$1" >> /etc/shells`, "sh", shell)
		cmd.Path, cmd.Err = exec.LookPath("sudo")
	}
	output, err := cmd.CombinedOutput()
	if err != nil {
		log.Error("Failed to add shell to /etc/shells", err, "output", string(output))
		return fmt.Errorf("failed to add shell to /etc/shells: %w, output: %s", err, string(output))
	}

	log.Info("Shell added to /etc/shells successfully", "shell", shell)
	return nil
}

// GetShellPath returns the full path to a shell binary
func GetShellPath(shellName string) (string, error) {
	// Common shell paths
	commonPaths := map[string][]string{
		"zsh":  {"/usr/bin/zsh", "/bin/zsh", "/usr/local/bin/zsh"},
		"bash": {"/bin/bash", "/usr/bin/bash"},
		"fish": {"/usr/bin/fish", "/usr/local/bin/fish"},
	}

	// Try to find shell using 'which' first
	if path, err := exec.LookPath(shellName); err == nil {
		log.Info("Shell found using which", "shell", shellName, "path", path)
		return path, nil
	}

	// Try common paths if which fails
	if paths, exists := commonPaths[shellName]; exists {
		for _, path := range paths {
			if _, err := os.Stat(path); err == nil {
				log.Info("Shell found at common path", "shell", shellName, "path", path)
				return path, nil
			}
		}
	}

	return "", fmt.Errorf("shell %s not found", shellName)
}
