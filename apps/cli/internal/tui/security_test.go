package tui

import (
	"context"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/stretchr/testify/assert"
)

func TestStreamingInstaller_ContextCancellation(t *testing.T) {
	// Create cancellable context
	ctx, cancel := context.WithCancel(context.Background())

	// Create installer with cancellable context
	installer := createTestInstallerWithContext(t, ctx)

	// Cancel the context
	cancel()

	// Verify context is cancelled
	select {
	case <-installer.ctx.Done():
		assert.Equal(t, context.Canceled, installer.ctx.Err())
	default:
		t.Fatal("Context should be cancelled")
	}
}

func TestStreamingInstaller_ContextTimeout(t *testing.T) {
	// Create context with very short timeout
	ctx, cancel := context.WithTimeout(context.Background(), 1*time.Millisecond)
	defer cancel()

	// Create installer with timeout context
	installer := createTestInstallerWithContext(t, ctx)

	// Block until the deadline fires; the timer closes Done from its own
	// goroutine, so a sleep followed by a non-blocking check is racy.
	select {
	case <-installer.ctx.Done():
		assert.Equal(t, context.DeadlineExceeded, installer.ctx.Err())
	case <-time.After(5 * time.Second):
		t.Fatal("Context should have timed out")
	}
}

// Helper functions

func createTestInstallerWithContext(t *testing.T, ctx context.Context) *StreamingInstaller {
	t.Helper()

	program := tea.NewProgram(nil)
	mockRepo := &struct{ types.Repository }{} // Empty mock for security tests

	settings := config.CrossPlatformSettings{
		HomeDir: "/tmp/test-devex",
		Verbose: false,
	}

	return NewStreamingInstaller(program, mockRepo, ctx, settings)
}
