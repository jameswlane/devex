package setup

import (
	"context"
	"fmt"
	"os/exec"
	"regexp"
)

// Security validation patterns
var (
	// validShellPath ensures shell paths are absolute and contain safe characters
	validShellPath = regexp.MustCompile(`^/[a-zA-Z0-9/_.-]+$`)
	// validUsername ensures usernames contain only safe characters
	validUsername = regexp.MustCompile(`^[a-zA-Z0-9_.-]+$`)
)

// ValidateShellCommand validates parameters for shell command execution
func ValidateShellCommand(shellPath, username string) error {
	if !validShellPath.MatchString(shellPath) {
		return fmt.Errorf("invalid shell path: %s", shellPath)
	}
	if !validUsername.MatchString(username) {
		return fmt.Errorf("invalid username: %s", username)
	}
	return nil
}

// ExecuteSecureShellChange executes chsh command with proper validation and argument separation
func ExecuteSecureShellChange(ctx context.Context, shellPath, username string) error {
	// Validate inputs
	if err := ValidateShellCommand(shellPath, username); err != nil {
		return err
	}

	// Use exec.Command with separate arguments instead of shell string
	cmd := exec.CommandContext(ctx, "chsh", "-s", shellPath, username)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("failed to change shell: %w (output: %s)", err, string(output))
	}

	return nil
}
