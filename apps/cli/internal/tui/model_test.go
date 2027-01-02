package tui

import (
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var _ = Describe("Model", func() {
	Describe("NewModel", func() {
		It("should initialize model with correct default values", func() {
			apps := createTestApps()
			model := NewModel(apps)

			// Verify initial state
			Expect(model.apps).To(Equal(apps))
			Expect(model.currentApp).To(Equal(0))
			Expect(model.status).To(Equal("Ready to install applications"))
			Expect(model.logs.Size()).To(Equal(0))
			Expect(model.width).To(Equal(0))
			Expect(model.height).To(Equal(0))
			Expect(model.ready).To(BeFalse())

			// Verify UI components are initialized
			Expect(model.progress).ToNot(BeNil())
			Expect(model.viewport).ToNot(BeNil())
		})
	})

	Describe("Init", func() {
		It("should return a command", func() {
			apps := createTestApps()
			model := NewModel(apps)

			cmd := model.Init()

			// Init returns a batch command, so we can't easily test the individual commands
			// Just verify that it doesn't panic and returns a command
			Expect(cmd).ToNot(BeNil())
		})
	})

	Describe("WindowSizeUpdate", func() {
		It("should update model dimensions and initialize viewport", func() {
			model := NewModel(createTestApps())

			// Send window size message
			msg := tea.WindowSizeMsg{Width: 100, Height: 50}
			updatedModel, cmd := model.Update(msg)

			// Verify model is updated correctly
			m := updatedModel.(*Model)
			Expect(m.width).To(Equal(100))
			Expect(m.height).To(Equal(50))
			Expect(m.ready).To(BeTrue())

			// Verify viewport dimensions (70% width, height - 6)
			Expect(m.viewport.Width()).To(Equal(66))  // int(100 * 0.7) - 4 = 66
			Expect(m.viewport.Height()).To(Equal(44)) // 50 - 6 = 44

			Expect(cmd).To(BeNil())
		})

		It("wraps a line that is wider than the log, also after the window changes", func() {
			model := NewModel(createTestApps())
			model.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
			warning := "macOS asks for an administrator to install Homebrew. Once you agree, stopping DevEx doesn't stop Apple's installer."
			model.Update(LogMsg{Message: warning, Level: "INFO", Timestamp: time.Now()})
			for _, width := range []int{120, 90} {
				model.Update(tea.WindowSizeMsg{Width: width, Height: 30})
				Expect(strings.Join(strings.Fields(strings.ReplaceAll(ansi.Strip(model.viewport.View()), "│", " ")), " ")).To(ContainSubstring(warning))
			}
		})

		It("should not panic when logging to a zero-sized terminal", func() {
			model := NewModel(createTestApps())

			Expect(func() {
				updatedModel, _ := model.Update(tea.WindowSizeMsg{Width: 0, Height: 0})
				model = updatedModel.(*Model)
				model.Update(LogMsg{Message: "installation output", Level: "INFO", Timestamp: time.Now()})
			}).NotTo(Panic())
		})
	})

	Describe("LogMessages", func() {
		It("should store and format log messages correctly", func() {
			model := NewModel(createTestApps())

			// Set ready state and initialize viewport properly
			model.ready = true
			model.width = 100
			model.height = 50

			// Initialize viewport with proper dimensions
			windowMsg := tea.WindowSizeMsg{Width: 100, Height: 50}
			updatedModel, _ := model.Update(windowMsg)
			model = updatedModel.(*Model)

			testLogs := []LogMsg{
				{Message: "First log message", Level: "INFO", Timestamp: time.Now()},
				{Message: "Second log message", Level: "WARN", Timestamp: time.Now()},
				{Message: "Third log message", Level: "ERROR", Timestamp: time.Now()},
			}

			// Send log messages
			for _, logMsg := range testLogs {
				updatedModel, cmd := model.Update(logMsg)
				model = updatedModel.(*Model)
				Expect(cmd).To(BeNil())
			}

			// Verify logs are stored
			Expect(model.logs.Size()).To(Equal(3))

			// Verify log formatting
			expectedLogs := make([]string, len(testLogs))
			for i, log := range testLogs {
				expectedLogs[i] = fmt.Sprintf("[%s] %s: %s",
					log.Timestamp.Format("15:04:05"),
					log.Level,
					log.Message)
			}

			actualLogs := model.logs.GetAll()
			Expect(actualLogs).To(Equal(expectedLogs))
		})
	})

	Describe("LogRotation", func() {
		It("should rotate logs when exceeding maxLogLines", func() {
			model := NewModel(createTestApps())
			model.ready = true

			// Initialize viewport with proper dimensions
			windowMsg := tea.WindowSizeMsg{Width: 100, Height: 50}
			updatedModel, _ := model.Update(windowMsg)
			model = updatedModel.(*Model)

			// Add more logs than maxLogLines
			for i := 0; i < maxLogLines+10; i++ {
				logMsg := LogMsg{
					Message:   fmt.Sprintf("Log message %d", i),
					Level:     "INFO",
					Timestamp: time.Now(),
				}
				updatedModel, _ := model.Update(logMsg)
				model = updatedModel.(*Model)
			}

			// Verify log rotation occurred (circular buffer should be at capacity)
			Expect(model.logs.Size()).To(Equal(maxLogLines))

			// Get all logs from circular buffer
			allLogs := model.logs.GetAll()

			// Verify the oldest logs were removed (should start from log 10)
			firstLogMessage := allLogs[0]
			Expect(firstLogMessage).To(ContainSubstring("Log message 10"))

			// Verify the newest logs are retained
			lastLogMessage := allLogs[len(allLogs)-1]
			Expect(lastLogMessage).To(ContainSubstring(fmt.Sprintf("Log message %d", maxLogLines+9)))
		})
	})

	Describe("App Completion", func() {
		It("should handle successful app completion", func() {
			apps := createTestApps()
			model := NewModel(apps)

			// Test successful app completion
			successMsg := AppCompleteMsg{
				AppName: "test-app-1",
				Error:   nil,
			}

			updatedModel, cmd := model.Update(successMsg)
			m := updatedModel.(*Model)

			Expect(m.status).To(Equal("Successfully installed test-app-1"))
			Expect(m.completedApps).To(Equal(int64(1))) // Use atomic counter
			Expect(cmd).To(BeNil())                     // No command returned in new architecture
		})

		It("should handle failed app completion", func() {
			apps := createTestApps()
			model := NewModel(apps)

			// Complete one app first to set up state
			successMsg := AppCompleteMsg{
				AppName: "test-app-1",
				Error:   nil,
			}
			updatedModel, _ := model.Update(successMsg)
			m := updatedModel.(*Model)

			// Test failed app completion
			errorMsg := AppCompleteMsg{
				AppName: "test-app-2",
				Error:   fmt.Errorf("installation failed"),
			}

			updatedModel, _ = m.Update(errorMsg)
			m = updatedModel.(*Model)

			Expect(m.status).To(ContainSubstring("Error installing test-app-2"))
			Expect(m.status).To(ContainSubstring("installation failed"))
			Expect(m.completedApps).To(Equal(int64(2))) // Counter still increments on error
		})
	})

	Describe("All Apps Completed", func() {
		It("does not overwrite an earlier or final failure with success", func() {
			apps := createTestApps()[:2]
			for _, index := range []int{0, 1} {
				model := NewModel(apps)
				for i, app := range apps {
					msg := AppCompleteMsg{AppName: app.Name}
					if i == index {
						msg.Error = fmt.Errorf("update failed")
					}
					model.Update(msg)
				}
				Expect(model.status).To(ContainSubstring("failed"))
			}
		})
		It("should handle completion of all apps", func() {
			apps := createTestApps()
			model := NewModel(apps)

			// Complete all apps
			for i := 0; i < len(apps); i++ {
				successMsg := AppCompleteMsg{
					AppName: apps[i].Name,
					Error:   nil,
				}
				updatedModel, _ := model.Update(successMsg)
				model = updatedModel.(*Model)
			}

			// Verify completion status
			Expect(model.status).To(Equal("All applications installed successfully!"))
			Expect(model.completedApps).To(Equal(int64(len(apps)))) // Use atomic counter
		})
	})

	Describe("Keyboard Handling", func() {
		It("should quit on ESC key", func() {
			model := NewModel(createTestApps())
			keyMsg := tea.KeyPressMsg{Code: tea.KeyEsc}

			_, cmd := model.Update(keyMsg)

			// For quit operations, we expect a quit command
			Expect(cmd).ToNot(BeNil())
		})

		It("should quit on Ctrl+C", func() {
			model := NewModel(createTestApps())
			keyMsg := tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}

			_, cmd := model.Update(keyMsg)

			// For quit operations, we expect a quit command
			Expect(cmd).ToNot(BeNil())
		})

		It("should quit on q key", func() {
			model := NewModel(createTestApps())
			keyMsg := tea.KeyPressMsg{Code: 'q', Text: "q"}

			_, cmd := model.Update(keyMsg)

			// For quit operations, we expect a quit command
			Expect(cmd).ToNot(BeNil())
		})
	})

	Describe("View Rendering", func() {
		It("should render the correct view", func() {
			model := NewModel(createTestApps())
			model.ready = true
			model.width = 100
			model.height = 50

			// Initialize viewport with proper dimensions
			windowMsg := tea.WindowSizeMsg{Width: 100, Height: 50}
			updatedModel, _ := model.Update(windowMsg)
			model = updatedModel.(*Model)

			view := model.View().Content

			// Basic checks that view contains expected elements
			Expect(view).To(ContainSubstring("DevEx Application"))
			Expect(view).To(ContainSubstring("Ready to install"))
			Expect(view).To(ContainSubstring("applications"))
			Expect(lipgloss.Width(view)).To(Equal(100))
			Expect(lipgloss.Height(view)).To(Equal(50))
		})
	})

	Describe("Progress Calculation", func() {
		It("should calculate progress correctly", func() {
			apps := createTestApps()
			model := NewModel(apps)

			// Initially no progress
			Expect(model.progress.Percent()).To(Equal(float64(0)))

			// Complete one app
			successMsg := AppCompleteMsg{
				AppName: "test-app-1",
				Error:   nil,
			}
			updatedModel, _ := model.Update(successMsg)
			model = updatedModel.(*Model)

			// Progress should be updated (1/3 = ~0.33)
			expectedProgress := float64(1) / float64(len(apps))
			Expect(model.progress.Percent()).To(BeNumerically("~", expectedProgress, 0.01))

			// Complete remaining apps
			for i := 1; i < len(apps); i++ {
				successMsg := AppCompleteMsg{
					AppName: apps[i].Name,
					Error:   nil,
				}
				updatedModel, _ := model.Update(successMsg)
				model = updatedModel.(*Model)
			}

			// Progress should be 100%
			Expect(model.progress.Percent()).To(Equal(float64(1)))
		})
	})
})

// Helper function to create test apps
func createTestApps() []types.CrossPlatformApp {
	return []types.CrossPlatformApp{
		{Name: "test-app-1", Description: "Test App 1"},
		{Name: "test-app-2", Description: "Test App 2"},
		{Name: "test-app-3", Description: "Test App 3"},
	}
}
