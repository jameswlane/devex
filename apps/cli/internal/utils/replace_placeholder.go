package utils

import (
	"os"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// ExpandUserPlaceholders expands account variables from a resolved privilege plan,
// so elevated callers cannot substitute root's HOME into user configuration.
func ExpandUserPlaceholders(input string, identity sdk.UserIdentity) string {
	return os.Expand(input, func(key string) string {
		switch key {
		case "HOME":
			return identity.HomeDir
		case "USER", "LOGNAME":
			return identity.Username
		default:
			return os.Getenv(key)
		}
	})
}
