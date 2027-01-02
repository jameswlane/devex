package winprereq

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/utils"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// gitForWindows is the package DevEx offers when Git is missing. It isn't in
// Prerequisites, which setup checks later: setup itself can't start without Git.
var gitForWindows = Prerequisite{Name: "Git for Windows", Kind: KindTool, Binary: "git", WingetID: "Git.Git"}

const gitDownload = "https://git-scm.com/downloads/win"

// winget exits with an HRESULT; see results.go in package-manager-winget.
const (
	hrAlreadyInstalled          uint32 = 0x8A150061
	hrInstallerAlreadyInstalled uint32 = 0x8A15010D
	hrInstallerCancelled        uint32 = 0x8A15010C
	hrElevationDeclined         uint32 = 0x800704C7
)

// Git gets Git for Windows with winget.
type Git struct {
	lookPath func(file string) (string, error)
	// dirs are the folders outside this process's PATH that can hold a Git.
	dirs func() []string
}

// NewGit returns the utils.GitProvider for Windows.
func NewGit() *Git {
	return &Git{lookPath: exec.LookPath, dirs: gitDirs}
}

// Check looks for Git on PATH, and then where an install puts it while this
// terminal was already open. Git found there joins the end of this process's
// PATH, so that everything DevEx runs finds it too.
func (g *Git) Check(ctx context.Context) utils.GitStatus {
	found, err := g.lookPath(gitForWindows.Binary)
	if err == nil {
		return utils.GitStatus{Path: found}
	}
	if errors.Is(err, exec.ErrDot) {
		// This one hides every other Git, and Go refuses to run it.
		return utils.GitStatus{Reason: "git can't run, because the current folder has a git program of its own", Fix: "go to another folder"}
	}
	var broken error
	for _, dir := range g.dirs() {
		found, err := exec.LookPath(filepath.Join(dir, "git"))
		if err != nil {
			continue
		}
		if _, err := utils.RunNative(ctx, found, "--version"); err != nil {
			broken = errors.Join(broken, err)
			continue
		}
		if err := os.Setenv("PATH", strings.TrimPrefix(os.Getenv("PATH")+string(os.PathListSeparator)+dir, string(os.PathListSeparator))); err != nil {
			return utils.GitStatus{Reason: fmt.Sprintf("git isn't on PATH (%v)", err), Fix: "open a new terminal"}
		}
		return utils.GitStatus{Path: found}
	}
	if broken != nil {
		return utils.GitStatus{
			Reason: fmt.Sprintf("git is installed but can't run (%v)", broken),
			Fix:    "repair it with the installer from " + gitDownload,
		}
	}
	if _, err := g.lookPath("winget"); err != nil {
		fix := fmt.Sprintf("install App Installer from the Microsoft Store and run '%s', or install Git from %s", gitForWindows.ManualStep(), gitDownload)
		for _, manager := range []struct{ binary, install string }{{"choco", "choco install git"}, {"scoop", "scoop install git"}} {
			if _, err := g.lookPath(manager.binary); err == nil {
				fix = fmt.Sprintf("run '%s'", manager.install)
				break
			}
		}
		return utils.GitStatus{Reason: "git is missing, and so is winget, which could install it", Fix: fix}
	}
	return utils.GitStatus{
		Reason:  "git is missing",
		Install: fmt.Sprintf("install Git for Windows with '%s'. This accepts winget's source and package agreements, and Windows can ask for administrator rights", gitForWindows.ManualStep()),
		Fix:     fmt.Sprintf("run '%s'", gitForWindows.ManualStep()),
	}
}

// Install runs winget and waits for it. Nobody can answer winget's own
// questions, so the consent the caller got also covers its agreements.
func (g *Git) Install(ctx context.Context, out io.Writer, _ bool) error {
	winget, err := g.lookPath("winget")
	if err != nil {
		return fmt.Errorf("winget is missing: %w", err)
	}
	_, _ = fmt.Fprintln(out, "Installing Git for Windows. If Windows asks for administrator rights, approve it to go on.")
	cmd := sdk.NewCommandContext(ctx, winget, "install", "--id", gitForWindows.WingetID, "--exact", "--source", "winget", "--no-upgrade",
		"--silent", "--accept-package-agreements", "--accept-source-agreements", "--disable-interactivity")
	err = runGitInstaller(cmd, out)
	if ctx.Err() != nil {
		return fmt.Errorf("DevEx stopped waiting for winget, so Git may not be installed yet: %w", ctx.Err())
	}
	return installResult(err)
}

// installResult explains how winget ended. A Git that winget already knows
// isn't a failure: the caller's next check says whether it can be used.
func installResult(err error) error {
	if err == nil {
		return nil
	}
	reason := "winget couldn't install Git for Windows"
	var exit sdk.NativeExitStatus
	if errors.As(err, &exit) {
		// Windows reports the HRESULT as an unsigned 32-bit value.
		switch uint32(int64(exit.ExitCode())) { //nolint:gosec // HRESULTs are 32-bit by definition
		case hrAlreadyInstalled, hrInstallerAlreadyInstalled:
			return nil
		case hrInstallerCancelled, hrElevationDeclined:
			reason = "the install of Git for Windows was cancelled, or the request for administrator rights was declined"
		}
	}
	return fmt.Errorf("%s. Run the command again, or install Git from %s.\nwinget: %w", reason, gitDownload, err)
}
