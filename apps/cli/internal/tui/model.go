package tui

import (
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"charm.land/bubbles/v2/progress"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

const maxLogLines = 1000 // Maximum number of log lines to keep in memory

// CircularBuffer implements an efficient circular buffer for log storage
// PERFORMANCE: Avoids memory allocations during log rotation
type CircularBuffer struct {
	buffer []string
	head   int
	size   int
	cap    int
}

// NewCircularBuffer creates a new circular buffer with the specified capacity
func NewCircularBuffer(capacity int) *CircularBuffer {
	return &CircularBuffer{
		buffer: make([]string, capacity),
		head:   0,
		size:   0,
		cap:    capacity,
	}
}

// Add adds a new log entry to the circular buffer
func (cb *CircularBuffer) Add(log string) {
	cb.buffer[cb.head] = log
	cb.head = (cb.head + 1) % cb.cap
	if cb.size < cb.cap {
		cb.size++
	}
}

// GetAll returns all log entries in chronological order
func (cb *CircularBuffer) GetAll() []string {
	if cb.size == 0 {
		return nil
	}

	result := make([]string, cb.size)
	if cb.size < cb.cap {
		// Buffer not full yet, data is at the beginning
		copy(result, cb.buffer[:cb.size])
	} else {
		// Buffer is full, data wraps around
		tailSize := cb.cap - cb.head
		copy(result, cb.buffer[cb.head:])
		copy(result[tailSize:], cb.buffer[:cb.head])
	}
	return result
}

// Size returns the current number of entries in the buffer
func (cb *CircularBuffer) Size() int {
	return cb.size
}

// Model represents the main TUI state for the split-pane installation interface.
// It manages the installation progress display (left pane) and real-time command
// output streaming (right pane), along with user input handling for password prompts.
type Model struct {
	// UI Components
	progress progress.Model
	viewport viewport.Model

	// Application state
	apps          []types.CrossPlatformApp
	currentApp    int
	activeApps    map[string]int
	completedApps int64 // Atomic counter for completed apps to prevent race conditions
	status        string
	failedApps    int
	restartApp    string
	logs          *CircularBuffer // PERFORMANCE: Use circular buffer for efficient log storage
	appStatus     sync.Map        // SECURITY: Thread-safe map for concurrent app status tracking

	// Installation state
	startTime time.Time // Track installation start time

	// Layout
	width  int
	height int
	ready  bool
}

// LogMsg represents a timestamped log message that will be displayed
// in the terminal output viewport of the TUI.
type LogMsg struct {
	Message   string
	Timestamp time.Time
	Level     string
}

// AppStartedMsg indicates that an application installation has started
type AppStartedMsg struct {
	AppName  string
	AppIndex int
}

// AppCompleteMsg indicates that an application installation has completed,
// either successfully or with an error.
type AppCompleteMsg struct {
	Restart bool
	Updated bool
	Skipped bool
	AppName string
	Error   error
}

// NewModel creates and initializes a new TUI model with the provided list of
// applications to install. It sets up the progress bar, text input, and viewport
// components with appropriate styling and buffer sizes.
func NewModel(apps []types.CrossPlatformApp) *Model {
	// Initialize progress bar
	prog := progress.New(progress.WithDefaultBlend())
	prog.SetWidth(25)

	// Initialize viewport for logs
	vp := viewport.New()
	vp.Style = lipgloss.NewStyle().
		BorderStyle(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("62"))

	return &Model{
		progress:      prog,
		viewport:      vp,
		apps:          apps,
		currentApp:    0,
		completedApps: 0,
		status:        "Ready to install applications",
		logs:          NewCircularBuffer(maxLogLines), // PERFORMANCE: Use circular buffer
		appStatus:     sync.Map{},                     // SECURITY: Thread-safe concurrent map
		startTime:     time.Now(),                     // Track when installation starts
	}
}

// showLogs fills the log pane, whose lines would otherwise end at its edge.
func (m *Model) showLogs() {
	lines := m.logs.GetAll()
	if width := m.viewport.Width() - m.viewport.Style.GetHorizontalFrameSize(); width > 0 {
		for i, line := range lines {
			if len(line) > width {
				lines[i] = ansi.Wrap(line, width, "")
			}
		}
	}
	m.viewport.SetContent(strings.Join(lines, "\n"))
	if m.ready && len(lines) > 0 {
		m.viewport.GotoBottom()
	}
}

// Init initializes the Bubble Tea model and returns the initial commands to start the TUI.
// This method is called once when the Bubble Tea program starts.
func (m *Model) Init() tea.Cmd {
	return m.startInstallation()
}

// Update handles incoming Bubble Tea messages and updates the model state accordingly.
// It processes window resize events, keyboard input, log messages,
// and application completion notifications.
func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmd tea.Cmd
	var cmds []tea.Cmd

	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height

		// Update viewport size: 70% width and, below the title, the height that
		// the pane's border and padding leave.
		m.viewport.SetWidth(max(int(float64(msg.Width)*0.7)-4, m.viewport.Style.GetHorizontalFrameSize()))
		m.viewport.SetHeight(max(msg.Height-6, m.viewport.Style.GetVerticalFrameSize()))

		m.ready = true
		m.showLogs() // wrapped to the new width
		return m, nil

	case tea.KeyPressMsg:
		switch msg.String() {
		case "ctrl+c", "q", "esc":
			return m, tea.Quit
		}

	case LogMsg:
		// Add log message to viewport using efficient circular buffer
		logLine := fmt.Sprintf("[%s] %s: %s",
			msg.Timestamp.Format("15:04:05"),
			msg.Level,
			msg.Message)

		// PERFORMANCE: Use circular buffer for efficient log storage (no more slice reallocations)
		m.logs.Add(logLine)

		m.showLogs()

	case AppStartedMsg:
		// All lane events are reduced on this event loop.
		if m.activeApps == nil {
			m.activeApps = make(map[string]int)
		}
		m.activeApps[msg.AppName] = msg.AppIndex
		// App installation started - update current app display
		m.currentApp = msg.AppIndex
		m.status = fmt.Sprintf("Installing %s...", msg.AppName)

	case AppCompleteMsg:
		// App installation completed
		delete(m.activeApps, msg.AppName)
		for i, app := range m.apps {
			if _, active := m.activeApps[app.Name]; active {
				m.currentApp = i
				break
			}
		}
		// SECURITY: Prevent double-counting using thread-safe sync.Map
		if _, alreadyProcessed := m.appStatus.LoadOrStore(msg.AppName, true); alreadyProcessed {
			// App already processed, ignore duplicate message
			break
		}

		m.completeStatus(msg)

		// Count completed apps by iterating over the sync.Map
		completed := int64(0)
		m.appStatus.Range(func(key, value interface{}) bool {
			completed++
			return true
		})

		// Store the count atomically for thread-safe access
		atomic.StoreInt64(&m.completedApps, completed)

		// Update progress model internal state for tests
		if len(m.apps) > 0 {
			currentProgress := float64(completed) / float64(len(m.apps))
			m.progress.SetPercent(currentProgress)
		}

		if int(completed) >= len(m.apps) {
			switch {
			case msg.Error != nil: // Keep the failure and its cause visible.
			case m.failedApps > 0:
				m.status = fmt.Sprintf("%d application(s) failed", m.failedApps)
			case m.restartApp != "":
				m.status = RestartMessage(m.restartApp)
			case !msg.Updated && !msg.Skipped:
				m.status = "All applications installed successfully!"
			}
			m.currentApp = len(m.apps) // Hide current app display
		}

	case progress.FrameMsg:
		m.progress, cmd = m.progress.Update(msg)
		cmds = append(cmds, cmd)
	}

	// Update viewport
	m.viewport, cmd = m.viewport.Update(msg)
	cmds = append(cmds, cmd)

	return m, tea.Batch(cmds...)
}

// View shows the rendered screen in the terminal's alternate buffer.
func (m *Model) View() tea.View {
	view := tea.NewView(m.render())
	view.AltScreen = true
	return view
}

// render returns the complete TUI interface with a 30/70 split layout.
// The left pane shows installation progress and status, while the right pane
// displays real-time terminal output from installation commands.
func (m *Model) render() string {
	if !m.ready {
		return "Initializing..."
	}

	// Calculate layout dimensions
	leftWidth := int(float64(m.width) * 0.3)
	rightWidth := int(float64(m.width) * 0.7)

	// Left pane content
	leftContent := m.renderLeftPane(leftWidth)

	// Right pane content
	rightContent := m.renderRightPane(rightWidth)

	// Combine panes
	return lipgloss.JoinHorizontal(
		lipgloss.Top,
		leftContent,
		rightContent,
	)
}

// renderLeftPane renders the status/progress pane
func (m *Model) renderLeftPane(width int) string {
	// Calculate available content height (accounting for border and padding)
	// Border takes 2 lines (top + bottom), padding takes 2 lines (top + bottom)
	availableHeight := m.height - 4

	leftStyle := lipgloss.NewStyle().
		Width(width).
		Height(m.height).
		BorderStyle(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("63")).
		Padding(1)

	var content strings.Builder
	lineCount := 0
	maxLines := availableHeight

	// Helper function to add content with line counting
	addLine := func(text string) bool {
		if lineCount >= maxLines {
			return false
		}
		content.WriteString(text)
		content.WriteString("\n")
		lineCount++
		return true
	}

	// Title
	if !addLine(lipgloss.NewStyle().
		Bold(true).
		Foreground(lipgloss.Color("212")).
		Render("DevEx Application Installer")) {
		return leftStyle.Render(content.String())
	}
	if !addLine("") {
		return leftStyle.Render(content.String())
	}

	// Current status
	if !addLine(lipgloss.NewStyle().
		Foreground(lipgloss.Color("246")).
		Render("Status:")) {
		return leftStyle.Render(content.String())
	}
	if !addLine(m.status) {
		return leftStyle.Render(content.String())
	}
	if !addLine("") {
		return leftStyle.Render(content.String())
	}

	// Progress
	if len(m.apps) > 0 {
		// Use atomic counter for thread-safe progress tracking
		completed := atomic.LoadInt64(&m.completedApps)
		currentProgress := float64(completed) / float64(len(m.apps))
		progressView := m.progress.ViewAs(currentProgress)

		if !addLine(lipgloss.NewStyle().
			Foreground(lipgloss.Color("246")).
			Render("Progress:")) {
			return leftStyle.Render(content.String())
		}
		if !addLine(progressView) {
			return leftStyle.Render(content.String())
		}
		if !addLine(fmt.Sprintf("%d/%d apps", completed, len(m.apps))) {
			return leftStyle.Render(content.String())
		}
		if !addLine("") {
			return leftStyle.Render(content.String())
		}
	}

	// Display both lanes in input order for stable progress rendering.
	for _, app := range m.apps {
		if _, active := m.activeApps[app.Name]; active {
			if !addLine("Installing: " + app.Name) {
				return leftStyle.Render(content.String())
			}
		}
	}

	// Current app detailed information
	if m.currentApp < len(m.apps) && lineCount < maxLines-5 { // Keep some buffer space
		app := m.apps[m.currentApp]
		appDetails := m.getAppDetails(app)

		// App Name and Category
		if !addLine(lipgloss.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color("212")).
			Render(fmt.Sprintf("📦 %s", appDetails.Name))) {
			return leftStyle.Render(content.String())
		}

		if appDetails.Category != "" {
			if !addLine(lipgloss.NewStyle().
				Foreground(lipgloss.Color("246")).
				Italic(true).
				Render(fmt.Sprintf("Category: %s", appDetails.Category))) {
				return leftStyle.Render(content.String())
			}
		}

		// Description (truncate if too long)
		description := appDetails.Description
		if len(description) > 100 {
			description = description[:97] + "..."
		}
		if !addLine(description) {
			return leftStyle.Render(content.String())
		}
		if !addLine("") {
			return leftStyle.Render(content.String())
		}

		// Installation Details Section (show only essential info to save space)
		if lineCount < maxLines-3 {
			if !addLine(lipgloss.NewStyle().
				Bold(true).
				Foreground(lipgloss.Color("214")).
				Render("🔧 Installation")) {
				return leftStyle.Render(content.String())
			}

			// Installation method / channel with icon
			methodIcon := getMethodIcon(appDetails.InstallMethod)
			channelLabel := appDetails.Channel
			if channelLabel == "" {
				channelLabel = appDetails.InstallMethod
			}
			if appDetails.OfficialSupport {
				channelLabel += " (official)"
			}
			if !addLine(lipgloss.NewStyle().
				Foreground(lipgloss.Color("246")).
				Render(fmt.Sprintf("Channel: %s %s", methodIcon, channelLabel))) {
				return leftStyle.Render(content.String())
			}

			// Show size if we have space
			if lineCount < maxLines-2 {
				if !addLine(lipgloss.NewStyle().
					Foreground(lipgloss.Color("246")).
					Render(fmt.Sprintf("Size: %s", appDetails.EstimatedSize))) {
					return leftStyle.Render(content.String())
				}
			}

			if !addLine("") {
				return leftStyle.Render(content.String())
			}
		}

		// Show dependencies only if critical and we have space
		if len(appDetails.Dependencies) > 0 && lineCount < maxLines-3 {
			if !addLine(lipgloss.NewStyle().
				Bold(true).
				Foreground(lipgloss.Color("214")).
				Render(fmt.Sprintf("📋 Deps (%d)", len(appDetails.Dependencies)))) {
				return leftStyle.Render(content.String())
			}
			// Show max 2 dependencies to save space
			for i, dep := range appDetails.Dependencies {
				if i >= 2 {
					break
				}
				if !addLine(lipgloss.NewStyle().
					Foreground(lipgloss.Color("246")).
					Render(fmt.Sprintf("• %s", dep))) {
					return leftStyle.Render(content.String())
				}
			}
			if !addLine("") {
				return leftStyle.Render(content.String())
			}
		}

		// Show timing if we have space
		if !m.startTime.IsZero() && lineCount < maxLines-2 {
			elapsed := time.Since(m.startTime)
			if !addLine(lipgloss.NewStyle().
				Foreground(lipgloss.Color("246")).
				Render(fmt.Sprintf("⏱️  Elapsed: %s", formatDuration(elapsed)))) {
				return leftStyle.Render(content.String())
			}
		}
	}

	// Fill remaining space with empty lines to prevent content jumping
	for lineCount < maxLines {
		content.WriteString("\n")
		lineCount++
	}

	return leftStyle.Render(strings.TrimRight(content.String(), "\n"))
}

// getAppDetails extracts detailed information about an app for display
func (m *Model) getAppDetails(app types.CrossPlatformApp) AppDisplayInfo {
	opt := app.SelectedOption()

	return AppDisplayInfo{
		Name:            app.Name,
		Description:     app.Description,
		Category:        app.Category,
		Channel:         opt.OptionID(),
		InstallMethod:   opt.Provider,
		OfficialSupport: opt.Official,
		Dependencies:    opt.DependsOn,
		Conflicts:       app.Conflicts,
		EstimatedSize:   estimateAppSize(app),
		EstimatedTime:   estimateInstallTime(opt.Provider),
		InstallLocation: getInstallLocation(opt),
	}
}

// AppDisplayInfo holds all the information we want to display about an app
type AppDisplayInfo struct {
	Name            string
	Description     string
	Category        string
	Channel         string
	InstallMethod   string
	OfficialSupport bool
	Dependencies    []string
	Conflicts       []string
	EstimatedSize   string
	EstimatedTime   time.Duration
	InstallLocation string
}

// estimateAppSize provides a rough estimate of app installation size using simple heuristics
func estimateAppSize(app types.CrossPlatformApp) string {
	// Use simple heuristics similar to the performance analyzer's known sizes
	knownSizes := map[string]string{
		"docker":         "~450MB",
		"homebrew":       "~160MB",
		"docker-compose": "~50MB",
		"node":           "~80MB",
		"nodejs":         "~80MB",
		"python":         "~100MB",
		"rust":           "~250MB",
		"go":             "~350MB",
		"java":           "~180MB",
		"vscode":         "~350MB",
		"chrome":         "~200MB",
		"firefox":        "~150MB",
		"postgresql":     "~150MB",
		"mysql":          "~450MB",
		"mongodb":        "~250MB",
		"redis":          "~50MB",
		"nginx":          "~30MB",
		"apache2":        "~50MB",
		"git":            "~20MB",
		"vim":            "~15MB",
		"emacs":          "~50MB",
		"curl":           "~5MB",
		"wget":           "~3MB",
		"zsh":            "~10MB",
		"fish":           "~15MB",
		"tmux":           "~5MB",
	}

	appNameLower := strings.ToLower(app.Name)
	if size, exists := knownSizes[appNameLower]; exists {
		return size
	}

	// Check for partial matches
	for knownApp, size := range knownSizes {
		if strings.Contains(appNameLower, knownApp) || strings.Contains(knownApp, appNameLower) {
			return size
		}
	}

	opt := app.SelectedOption()

	// Size estimates based on installation method
	switch opt.Provider {
	case "snap":
		return "~50-200MB"
	case "flatpak":
		return "~100-500MB"
	case "apt", "dnf", "pacman":
		if strings.Contains(strings.ToLower(app.Category), "development") {
			return "~20-100MB"
		}
		return "~5-50MB"
	case "brew":
		return "~10-100MB"
	case "curlpipe", "mise":
		return "~1-20MB"
	default:
		return "~50MB"
	}
}

// estimateInstallTime provides rough time estimates based on installation method and app type
func estimateInstallTime(method string) time.Duration {
	switch method {
	case "apt", "dnf", "pacman":
		return 30 * time.Second
	case "snap":
		return 60 * time.Second
	case "flatpak":
		return 90 * time.Second
	case "brew":
		return 45 * time.Second
	case "curlpipe":
		return 20 * time.Second
	case "mise":
		return 60 * time.Second // Language installations can take longer
	case "docker":
		return 120 * time.Second // Docker installs can be lengthy
	default:
		return 30 * time.Second
	}
}

// getInstallLocation determines where the app will be installed
func getInstallLocation(opt types.InstallOption) string {
	if dest, _ := opt.Config["destination"].(string); dest != "" {
		return dest
	}

	switch opt.Provider {
	case "apt", "dnf", "pacman":
		return "/usr/bin"
	case "snap":
		return "/snap/bin"
	case "flatpak":
		return "~/.local/share/flatpak"
	case "brew":
		return "/opt/homebrew/bin"
	case "curlpipe":
		return "~/.local/bin"
	case "mise":
		return "~/.local/share/mise"
	default:
		return "System default"
	}
}

// getMethodIcon returns an icon for the installation method
func getMethodIcon(method string) string {
	switch method {
	case "apt", "dnf", "pacman", "zypper":
		return "📦"
	case "snap":
		return "🫰"
	case "flatpak":
		return "📱"
	case "brew":
		return "🍺"
	case "curlpipe":
		return "⬇️"
	case "mise":
		return "🔧"
	case "docker":
		return "🐳"
	case "pip", "pip3":
		return "🐍"
	case "npm", "yarn", "pnpm":
		return "📦"
	case "cargo":
		return "🦀"
	case "go":
		return "🐹"
	default:
		return "⚙️"
	}
}

// formatDuration formats a duration in a human-readable way
func formatDuration(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%.0fs", d.Seconds())
	}
	if d < time.Hour {
		minutes := int(d.Minutes())
		seconds := int(d.Seconds()) % 60
		if seconds == 0 {
			return fmt.Sprintf("%dm", minutes)
		}
		return fmt.Sprintf("%dm %ds", minutes, seconds)
	}
	hours := int(d.Hours())
	minutes := int(d.Minutes()) % 60
	if minutes == 0 {
		return fmt.Sprintf("%dh", hours)
	}
	return fmt.Sprintf("%dh %dm", hours, minutes)
}

// renderRightPane renders the terminal output pane
func (m *Model) renderRightPane(width int) string {
	rightStyle := lipgloss.NewStyle().
		Width(width).
		Height(m.height).
		BorderStyle(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("62")).
		Padding(1)

	var content strings.Builder

	// Title
	content.WriteString(lipgloss.NewStyle().
		Bold(true).
		Foreground(lipgloss.Color("212")).
		Render("Terminal Output"))
	content.WriteString("\n\n")

	// Viewport with logs
	content.WriteString(m.viewport.View())

	return rightStyle.Render(content.String())
}

// startInstallation begins the installation process
func (m *Model) startInstallation() tea.Cmd {
	return func() tea.Msg {
		return LogMsg{
			Message:   "Starting DevEx installation...",
			Timestamp: time.Now(),
			Level:     "INFO",
		}
	}
}

func (m *Model) completeStatus(msg AppCompleteMsg) {
	switch {
	case msg.Error != nil:
		m.failedApps++
		m.status = fmt.Sprintf("Error installing %s: %v", msg.AppName, msg.Error)
		if outcome := ChangeFailure(msg.Error); outcome != OutcomeFailed {
			m.status = outcome.FailureMessage(msg.AppName, msg.Error)
		}
	case msg.Restart:
		m.restartApp = msg.AppName
		m.status = RestartMessage(msg.AppName)
	case msg.Updated:
		m.status = fmt.Sprintf("updated %s (already installed)", msg.AppName)
	case msg.Skipped:
		m.status = fmt.Sprintf("%s already installed; skipped", msg.AppName)
	default:
		m.status = installedMessage(msg.AppName)
	}
}

func installedMessage(name string) string {
	return fmt.Sprintf("Successfully installed %s", name)
}
