package setup

import "time"

// Setup constants for configuration and timeouts
const (
	// Plugin operation timeouts
	PluginInstallTimeout = 5 * time.Minute  // Plugin installation timeout - controls how long we wait for plugin installation to complete
	PluginVerifyTimeout  = 30 * time.Second // Per-plugin verification timeout for security validation (checksum/signature)

	// UI Configuration constants for terminal interface appearance
	ProgressBarWidth = 50  // Width of progress bars in terminal characters (fits in standard 80-column terminals)
	MaxErrorMessages = 100 // Maximum number of error messages to collect to prevent unbounded memory growth during installation failures

)

// FallbackThemes provides default themes when configuration loading fails
// These are the themes available for the 1.0 release and are used when:
// - Configuration files cannot be loaded
// - Network issues prevent theme discovery
// - User is in offline mode during setup
var FallbackThemes = []string{
	"Tokyo Night",  // Popular dark theme with blue/purple accents
	"Synthwave 84", // Retro cyberpunk theme with neon colors
}
