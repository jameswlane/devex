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
