package testhelper

import (
	"github.com/jameswlane/devex/apps/cli/internal/log"
)

// SuppressLogs sets up log suppression for tests
// This should be called in BeforeEach blocks
func SuppressLogs() {
	// Initialize test logger that discards all output
	log.InitTestLogger()
}
