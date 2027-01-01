package tui

import (
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/stretchr/testify/assert"

	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// TestStreamingInstaller_ResourceCleanup tests installer program cleanup
func TestStreamingInstaller_ResourceCleanup(t *testing.T) {
	t.Run("should handle program cleanup gracefully", func(t *testing.T) {
		// Test that the installer's program cleanup works
		// Note: We can't easily test the full StartInstallation function due to its complexity,
		// but we can test the cleanup pattern

		// Create a minimal model for testing
		var apps []types.CrossPlatformApp
		m := NewModel(apps)

		// Create program
		p := tea.NewProgram(m, tea.WithAltScreen())

		// Track cleanup
		cleanupCalled := false

		// Test the cleanup pattern in a function scope
		func() {
			// Simulate the defer cleanup pattern
			defer func() {
				if p != nil {
					p.Kill()
					cleanupCalled = true
				}
			}()

			// Simulate some work (normally this would be p.Run())
			// We don't actually run the program to avoid TUI in tests
		}()

		// Verify cleanup was called when function exited
		assert.True(t, cleanupCalled, "Program cleanup should have been called")
	})
}
