package utils

import (
	"os"
	"runtime"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// GetHomeDir returns the home of the user DevEx acts for: under sudo, the user
// who ran it.
func GetHomeDir() (string, error) {
	// Windows has no sudo, and an elevated process keeps its user's profile.
	if runtime.GOOS == "windows" {
		return os.UserHomeDir()
	}
	identity, err := sdk.NewPrivilegeResolver().ResolveUser(nil)
	if err != nil {
		return "", err
	}
	return identity.HomeDir, nil
}
