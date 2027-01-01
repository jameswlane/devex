package setup

import (
	"path/filepath"
	"runtime"

	"github.com/jameswlane/devex/apps/cli/internal/shellrc"
	"github.com/jameswlane/devex/apps/cli/internal/utils"
)

// SupportedShells is the list of shells supported by DevEx.
var SupportedShells = supportedShells(runtime.GOOS)

func supportedShells(goos string) []string {
	shells := []string{"zsh", "bash", "fish"}
	if goos == "windows" {
		shells = append(shells, shellrc.PowerShell)
	}
	return shells
}

const powerShellHint = "Open a new PowerShell window to load your profile."

// DetectCurrentShell detects the user's login shell (resolving the invoking
// user's login shell under sudo), falling back to "bash" when empty, unknown,
// or unsupported.
func DetectCurrentShell() string {
	shellEnv := utils.GetLoginShell()
	if shellEnv == "" {
		return "bash"
	}

	base := filepath.Base(shellEnv)
	switch base {
	case "zsh", "bash", "fish":
		return base
	default:
		return "bash"
	}
}

// GetDefaultShellIndex returns the index of the detected current shell within the given shells list.
// If the detected shell is not found in the list, it returns the index of "bash", or 0 if neither is found.
func GetDefaultShellIndex(shells []string) int {
	current := DetectCurrentShell()
	for i, s := range shells {
		if s == current {
			return i
		}
	}
	for i, s := range shells {
		if s == "bash" {
			return i
		}
	}
	return 0
}
