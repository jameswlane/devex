package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/types"
	"golang.org/x/term"
)

// ErrSudoAuthorization identifies failures that must never trigger an install fallback.
var ErrSudoAuthorization = errors.New("sudo authorization expired; run `sudo -v` and retry")

// NeedsElevation reports whether selected installation work requires system access.
func NeedsElevation(apps []types.CrossPlatformApp) bool {
	for _, app := range apps {
		opt := app.SelectedOption()
		switch opt.Provider {
		case "apt", "dnf", "yum", "pacman", "zypper", "apk", "emerge", "eopkg", "snap", "xbps", "deb", "rpm":
			return true
		case "curlpipe":
			if curlpipeNeedsSudo(opt) {
				return true
			}
		}
		if strings.Contains(opt.InstallCommand(), "sudo ") {
			return true
		}
		for _, hook := range append(append([]types.InstallCommand{}, opt.Hooks.PreInstall...), opt.Hooks.PostInstall...) {
			if strings.Contains(hook.Command+hook.Shell, "sudo ") || hook.Scope == "system" {
				return true
			}
		}
	}
	return false
}

// curlpipeNeedsSudo reports whether a curlpipe install runs the whole plugin
// through `sudo -n`. The plugin declares system privilege unless the request
// asks for user scope, and the CLI sends only the option's scope, so the CLI
// must establish sudo credentials first or the plugin fails without a password
// prompt. Hook-driven options never run the plugin; the hook checks decide.
// macOS elevates with its own native prompt and Windows does not use sudo.
func curlpipeNeedsSudo(opt types.InstallOption) bool {
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		return false
	}
	return opt.Scope != "user" && !opt.IsHookDrivenCurlpipe()
}

// AuthorizeInstallation must run with the foreground terminal, before starting a TUI.
// Automation never prompts and requires credentials to have been established already.
func AuthorizeInstallation(ctx context.Context, apps []types.CrossPlatformApp, interactive bool) error {
	if os.Geteuid() == 0 || !NeedsElevation(apps) {
		return nil
	}
	return authorizeSudo(ctx, interactive)
}

func authorizeSudo(ctx context.Context, interactive bool) error {
	if interactive && term.IsTerminal(int(os.Stdin.Fd())) {
		return runSudoProbe(ctx, os.Stderr, "-v")
	}
	// `sudo -n -v` proves cached credentials, but under sudo's verifypw=all
	// default it fails for a NOPASSWD user when another sudoers entry needs
	// a password (openSUSE's `ALL ALL=(ALL) ALL`). Plugins run `sudo -n CMD`,
	// so `sudo -n true` succeeding is enough too.
	if runSudoProbe(ctx, io.Discard, "-n", "-v") == nil {
		return nil
	}
	return runSudoProbe(ctx, os.Stderr, "-n", "true")
}

func runSudoProbe(ctx context.Context, stderr io.Writer, args ...string) error {
	cmd := exec.CommandContext(ctx, "sudo", args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("sudo authorization failed or cancelled: %w: %w", ErrSudoAuthorization, err)
	}
	return nil
}
