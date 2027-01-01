package utils

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// MacGit gets Git from Apple's Command Line Tools.
//
// macOS always has /usr/bin/git. Without the tools it is a placeholder:
// running it opens an install window. So Check asks xcode-select where the
// tools are, and runs the placeholder only once there is a Git behind it.
type MacGit struct {
	placeholder string
	xcodeSelect string
	toolsDir    string
	// poll and patience say how often and how long Install looks for the result.
	poll     time.Duration
	patience time.Duration
	sleep    func(ctx context.Context, d time.Duration) error
}

// NewMacGit returns the GitProvider for macOS.
func NewMacGit() *MacGit {
	return &MacGit{
		placeholder: "/usr/bin/git",
		xcodeSelect: "/usr/bin/xcode-select",
		toolsDir:    "/Library/Developer/CommandLineTools",
		poll:        5 * time.Second,
		patience:    30 * time.Minute,
		sleep:       sleepWithContext,
	}
}

// Check reports whether Git runs, without opening the install window.
func (m *MacGit) Check(ctx context.Context) GitStatus {
	found, err := exec.LookPath("git")
	if err == nil && !sameExecutable(found, m.placeholder) {
		// Homebrew's Git or another one the user chose.
		return GitStatus{Path: found}
	}
	selected, selectErr := runNative(ctx, m.xcodeSelect, "-p")
	switch {
	case selectErr != nil:
		return m.missing("git is missing, because Apple's Command Line Tools aren't installed")
	case hasGit(selected):
	case hasGit(m.toolsDir):
		return GitStatus{
			Reason: fmt.Sprintf("git can't run, because xcode-select points to %s, which has no Git", selected),
			Fix:    fmt.Sprintf("run 'sudo xcode-select --switch %s'", m.toolsDir),
		}
	default:
		// A macOS upgrade can remove the tools and leave the setting.
		return m.missing(fmt.Sprintf("git is missing, because xcode-select points to %s, which has no Git", selected))
	}
	if err != nil {
		return GitStatus{Reason: "git isn't on PATH", Fix: fmt.Sprintf("add %s to PATH", filepath.Dir(m.placeholder))}
	}
	if _, err := runNative(ctx, found, "--version"); err != nil {
		fix := "run 'git --version' and fix what it reports"
		if strings.Contains(strings.ToLower(err.Error()), "license") {
			fix = "run 'sudo xcodebuild -license accept'"
		}
		return GitStatus{Reason: fmt.Sprintf("git is installed but can't run (%v)", err), Fix: fix}
	}
	return GitStatus{Path: found}
}

func (m *MacGit) missing(reason string) GitStatus {
	return GitStatus{
		Reason:  reason,
		Install: "ask macOS to install the Command Line Tools with 'xcode-select --install'. This opens a window on this Mac's own screen, where a person clicks Install and accepts Apple's license",
		Fix:     "run 'xcode-select --install' and finish the install in the window it opens",
	}
}

// Install asks macOS for the tools. The request returns at once and a person
// does the rest in a window, so an attended run waits until Git runs, and an
// unattended one reports that the install is pending.
func (m *MacGit) Install(ctx context.Context, out io.Writer, attended bool) error {
	if _, err := runNative(ctx, m.xcodeSelect, "--install"); err != nil {
		return fmt.Errorf("the Command Line Tools install didn't start: %w", err)
	}
	const finish = "finish it in the window on this Mac's screen, then run this command again"
	if !attended {
		return fmt.Errorf("%w: macOS was asked for the Command Line Tools; %s", ErrGitPending, finish)
	}
	_, _ = fmt.Fprintln(out, "Click Install in the window that macOS opened, and accept the license.\nDevEx goes on when the install is done. Press Ctrl+C to stop waiting.")
	reported := ""
	for waited := time.Duration(0); waited < m.patience; waited += m.poll {
		if err := m.sleep(ctx, m.poll); err != nil {
			return fmt.Errorf("%w, and DevEx stopped waiting for it; %s: %w", ErrGitPending, finish, err)
		}
		status := m.Check(ctx)
		if status.Path != "" {
			return nil
		}
		// The tools can be there and still need a person, such as for another license.
		if status.Install == "" && status.Reason != reported && ctx.Err() == nil {
			reported = status.Reason
			_, _ = fmt.Fprintf(out, "Still waiting: %s. In another terminal, %s.\n", status.Reason, status.Fix)
		}
	}
	return fmt.Errorf("%w after %s; %s", ErrGitPending, m.patience, finish)
}

func hasGit(developerDir string) bool {
	info, err := os.Stat(filepath.Join(developerDir, "usr", "bin", "git"))
	return err == nil && info.Mode().IsRegular()
}

func sameExecutable(a, b string) bool {
	first, err := os.Stat(a)
	if err != nil {
		return false
	}
	second, err := os.Stat(b)
	return err == nil && os.SameFile(first, second)
}
