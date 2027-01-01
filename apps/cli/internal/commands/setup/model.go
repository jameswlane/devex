package setup

import (
	"context"
	"sync"
	"time"

	"github.com/spf13/viper"

	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// setupSteps defines the guided setup process
const (
	StepSystemOverview = iota
	StepPluginInstall  // Install required plugins first
	StepStack          // Install providers by app role, when there is a choice here
	StepDesktopApps    // Only if desktop detected & non-default apps available
	StepLanguages
	StepDatabases
	StepAIAgents      // Optional AI coding agents, editors, and local models
	StepAIAgentPreset // Permission preset when a configurable harness agent is selected
	StepShell         // Only for compatible systems (Linux/macOS)
	StepOhMyZsh       // Optional framework setup, only for Zsh
	StepTheme         // Theme selection after shell
	StepGitConfig     // Full name & email for git configuration
	StepConfirmation
	StepInstalling
	StepComplete
)

// Constants for setup configuration
const (
	// UI Constants
	WaitActivityInterval = 100 // milliseconds

)

// UISelections groups all user selection states for the setup interface
type UISelections struct {
	conflicts           conflictPlan
	backend             backendChoice
	homebrew            homebrewChoice
	omitted             map[string]bool
	preferences         *channels.Preferences
	selectedShell       int
	selectedLangs       map[int]bool
	selectedDBs         map[int]bool
	selectedApps        map[int]bool
	selectedDesktopApps map[string]bool
	selectedAIAgents    map[string]bool
	selectedChannels    map[string]string
	dependencyChannels  map[string]bool
	// stack starts as the configured stack; stackChanged means the Stack
	// step changed it, so installation saves it to config.yaml.
	stack         channels.Stack
	stackChanged  bool
	aiAgentPreset string
	selectedTheme int
	ohMyZsh       ohMyZshSelection

	// skipDefaultApps leaves default (default: true) apps out of the plan.
	skipDefaultApps  bool
	excludedDefaults map[string]bool
	desktopSettings  bool
	desktopPreview   string
	desktopPlugin    string
	// alreadyInstalled holds planned apps found installed on the Confirmation screen.
	alreadyInstalled map[string]bool
	installedChanges map[string][]string
	checkWarnings    map[string]string
	// pluginPreviews holds plugin steps' descriptions, keyed by pluginStep.key.
	pluginPreviews map[string]pluginPreview
	// planGeneration identifies the current Confirmation plan so a late async
	// result for an older plan is ignored.
	planGeneration int
	planChecking   bool
	planCancel     context.CancelFunc
}

// GitConfiguration holds Git-specific configuration state
type GitConfiguration struct {
	hostHints      []string
	sshMode        string // empty means skip; generate or existing is explicit opt-in
	sshPath        string
	gitFullName    string
	gitEmail       string
	gitInputField  int  // 0 = full name, 1 = email
	gitInputActive bool // true when editing a field

	// The global git identity found when setup reached the Git step.
	identityLoaded  bool
	identityUnknown bool
	automated       bool
	existingName    string
	existingEmail   string
}

// InstallationState tracks the current installation progress and errors
type InstallationState struct {
	mu                 sync.RWMutex // Protects all fields below
	installing         bool
	installStatus      string
	progress           float64
	installErrors      []string
	terminalReport     string
	waitingForDocker   bool
	failedRequirements map[string]bool
	pendingInstalls    bool
	deferredApps       map[string]bool
	deferredReasons    map[string]string
	refused            []tui.AppResult
	hasErrors          bool
	// outcomes and changes feed the completion screen's change inventory.
	outcomes        *tui.OutcomeRecorder
	changes         []string
	aiAgentWarnings []string
	aiAgentSummary  string
}

// Thread-safe methods for InstallationState
func (is *InstallationState) setStatus(status string) {
	is.mu.Lock()
	defer is.mu.Unlock()
	is.installStatus = status
}

func (is *InstallationState) getStatus() string {
	is.mu.RLock()
	defer is.mu.RUnlock()
	return is.installStatus
}

func (is *InstallationState) setProgress(progress float64) {
	is.mu.Lock()
	defer is.mu.Unlock()
	is.progress = progress
}

func (is *InstallationState) getProgress() float64 {
	is.mu.RLock()
	defer is.mu.RUnlock()
	return is.progress
}

func (is *InstallationState) addError(err string) {
	is.mu.Lock()
	defer is.mu.Unlock()
	is.installErrors = append(is.installErrors, err)
	is.hasErrors = true
}

func (is *InstallationState) getErrors() []string {
	is.mu.RLock()
	defer is.mu.RUnlock()
	// Return a copy to prevent external modification
	errors := make([]string, len(is.installErrors))
	copy(errors, is.installErrors)
	return errors
}

func (is *InstallationState) hasInstallErrors() bool {
	is.mu.RLock()
	defer is.mu.RUnlock()
	return is.hasErrors
}

func (is *InstallationState) setInstalling(installing bool) {
	is.mu.Lock()
	defer is.mu.Unlock()
	is.installing = installing
}

// PluginStatus represents the status of a single plugin
type PluginStatus struct {
	Name            string
	Status          string // "pending", "downloading", "verifying", "installing", "success", "error"
	Error           string
	BytesDownloaded int64
	TotalBytes      int64
}

// PluginState manages plugin installation state
type PluginState struct {
	requiredPlugins   []string
	successfulPlugins []string
	pluginsInstalling int32 // atomic bool (0 = false, 1 = true)
	pluginsInstalled  int32 // atomic bool (0 = false, 1 = true)
	confirmPlugins    bool
	timeout           time.Duration   // Configurable timeout
	pluginStatuses    []PluginStatus  // Track status of each plugin
	pluginSpinners    []spinner.Model // Individual spinners for each plugin
	spinner           spinner.Model   // Spinner for plugin installation
	pluginCancel      context.CancelFunc
	pluginEvents      <-chan tea.Msg
}

// SystemInfo contains detected system information and available options
type SystemInfo struct {
	shells    []string
	languages []string
	// languageNames maps a language label to the catalog entry it installs.
	languageNames map[string]string
	databases     []string
	// databaseNames maps a database label to the catalog entry it installs.
	databaseNames     map[string]string
	desktopApps       []string
	desktopAppDetails []types.CrossPlatformApp
	aiAgentApps       []types.CrossPlatformApp
	// stackRows are the roles the Stack step offers a provider choice for.
	stackRows        []stackRow
	themes           []string
	hasDesktop       bool
	detectedPlatform platform.DetectionResult
}

// SetupModel represents the state of our guided setup UI
// This model is organized into focused sub-structures for better maintainability
type SetupModel struct {
	ctx context.Context
	// Navigation state
	step              int
	cursor            int
	shellSwitched     bool
	width             int
	height            int
	desktopAppsOffset int
	aiAgentsOffset    int
	scroll            scrollState

	// Grouped states for better organization
	system       SystemInfo
	selections   UISelections
	git          GitConfiguration
	installation InstallationState
	// systemUndo records setup's system changes for devex undo.
	systemUndo systemUndoState
	plugins    PluginState

	// One bootstrap attempt is shared by plugin installation and finalization.
	pluginOnce      sync.Once
	pluginBootstrap *bootstrap.PluginBootstrap
	pluginError     error

	// External dependencies
	repo     types.Repository
	settings config.CrossPlatformSettings

	// dependencyPresent remembers whether each native dependency was already on
	// this host when first checked, so later installPlan calls (including the
	// post-install change inventory) keep the plan the user confirmed.
	dependencyPresent map[string]bool
}

// Init satisfies the tea.Model interface
func (m *SetupModel) Init() tea.Cmd {
	return nil
}

// NewSetupModel creates a new SetupModel for interactive setup
func NewSetupModel(repo types.Repository, settings config.CrossPlatformSettings, detectedPlatform platform.DetectionResult) *SetupModel {
	// Get plugin timeout from environment or use default
	pluginTimeout := getPluginTimeout()

	// Detect required plugins based on platform
	requiredPlugins := DetectRequiredPlugins(detectedPlatform)

	// Check for desktop environment
	hasDesktop := hasDesktopEnvironment(detectedPlatform)

	var desktopApps []string
	var desktopAppDetails []types.CrossPlatformApp
	if hasDesktop {
		desktopAppDetails = getAvailableDesktopApps(settings, detectedPlatform)
		desktopApps = make([]string, 0, len(desktopAppDetails))
		for _, app := range desktopAppDetails {
			desktopApps = append(desktopApps, app.Name)
		}
	}

	// Create plugin spinners
	pluginSpinners := make([]spinner.Model, len(requiredPlugins))
	for i := range pluginSpinners {
		s := spinner.New()
		s.Spinner = spinner.Dot
		pluginSpinners[i] = s
	}

	// Create plugin statuses
	pluginStatuses := make([]PluginStatus, len(requiredPlugins))
	for i, plugin := range requiredPlugins {
		pluginStatuses[i] = PluginStatus{
			Name:   plugin,
			Status: "pending",
		}
	}

	languageChoices, databaseChoices := defaultFlowChoices(settings, detectedPlatform)
	shells := SupportedShells
	defaultShellIdx := GetDefaultShellIndex(shells)
	excludedDefaults, _ := configuredDefaultExclusions(settings, detectedPlatform)
	aiAgentApps := getAvailableAIAgentApps(settings, detectedPlatform)
	selectedAIAgents, aiAgentPreset, _ := configuredAIAgentSelection(settings, detectedPlatform)
	if selectedAIAgents == nil {
		selectedAIAgents = make(map[string]bool)
	}

	return &SetupModel{
		step:          StepSystemOverview,
		cursor:        defaultShellIdx,
		shellSwitched: false,

		// System information
		system: SystemInfo{
			shells:            shells,
			languages:         languageChoices.labels,
			languageNames:     languageChoices.names,
			databases:         databaseChoices.labels,
			databaseNames:     databaseChoices.names,
			desktopApps:       desktopApps,
			desktopAppDetails: desktopAppDetails,
			aiAgentApps:       aiAgentApps,
			stackRows:         stackRows(settings),
			themes:            getAvailableThemeNames(settings),
			hasDesktop:        hasDesktop,
			detectedPlatform:  detectedPlatform,
		},

		// User selections
		selections: UISelections{
			skipDefaultApps:     viper.GetBool("no-defaults"),
			excludedDefaults:    excludedDefaults,
			selectedShell:       defaultShellIdx,
			selectedLangs:       make(map[int]bool),
			selectedDBs:         make(map[int]bool),
			selectedApps:        make(map[int]bool),
			selectedDesktopApps: make(map[string]bool),
			selectedAIAgents:    selectedAIAgents,
			selectedChannels:    make(map[string]string),
			stack:               configuredStack(),
			aiAgentPreset:       aiAgentPreset,
			selectedTheme:       0,
			ohMyZsh:             configuredOhMyZsh(false),
		},

		// Git configuration
		git: GitConfiguration{
			gitFullName:    "",
			gitEmail:       "",
			gitInputField:  0,
			gitInputActive: false,
		},

		// Installation state
		installation: InstallationState{
			installing:    false,
			installStatus: "",
			progress:      0,
			installErrors: make([]string, 0, MaxErrorMessages),
			hasErrors:     false,
		},

		// Plugin state
		plugins: PluginState{
			requiredPlugins:   requiredPlugins,
			successfulPlugins: []string{},
			pluginsInstalling: 0,
			pluginsInstalled:  0,
			confirmPlugins:    false,
			timeout:           pluginTimeout,
			pluginStatuses:    pluginStatuses,
			pluginSpinners:    pluginSpinners,
			spinner:           spinner.New(),
		},

		// External dependencies
		repo:     repo,
		settings: settings,
	}
}

// HasErrors returns true if there were errors during installation
func (m *SetupModel) HasErrors() bool {
	return m.installation.hasInstallErrors()
}

// SetContext propagates command cancellation into foreground installation work.
func (m *SetupModel) SetContext(ctx context.Context) { m.ctx = ctx }

// hasDesktopEnvironment reports whether setup should offer desktop apps: a
// named desktop environment, or on Linux an unnamed one on a graphical host.
func hasDesktopEnvironment(detected platform.DetectionResult) bool {
	switch detected.DesktopEnv {
	case "none", "headless":
		return false
	case "unknown", "":
		return detected.OS == "linux" && platform.HasGraphicalDesktop()
	default:
		return true
	}
}
