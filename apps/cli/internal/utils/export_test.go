package utils

import (
	"context"
	"os"
	"time"
)

// RequiredDependenciesHintWith is DependenciesHint for everything goos requires.
func RequiredDependenciesHintWith(goos string, lookPath func(string) (string, error)) string {
	return dependenciesHint(requiredDependencies(goos), lookPath)
}

// MacGitForTest is a MacGit that runs the fake xcode-select on PATH, treats the
// fake git at placeholder as the macOS one, and calls tick instead of waiting.
func MacGitForTest(placeholder, toolsDir string, tick func(ctx context.Context) error) *MacGit {
	git := NewMacGit()
	git.placeholder, git.xcodeSelect, git.toolsDir = placeholder, "xcode-select", toolsDir
	git.sleep = func(ctx context.Context, _ time.Duration) error { return tick(ctx) }
	return git
}

var RequiredDependenciesForOS = requiredDependencies

// RestoreContent exposes restoreContent with an identity snapshot of path, as
// the hook scope guard takes it before a hook runs.
func RestoreContent(path string, data []byte, snapshot func() error) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	id := identityOf(path, info)
	if err := snapshot(); err != nil {
		return err
	}
	return restoreContent(path, data, info.Mode(), ownershipOf(info), id)
}

// SetLoginShellForTesting replaces the system's record of a login shell.
func SetLoginShellForTesting(shell string) (restore func()) {
	old := loginShell
	loginShell = func(context.Context, string) string { return shell }
	return func() { loginShell = old }
}
