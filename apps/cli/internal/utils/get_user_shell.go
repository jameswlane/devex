package utils

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/log"
)

// loginShell returns the login shell that the system has on record for username,
// or "" when it doesn't say.
var loginShell = func(ctx context.Context, username string) string {
	if runtime.GOOS == "darwin" {
		return directoryShell(ctx, username)
	}
	shell, _ := passwdShell(username)
	return shell
}

// directoryShell asks macOS, which doesn't list people in /etc/passwd.
func directoryShell(ctx context.Context, username string) string {
	ctx, cancel := context.WithTimeout(ctx, loginShellLookupTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/bin/dscl", "/Search", "-read", "/Users/"+username, "UserShell").Output()
	if err != nil {
		log.Warn("Could not read the login shell", "username", username, "error", err)
		return ""
	}
	shell, _ := strings.CutPrefix(strings.TrimSpace(string(out)), "UserShell:")
	return strings.TrimSpace(shell)
}

// GetUserShell returns the login shell of the given username.
func GetUserShell(ctx context.Context, username string) (string, error) {
	log.Info("Fetching user shell", "username", username)
	if runtime.GOOS == "darwin" {
		if shell := directoryShell(ctx, username); shell != "" {
			return shell, nil
		}
		return "", fmt.Errorf("macOS didn't say which login shell %s has", username)
	}
	shell, err := passwdShell(username)
	if shell == "" && err == nil {
		log.Warn("User shell not found, falling back to default", "username", username)
		shell = DefaultShell
	}
	return shell, err
}

// passwdShell returns the shell that /etc/passwd lists, or "".
func passwdShell(username string) (string, error) {
	// Open /etc/passwd
	file, err := os.Open("/etc/passwd")
	if err != nil {
		log.Error("Failed to open /etc/passwd", err)
		return "", fmt.Errorf("%w: unable to access /etc/passwd", ErrFileNotFound)
	}
	defer func(file *os.File) {
		err := file.Close()
		if err != nil {
			log.Error("Failed to close /etc/passwd", err)
		}
	}(file)

	// Parse /etc/passwd to find the user's shell
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := scanner.Text()
		parts := strings.Split(line, ":")
		if len(parts) < 7 || parts[0] != username {
			continue
		}
		shell := parts[6]
		log.Info("User shell detected", "username", username, "shell", shell)
		return shell, nil
	}

	// Handle scanning errors
	if err := scanner.Err(); err != nil {
		log.Error("Error reading /etc/passwd", err)
		return "", fmt.Errorf("%w: error reading /etc/passwd", err)
	}

	return "", nil
}
