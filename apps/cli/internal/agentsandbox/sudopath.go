package agentsandbox

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/jameswlane/devex/apps/cli/internal/agentapply"
	"github.com/jameswlane/devex/apps/cli/internal/homeowner"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

const userMayTimeout = 5 * time.Second

// userBinDirs lists the folders in home that agent installers, mise, pnpm and
// npm put commands in.
func userBinDirs(home string) []string {
	getenv := sdk.EnvForHome(home)
	pnpm := agentapply.PNPMHomeDir(runtime.GOOS, getenv, home, "")
	return []string{
		filepath.Join(home, ".local", "bin"),
		filepath.Join(home, "bin"),
		filepath.Join(home, ".opencode", "bin"),
		filepath.Join(home, ".kimi-code", "bin"),
		filepath.Join(agentapply.MiseDataDir(runtime.GOOS, getenv, home), "shims"),
		// pnpm 11 links global commands into bin, pnpm 10 into the folder itself.
		filepath.Join(pnpm, "bin"),
		pnpm,
		filepath.Join(home, ".npm-global", "bin"),
	}
}

// SudoPATH is PATH with the bin folders of the user behind sudo, which sudo's
// secure_path leaves out. They go first, where shells and installers put them. If
// PATH already has a folder from home, sudo kept the user's own order, so the
// missing ones go last.
func SudoPATH(home string) string {
	entries := filepath.SplitList(os.Getenv("PATH"))
	keptByUser := slices.ContainsFunc(entries, func(dir string) bool {
		rel, err := filepath.Rel(home, dir)
		return err == nil && rel != "." && filepath.IsLocal(rel)
	})
	missing := slices.DeleteFunc(userBinDirs(home), func(dir string) bool { return slices.Contains(entries, dir) })
	if keptByUser {
		entries = append(entries, missing...)
	} else {
		entries = append(missing, entries...)
	}
	return strings.Join(entries, string(os.PathListSeparator))
}

// UserMay reports whether the user behind sudo passes a test, such as -r, on
// every path. Root passes nearly all of them, so it asks as the user. Without
// sudo, or when it can't ask, it returns true.
func UserMay(test string, paths ...string) bool {
	user, err := homeowner.InvokingUser()
	if err != nil || user == nil {
		return true
	}
	ctx, cancel := context.WithTimeout(context.Background(), userMayTimeout)
	defer cancel()
	script := "for path do test " + test + ` "$path" || exit 1; done`
	err = homeowner.Run(ctx, homeowner.Command{Name: "/bin/sh", Args: append([]string{"-c", script, "sh"}, paths...)}, sdk.OperationIO{
		Stdout: io.Discard,
		Stderr: io.Discard,
	})
	var exitErr *exec.ExitError
	return !errors.As(err, &exitErr) || !exitErr.Exited()
}
