package utils

import "errors"

// General Errors
var (
	ErrFileNotFound = errors.New("file not found")

	// ErrShellChangeUnsupportedOnWindows is returned on Windows, where there is no
	// login shell to switch with chsh.
	ErrShellChangeUnsupportedOnWindows = errors.New("changing the login shell is not supported on Windows (Windows has no login shell to change); pick the shell in your terminal instead (Windows Terminal: Settings > Startup > Default profile)")
)
