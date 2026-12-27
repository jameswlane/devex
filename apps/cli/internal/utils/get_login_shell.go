package utils

import (
	"bytes"
	"context"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/jameswlane/devex/apps/cli/internal/homeowner"
	"github.com/jameswlane/devex/apps/cli/internal/log"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

const loginShellLookupTimeout = 5 * time.Second

var (
	loginShellMu    sync.Mutex
	loginShellCache = map[string]string{}
)

// ResetLoginShellCacheForTesting clears the cached per-user login shell lookups.
func ResetLoginShellCacheForTesting() {
	loginShellMu.Lock()
	loginShellCache = map[string]string{}
	loginShellMu.Unlock()
}

// lookupUserLoginShell runs `printenv SHELL` as the invoking user with a short
// timeout. Keeping the bounded background lookup behind a package var keeps
// synchronous callers such as Bubble Tea views out of contextcheck chains.
var lookupUserLoginShell = func(username string) string {
	ctx, cancel := context.WithTimeout(context.Background(), loginShellLookupTimeout)
	defer cancel()
	var stdout, stderr bytes.Buffer
	err := homeowner.Run(ctx, homeowner.Command{
		Name: "printenv",
		Args: []string{"SHELL"},
	}, sdk.OperationIO{
		Stdout: &stdout,
		Stderr: &stderr,
	})
	if err != nil {
		log.Warn("Failed to determine invoking user's login shell", "user", username, "error", err, "stderr", strings.TrimSpace(stderr.String()))
		return ""
	}
	return strings.TrimSpace(stdout.String())
}

// GetLoginShell returns $SHELL normally, or under sudo the invoking user's
// login shell obtained by running `printenv SHELL` as that user. Results are
// cached per username because interactive views call it while rendering. On
// failure it logs a warning and returns "".
func GetLoginShell() string {
	user, err := homeowner.InvokingUser()
	if err != nil {
		log.Warn("Failed to resolve invoking user for login shell", "error", err)
		return ""
	}
	if user == nil {
		return os.Getenv("SHELL")
	}
	loginShellMu.Lock()
	if cached, ok := loginShellCache[user.Username]; ok {
		loginShellMu.Unlock()
		return cached
	}
	loginShellMu.Unlock()

	shell := lookupUserLoginShell(user.Username)

	loginShellMu.Lock()
	loginShellCache[user.Username] = shell
	loginShellMu.Unlock()
	return shell
}
