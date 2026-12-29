// Package interaction shares command interaction policy without depending on a UI.
package interaction

import (
	"os"

	"github.com/spf13/viper"
)

// BindEnvironment binds the non-interactive setting to its environment
// variables. It writes to the global viper, so call it only during startup,
// before any goroutine reads configuration.
func BindEnvironment() {
	_ = viper.BindEnv("non-interactive", "DEVEX_NONINTERACTIVE", "DEVEX_NON_INTERACTIVE")
}

// IsInteractiveMode preserves guided setup's opt-out and CI detection semantics.
// Viper resolves flags, environment values, and config before CI detection. It
// changes nothing, so several goroutines may call it at once. The environment
// variables count only after BindEnvironment.
func IsInteractiveMode() bool {
	if viper.GetBool("non-interactive") {
		return false
	}
	return os.Getenv("CI") == "" && os.Getenv("GITHUB_ACTIONS") == "" && os.Getenv("GITLAB_CI") == "" && os.Getenv("TERM") != "dumb"
}
