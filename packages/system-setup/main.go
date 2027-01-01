package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/settingsfile"
)

var version = "dev" // Set by goreleaser

// SystemItem is a typed per-item payload accepted by system-setup commands.
type SystemItem struct {
	ID        string   `json:"id,omitempty"`
	Packages  []string `json:"packages,omitempty"`
	Operation string   `json:"operation,omitempty"`
}

// SystemSettings holds provider-wide settings for system-setup commands.
type SystemSettings struct {
	Apply      bool     `json:"apply,omitempty"`
	DryRun     bool     `json:"dry_run,omitempty"`
	Config     string   `json:"config,omitempty"`
	Restore    string   `json:"restore,omitempty"`
	Operations []string `json:"operations,omitempty"`
}

// SystemSetupPlugin implements the System setup plugin over protocol v2.
type SystemSetupPlugin struct {
	*sdk.BasePlugin
	provider          *sdk.Provider[SystemItem, SystemSettings]
	macOSCheckCommand func(string, ...string) (string, error)

	// Test seams for Dock management.
	goos          string
	pathExists    func(string) (bool, error)
	sameFile      func(a, b string) bool
	dockSettle    time.Duration
	commandOutput func(context.Context, string, ...string) ([]byte, error)

	// Test seams for Spotlight configuration.
	mountPoint       func(string) (string, error)
	spotlightPending string

	// Test seams for Linux sysctl configuration.
	procSysRoot string
	sysctlConf  string
}

// SystemConfig represents a system configuration item
type SystemConfig struct {
	ID          string
	Name        string
	Description string
	Check       func() bool
	Apply       func() error
	// Downloads marks a step that an offline run has to leave out.
	Downloads bool
}

// NewSystemSetupPlugin creates a new SystemSetup plugin wired for protocol v2.
func NewSystemSetupPlugin() *SystemSetupPlugin {
	info := sdk.PluginInfo{
		APIVersion:  sdk.APIVersion,
		Name:        "system-setup",
		Version:     version,
		Description: "System-specific configuration and setup",
		Author:      "DevEx Team",
		Repository:  "https://github.com/jameswlane/devex",
		Tags:        []string{"system", "setup", "configuration"},
		Provides:    []string{"system-setup"},
		Roles:       []string{"system"},
		Requires:    []string{},
		Schemas:     []string{},
		Commands: []sdk.PluginCommand{
			{
				Name:        "configure",
				Description: "Configure system settings",
				Usage:       "Apply system-wide configuration changes",
				Flags: map[string]string{
					"apply": "Apply missing system settings",
				},
			},
			{
				Name:        "apply",
				Description: "Apply configuration changes",
				Usage:       "Apply pending system configuration changes",
			},
			{
				Name:        "validate",
				Description: "Check system settings managed by configure",
				Usage:       "Report which system settings managed by configure are set",
			},
			{
				Name:        "dock",
				Description: "Manage macOS Dock items",
				Usage:       "dock [--apply] [--dry-run] [--config FILE] [--restore BACKUP]",
				Flags: map[string]string{
					"apply":   "Apply the dock: section of system/macos/config.yaml",
					"dry-run": "Show the planned Dock without changing it",
					"config":  "Read the dock: section from this YAML file",
					"restore": "Restore the Dock from a backup plist",
				},
			},
			{
				Name:        "spotlight",
				Description: "Configure macOS Spotlight indexing",
				Usage:       "spotlight [--apply] [--dry-run] [--config FILE] [--restore RECORD]",
				Flags: map[string]string{
					"apply":   "Apply the spotlight: section of system/macos/config.yaml",
					"dry-run": "Show the planned changes without making them",
					"config":  "Read the spotlight: section from this YAML file",
					"restore": "Undo the changes recorded in this file",
				},
			},
			{
				Name:        "iterm2",
				Description: "Manage iTerm2 profiles and color schemes",
				Usage:       "iterm2 [--apply] [--dry-run] [--config FILE] [--restore BACKUP]",
				Flags: map[string]string{
					"apply":   "Apply the iterm2: section of system/macos/config.yaml",
					"dry-run": "Show the planned profiles without changing them",
					"config":  "Read the iterm2: section from this YAML file",
					"restore": "Go back to the DevEx profiles in this backup",
				},
			},
			wallpaperCommand,
			featuresInfo,
			terminalInfo,
			defenderInfo,
			{
				Name:        "backup",
				Description: "Backup system configuration",
				Usage:       "Create backup of current system configuration",
			},
		},
	}

	plugin := &SystemSetupPlugin{
		spotlightPending: spotlightPendingFile,
		BasePlugin:       sdk.NewBasePlugin(info),
		procSysRoot:      "/proc/sys",
		sysctlConf:       "/etc/sysctl.d/99-devex.conf",
	}
	plugin.initProvider(info)
	return plugin
}

func (p *SystemSetupPlugin) initProvider(info sdk.PluginInfo) {
	prov := sdk.NewProvider[SystemItem, SystemSettings](info)
	prov.Handle("configure", p.handleConfigure)
	prov.Handle("apply", p.handleApply)
	prov.Handle("validate", p.handleValidate)
	prov.Handle("backup", p.handleBackup)
	prov.Handle("dock", p.handleDock)
	prov.Handle("spotlight", p.handleSpotlight)
	prov.Handle("iterm2", p.handleIterm2)
	prov.Handle("wallpaper", p.handleWallpaper)
	prov.Handle("features", p.handleFeatures)
	prov.Handle("terminal", p.handleTerminal)
	prov.Handle("defender", p.handleDefender)
	prov.HandleDescribe(p.handleDescribe)
	p.provider = prov
}

// Info returns the plugin's protocol v2 manifest.
func (p *SystemSetupPlugin) Info() sdk.PluginInfo {
	if p.provider != nil {
		return p.provider.Info()
	}
	return p.BasePlugin.Info()
}

// ExecuteRequest dispatches a protocol v2 request through the typed provider.
func (p *SystemSetupPlugin) ExecuteRequest(ctx context.Context, req sdk.Request, emitter *sdk.EventEmitter) ([]sdk.Result, error) {
	if p.provider == nil {
		p.initProvider(p.BasePlugin.Info())
	}
	// Under sudo, the files these write in the user's home must belong to the user.
	if req.Command == "iterm2" || req.Command == "wallpaper" {
		if results, handled, err := sdk.RunAsInvokingUser(ctx, req, emitter); handled || err != nil {
			return results, err
		}
	}
	return p.provider.ExecuteRequest(ctx, req, emitter)
}

func (p *SystemSetupPlugin) handleDescribe(ctx context.Context, cc *sdk.CommandContext, targetCommand string, items []SystemItem, settings SystemSettings) (sdk.Description, error) {
	switch targetCommand {
	case "backup", "validate":
		if err := refuseArguments(targetCommand, items, settings); err != nil {
			return sdk.Description{}, err
		}
	case "configure", "apply":
		if p.platform() != "darwin" {
			if err := refuseArguments(targetCommand, items, settings); err != nil {
				return sdk.Description{}, err
			}
		}
	}
	switch targetCommand {
	case "dock":
		return p.describeDock(ctx, cc, items, settings)
	case "spotlight":
		return p.describeSpotlight(ctx, cc, items, settings)
	case "iterm2":
		return p.describeIterm2(ctx, items, settings)
	case "wallpaper":
		return p.describeWallpaper(ctx, items, settings)
	case "features":
		return p.describeFeatures(ctx, cc, items, settings)
	case "terminal":
		return p.describeTerminal(cc, items, settings)
	case "defender":
		return p.describeDefender(ctx, cc, items, settings)
	case "configure", "apply":
		desc := sdk.Description{
			SchemaVersion: sdk.DescriptionSchemaVersion,
			Plugin:        p.Info().Name,
			Command:       targetCommand,
			Actions: []sdk.PlannedAction{{
				Kind:   sdk.ActionShell,
				Target: p.platform(),
				Scope:  sdk.ScopeSystem,
				Detail: fmt.Sprintf("Inspect or apply %s system configuration", p.platform()),
			}},
		}
		return desc, nil
	case "backup":
		return sdk.Description{
			SchemaVersion: sdk.DescriptionSchemaVersion,
			Plugin:        p.Info().Name,
			Command:       targetCommand,
			Actions: []sdk.PlannedAction{{
				Kind:   sdk.ActionFile,
				Target: "system backup",
				Scope:  sdk.ScopeUser,
				Detail: "Create timestamped backup of system configuration",
			}},
		}, nil
	case "validate":
		return sdk.Description{
			SchemaVersion:    sdk.DescriptionSchemaVersion,
			Plugin:           p.Info().Name,
			Command:          targetCommand,
			AlreadySatisfied: true,
			Actions:          []sdk.PlannedAction{},
		}, nil
	default:
		return sdk.Description{}, sdk.ErrDescribeUnsupported
	}
}

func (p *SystemSetupPlugin) handleConfigure(ctx context.Context, cc *sdk.CommandContext, items []SystemItem, settings SystemSettings) ([]sdk.Result, error) {
	return p.runConfigure(ctx, cc, items, settings, false)
}

func (p *SystemSetupPlugin) runConfigure(ctx context.Context, cc *sdk.CommandContext, items []SystemItem, settings SystemSettings, forceApply bool) ([]sdk.Result, error) {
	targetOS := p.platform()
	fmt.Printf("Configuring system (%s)...\n", targetOS)

	fmt.Printf("Operating System: %s\n", targetOS)
	fmt.Printf("Architecture: %s\n", runtime.GOARCH)

	hostname, err := os.Hostname()
	if err == nil {
		fmt.Printf("Hostname: %s\n", hostname)
	}

	// Only the macOS settings can be chosen by name.
	if targetOS != "darwin" {
		if err := refuseArguments(cc.Request.Command, items, settings); err != nil {
			return nil, err
		}
	}

	dryRun := settings.DryRun || (cc != nil && cc.Options.DryRun)
	apply := (forceApply || settings.Apply) && !dryRun

	switch targetOS {
	case "linux":
		return p.configureLinux(ctx, apply)
	case "darwin":
		return p.configureMacOS(ctx, items, settings, forceApply, cc != nil && cc.Options.DryRun)
	case "windows":
		return p.configureWindows(ctx, apply, cc != nil && cc.Options.Offline)
	default:
		return nil, fmt.Errorf("unsupported operating system: %s", targetOS)
	}
}

// refuseArguments rejects named settings for a command that covers all of them.
// The command would ignore the names and leave them without a result.
func refuseArguments(command string, items []SystemItem, settings SystemSettings) error {
	if len(items) == 0 && len(settings.Operations) == 0 {
		return nil
	}
	return fmt.Errorf("%s takes no arguments", command)
}

func (p *SystemSetupPlugin) linuxConfigs(ctx context.Context) []SystemConfig {
	return []SystemConfig{
		{
			ID:          "file-watcher-limit",
			Name:        "Increase file watcher limit",
			Description: "Increase inotify watches for development tools",
			Check:       func() bool { return p.checkLinuxSysctl(linuxSysctlWatches) },
			Apply:       func() error { return p.applyLinuxSysctl(ctx, linuxSysctlWatches) },
		},
		{
			ID:          "swappiness",
			Name:        "Configure swappiness",
			Description: "Optimize swap usage for development workloads",
			Check:       func() bool { return p.checkLinuxSysctl(linuxSysctlSwappiness) },
			Apply:       func() error { return p.applyLinuxSysctl(ctx, linuxSysctlSwappiness) },
		},
		{
			ID:          "dev-directories",
			Name:        "Set up development directories",
			Description: "Create standard development directories",
			Check:       p.checkDevDirectories,
			Apply:       p.applyDevDirectories,
		},
	}
}

func (p *SystemSetupPlugin) configureLinux(ctx context.Context, apply bool) ([]sdk.Result, error) {
	fmt.Println("\nConfiguring Linux system settings...")

	configs := p.linuxConfigs(ctx)

	results := make([]sdk.Result, 0, len(configs))
	for _, config := range configs {
		fmt.Printf("\n%s:\n", config.Name)
		fmt.Printf("  %s\n", config.Description)

		if config.Check() {
			fmt.Println("  ✓ Already configured")
			results = append(results, sdk.Result{Item: config.ID, Status: sdk.StatusAlreadyInstalled})
		} else {
			fmt.Println("  ✗ Not configured")
			if apply {
				if err := config.Apply(); err != nil {
					fmt.Printf("  ❌ Failed to apply: %v\n", err)
					results = append(results, sdk.Result{Item: config.ID, Status: sdk.StatusFailed, Error: err.Error()})
				} else {
					fmt.Println("  ✓ Applied successfully")
					results = append(results, sdk.Result{
						Item:    config.ID,
						Status:  sdk.StatusInstalled,
						Changes: []sdk.Change{{Kind: "system", Action: "apply", Name: config.ID}},
					})
				}
			} else {
				results = append(results, sdk.Result{Item: config.ID, Status: sdk.StatusPlanned})
			}
		}
	}

	if !apply {
		fmt.Println("\nTo apply these configurations, run: system-setup configure --apply")
	}

	return results, nil
}

func (p *SystemSetupPlugin) macOSConfigs(ctx context.Context) []SystemConfig {
	return []SystemConfig{
		{
			ID:          "finder-hidden-files",
			Name:        "Show hidden files in Finder",
			Description: "Make hidden files visible in Finder",
			Check:       func() bool { return p.checkFinderHiddenFiles(ctx) },
			Apply:       func() error { return p.applyFinderHiddenFiles(ctx) },
		},
		{
			ID:          "developer-mode",
			Name:        "Enable developer mode",
			Description: "Enable developer mode for debugging",
			Check:       p.checkDeveloperMode,
			Apply:       func() error { return p.applyDeveloperMode(ctx) },
		},
		{
			ID:          "disable-gatekeeper",
			Name:        "Disable Gatekeeper for development",
			Description: "Allow unsigned applications during development",
			Check:       p.checkGatekeeper,
			Apply:       func() error { return p.applyGatekeeper(ctx) },
		},
	}
}

func (p *SystemSetupPlugin) configureMacOS(ctx context.Context, items []SystemItem, settings SystemSettings, forceApply, dryRun bool) ([]sdk.Result, error) {
	selected, apply, err := selectMacOSOperations(items, settings, forceApply)
	if err != nil {
		return nil, err
	}
	if dryRun || settings.DryRun {
		apply = false
	}
	fmt.Println("\nConfiguring macOS system settings...")

	configs := p.macOSConfigs(ctx)

	results := make([]sdk.Result, 0, len(configs))
	for _, config := range configs {
		fmt.Printf("\n%s (%s):\n", config.Name, config.ID)
		fmt.Printf("  %s\n", config.Description)

		if config.Check() {
			fmt.Println("  ✓ Already configured")
			results = append(results, sdk.Result{Item: config.ID, Status: sdk.StatusAlreadyInstalled})
		} else {
			fmt.Println("  ✗ Not configured")
			switch {
			case apply && selected[config.ID]:
				if err := config.Apply(); err != nil {
					return results, fmt.Errorf("apply %s: %w", config.Name, err)
				}
				fmt.Println("  ✓ Applied successfully")
				results = append(results, sdk.Result{
					Item:    config.ID,
					Status:  sdk.StatusInstalled,
					Changes: []sdk.Change{{Kind: "system", Action: "apply", Name: config.ID}},
				})
			case selected[config.ID]:
				results = append(results, sdk.Result{Item: config.ID, Status: sdk.StatusPlanned})
			default:
				results = append(results, sdk.Result{Item: config.ID, Status: sdk.StatusSkipped})
			}
		}
	}

	if !apply {
		fmt.Println("\nTo apply one configuration, run: system-setup apply <finder-hidden-files|developer-mode|disable-gatekeeper>")
	}

	return results, nil
}

func selectMacOSOperations(items []SystemItem, settings SystemSettings, forceApply bool) (map[string]bool, bool, error) {
	valid := map[string]bool{
		"finder-hidden-files": true,
		"developer-mode":      true,
		"disable-gatekeeper":  true,
	}
	selected := make(map[string]bool)
	apply := forceApply || settings.Apply

	var opNames []string
	opNames = append(opNames, settings.Operations...)
	for _, item := range items {
		name := strings.TrimSpace(item.Operation)
		if name == "" {
			name = strings.TrimSpace(item.ID)
		}
		if name != "" {
			opNames = append(opNames, name)
		}
	}

	for _, name := range opNames {
		if !valid[name] {
			return nil, false, fmt.Errorf("unknown macOS operation %q; choose finder-hidden-files, developer-mode, or disable-gatekeeper", name)
		}
		selected[name] = true
	}
	if apply && len(selected) == 0 {
		return nil, false, fmt.Errorf("select at least one macOS operation: finder-hidden-files, developer-mode, or disable-gatekeeper")
	}
	if !apply && len(selected) > 0 {
		return nil, false, fmt.Errorf("applying a macOS operation requires --apply or the apply command")
	}
	return selected, apply, nil
}

func (p *SystemSetupPlugin) windowsConfigs(ctx context.Context) []SystemConfig {
	return []SystemConfig{
		{
			ID:          "windows-developer-mode",
			Name:        "Enable developer mode",
			Description: "Enable Windows developer mode",
			Check:       p.checkWindowsDeveloperMode,
			Apply:       func() error { return p.applyWindowsDeveloperMode(ctx) },
		},
		{
			ID:          "windows-terminal",
			Name:        "Configure Windows Terminal",
			Description: "Set up Windows Terminal for development",
			Check:       p.checkWindowsTerminal,
			Apply:       func() error { return p.applyWindowsTerminal(ctx) },
		},
		{
			ID:          "wsl",
			Name:        "Install WSL",
			Description: "Install Windows Subsystem for Linux, without Ubuntu or another Linux distribution. It works after a restart",
			Check:       func() bool { return p.checkWSL(ctx) },
			Apply:       func() error { return p.applyWSL(ctx) },
			Downloads:   true,
		},
	}
}

func (p *SystemSetupPlugin) configureWindows(ctx context.Context, apply, offline bool) ([]sdk.Result, error) {
	fmt.Println("\nConfiguring Windows system settings...")

	configs := p.windowsConfigs(ctx)

	results := make([]sdk.Result, 0, len(configs))
	for _, config := range configs {
		fmt.Printf("\n%s:\n", config.Name)
		fmt.Printf("  %s\n", config.Description)

		if config.Check() {
			fmt.Println("  ✓ Already configured")
			results = append(results, sdk.Result{Item: config.ID, Status: sdk.StatusAlreadyInstalled})
		} else {
			fmt.Println("  ✗ Not configured")
			switch {
			case !apply:
				results = append(results, sdk.Result{Item: config.ID, Status: sdk.StatusPlanned})
			case offline && config.Downloads:
				reason := config.Name + " needs a download from Microsoft; run this again without --offline"
				fmt.Println("  Skipped: " + reason)
				results = append(results, sdk.Result{Item: config.ID, Status: sdk.StatusSkipped, Error: reason})
			default:
				if err := config.Apply(); err != nil {
					fmt.Printf("  ❌ Failed to apply: %v\n", err)
					results = append(results, sdk.Result{Item: config.ID, Status: sdk.StatusFailed, Error: err.Error()})
					continue
				}
				fmt.Println("  ✓ Applied successfully")
				results = append(results, sdk.Result{
					Item:    config.ID,
					Status:  sdk.StatusInstalled,
					Changes: []sdk.Change{{Kind: "system", Action: "apply", Name: config.ID}},
				})
			}
		}
	}

	if !apply {
		fmt.Println("\nTo apply these configurations, run: system-setup configure --apply")
	}

	return results, nil
}

func (p *SystemSetupPlugin) handleApply(ctx context.Context, cc *sdk.CommandContext, items []SystemItem, settings SystemSettings) ([]sdk.Result, error) {
	fmt.Println("Applying system configuration changes...")
	return p.runConfigure(ctx, cc, items, settings, true)
}

func (p *SystemSetupPlugin) handleValidate(ctx context.Context, cc *sdk.CommandContext, items []SystemItem, settings SystemSettings) ([]sdk.Result, error) {
	if err := refuseArguments(cc.Request.Command, items, settings); err != nil {
		return nil, err
	}
	targetOS := p.platform()
	var configs []SystemConfig
	switch targetOS {
	case "linux":
		configs = p.linuxConfigs(ctx)
	case "darwin":
		configs = p.macOSConfigs(ctx)
	case "windows":
		configs = p.windowsConfigs(ctx)
	default:
		return nil, fmt.Errorf("unsupported operating system: %s", targetOS)
	}

	fmt.Println("Validating system configuration...")
	results := make([]sdk.Result, 0, len(configs))
	configured := 0
	for _, config := range configs {
		if config.Check() {
			configured++
			fmt.Printf("✓ %s (%s)\n", config.Name, config.ID)
			results = append(results, sdk.Result{Item: config.ID, Status: sdk.StatusAlreadyInstalled})
		} else {
			fmt.Printf("✗ %s (%s): not configured\n", config.Name, config.ID)
			results = append(results, sdk.Result{Item: config.ID, Status: sdk.StatusNotInstalled})
		}
	}
	fmt.Printf("%d of %d settings configured\n", configured, len(configs))

	return results, nil
}

func (p *SystemSetupPlugin) handleBackup(ctx context.Context, cc *sdk.CommandContext, items []SystemItem, settings SystemSettings) ([]sdk.Result, error) {
	if err := refuseArguments(cc.Request.Command, items, settings); err != nil {
		return nil, err
	}
	fmt.Println("Backing up system configuration...")

	if (cc != nil && cc.Options.DryRun) || settings.DryRun {
		return []sdk.Result{{Item: "backup", Status: sdk.StatusPlanned}}, nil
	}

	homeDir, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("failed to get home directory: %w", err)
	}

	backupDir := filepath.Join(sdk.PathsForHome(homeDir).Backups(), "system")
	timestamp := time.Now().Format("20060102-150405")
	backupPath, err := newBackupDirectory(backupDir, timestamp)
	if err != nil {
		return nil, fmt.Errorf("failed to create backup directory: %w", err)
	}

	targetOS := p.platform()
	sysInfo := fmt.Sprintf("OS: %s\nArch: %s\nHostname: %s\nBackup Time: %s\n",
		targetOS, runtime.GOARCH, getHostname(), timestamp)

	infoFile := filepath.Join(backupPath, "system-info.txt")
	if err := os.WriteFile(infoFile, []byte(sysInfo), 0o600); err != nil {
		return nil, fmt.Errorf("failed to write system info: %w", err)
	}

	var failed []string
	switch targetOS {
	case "linux":
		failed = p.backupLinuxConfigs(ctx, backupPath, defaultLinuxBackupSources)
	case "darwin":
		failed = p.backupMacOSConfigs(ctx, backupPath)
	case "windows":
		failed = p.backupWindowsConfigs(ctx, backupPath)
	}

	tightenSystemBackups(backupDir)

	changes := []sdk.Change{{
		Kind:   "file",
		Action: "create",
		Name:   infoFile,
		Detail: map[string]any{"backup_dir": backupPath},
	}}
	if len(failed) > 0 {
		fmt.Printf("\nBackup incomplete: %s\n", backupPath)
		return []sdk.Result{{
			Item:    "backup",
			Status:  sdk.StatusFailed,
			Error:   fmt.Sprintf("backup incomplete, not saved: %s", strings.Join(failed, "; ")),
			Changes: changes,
		}}, nil
	}

	fmt.Printf("\nBackup completed: %s\n", backupPath)
	return []sdk.Result{{
		Item:    "backup",
		Status:  sdk.StatusInstalled,
		Changes: changes,
	}}, nil
}

// newBackupDirectory creates a new directory called name in parent, adding a
// number when another backup already took the name in the same second.
func newBackupDirectory(parent, name string) (string, error) {
	if err := settingsfile.MakePrivateDir(parent); err != nil {
		return "", err
	}
	path := filepath.Join(parent, name)
	err := os.Mkdir(path, 0o700)
	for n := 2; errors.Is(err, os.ErrExist); n++ {
		path = filepath.Join(parent, fmt.Sprintf("%s-%d", name, n))
		err = os.Mkdir(path, 0o700)
	}
	return path, err
}

var (
	systemBackupDirPattern = regexp.MustCompile(`^\d{8}-\d{6}(-\d+)?$`)
	systemBackupFiles      = []string{
		"com.apple.finder.plist",
		"com.apple.dock.plist",
		"com.apple.Terminal.plist",
		"system-info.txt",
	}
)

// tightenSystemBackups closes the earlier backup folders in dir, and the files
// DevEx wrote in them, to other users.
func tightenSystemBackups(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		fmt.Printf("Warning: other users may be able to read earlier backups in %s: %v\n", dir, err)
		return
	}
	for _, entry := range entries {
		if !entry.IsDir() || !systemBackupDirPattern.MatchString(entry.Name()) {
			continue
		}
		backup := filepath.Join(dir, entry.Name())
		settingsfile.Tighten(backup, 0o700)
		for _, name := range systemBackupFiles {
			settingsfile.Tighten(filepath.Join(backup, name), 0o600)
		}
	}
}

type linuxSysctl struct {
	key        string
	procRel    string
	target     string
	acceptable func(string) bool
}

var (
	linuxSysctlWatches = linuxSysctl{
		key:     "fs.inotify.max_user_watches",
		procRel: "fs/inotify/max_user_watches",
		target:  "524288",
		acceptable: func(val string) bool {
			n, err := strconv.ParseInt(strings.TrimSpace(val), 10, 64)
			return err == nil && n >= 524288
		},
	}
	linuxSysctlSwappiness = linuxSysctl{
		key:     "vm.swappiness",
		procRel: "vm/swappiness",
		target:  "10",
		acceptable: func(val string) bool {
			return strings.TrimSpace(val) == "10"
		},
	}
	managedLinuxSysctls = []linuxSysctl{
		linuxSysctlWatches,
		linuxSysctlSwappiness,
	}
)

// Helper functions for Linux
func (p *SystemSetupPlugin) readLinuxSysctl(s linuxSysctl) (string, bool) {
	content, err := os.ReadFile(filepath.Join(p.procSysRoot, filepath.FromSlash(s.procRel)))
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(string(content)), true
}

func (p *SystemSetupPlugin) checkLinuxSysctl(s linuxSysctl) bool {
	val, ok := p.readLinuxSysctl(s)
	if !ok {
		return false
	}
	return s.acceptable(val)
}

func isManagedSysctlKey(key string) bool {
	for _, s := range managedLinuxSysctls {
		if s.key == key {
			return true
		}
	}
	return false
}

// renderSysctlConf returns the new file content and the value to set live for
// applyKey: the file's own value when it is acceptable, otherwise the target.
func renderSysctlConf(existing, applyKey string, liveValues map[string]string) (content, applied string) {
	existingValues := make(map[string]string, len(managedLinuxSysctls))
	var kept []string

	if existing != "" {
		for _, rawLine := range strings.Split(existing, "\n") {
			line := strings.TrimSuffix(rawLine, "\r")
			trimmed := strings.TrimSpace(line)
			if trimmed != "" && !strings.HasPrefix(trimmed, "#") && !strings.HasPrefix(trimmed, ";") {
				if k, v, ok := strings.Cut(line, "="); ok {
					key := strings.TrimSpace(k)
					if isManagedSysctlKey(key) {
						if val := strings.TrimSpace(v); val != "" {
							existingValues[key] = val
						}
						continue
					}
				}
			}
			kept = append(kept, line)
		}
	}

	for len(kept) > 0 && strings.TrimSpace(kept[len(kept)-1]) == "" {
		kept = kept[:len(kept)-1]
	}

	for _, s := range managedLinuxSysctls {
		val := existingValues[s.key]
		if !s.acceptable(val) {
			if s.key == applyKey {
				val = s.target
			} else if live := liveValues[s.key]; s.acceptable(live) {
				val = live
			}
		}
		if s.key == applyKey {
			applied = val
		}
		if val != "" {
			kept = append(kept, fmt.Sprintf("%s=%s", s.key, val))
		}
	}

	return strings.Join(kept, "\n") + "\n", applied
}

func (p *SystemSetupPlugin) applyLinuxSysctl(ctx context.Context, setting linuxSysctl) error {
	confPath := p.sysctlConf
	raw, err := os.ReadFile(confPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read %s: %w", confPath, err)
	}

	liveValues := make(map[string]string, len(managedLinuxSysctls))
	for _, s := range managedLinuxSysctls {
		if val, ok := p.readLinuxSysctl(s); ok {
			liveValues[s.key] = val
		}
	}

	content, value := renderSysctlConf(string(raw), setting.key, liveValues)

	tmpFile, err := os.CreateTemp("", "devex-sysctl-*.conf")
	if err != nil {
		return fmt.Errorf("create temp sysctl config: %w", err)
	}
	tmpPath := tmpFile.Name()
	defer func() {
		_ = os.Remove(tmpPath)
	}()

	if _, err := tmpFile.WriteString(content); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("write temp sysctl config: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("close temp sysctl config: %w", err)
	}

	if err := sdk.ExecCommandWithContext(ctx, true, "install", "-D", "-m", "0644", tmpPath, confPath); err != nil {
		return fmt.Errorf("persist %s to %s: %w", setting.key, confPath, err)
	}

	settingArg := fmt.Sprintf("%s=%s", setting.key, value)
	if err := sdk.ExecCommandWithContext(ctx, true, "sysctl", "-w", settingArg); err != nil {
		return fmt.Errorf("apply live sysctl %s: %w", settingArg, err)
	}

	return nil
}

type devDirectory struct {
	path string
	mode os.FileMode
}

// devDirectories lists the folders that applyDevDirectories creates and
// checkDevDirectories looks for.
func devDirectories() ([]devDirectory, error) {
	identity, err := sdk.NewPrivilegeResolver().ResolveUser(nil)
	if err != nil {
		return nil, err
	}
	paths := sdk.PathsForHome(identity.HomeDir)
	return []devDirectory{
		{path: filepath.Join(identity.HomeDir, "Development"), mode: 0o755},
		{path: filepath.Join(identity.HomeDir, "Projects"), mode: 0o755},
		{path: paths.Config, mode: 0o755},
		{path: paths.Backups(), mode: 0o700},
		{path: filepath.Join(paths.Config, "config"), mode: 0o755},
	}, nil
}

func (p *SystemSetupPlugin) checkDevDirectories() bool {
	dirs, err := devDirectories()
	if err != nil {
		return false
	}
	for _, dir := range dirs {
		if info, err := os.Stat(dir.path); err != nil || !info.IsDir() {
			return false
		}
	}
	return true
}

func (p *SystemSetupPlugin) applyDevDirectories() error {
	dirs, err := devDirectories()
	if err != nil {
		return err
	}
	for _, dir := range dirs {
		if err := os.MkdirAll(dir.path, dir.mode); err != nil {
			return fmt.Errorf("failed to create %s: %w", dir.path, err)
		}
	}
	return nil
}

// Helper functions for macOS
func (p *SystemSetupPlugin) runMacOSCheck(command string, args ...string) (string, error) {
	if p.macOSCheckCommand != nil {
		return p.macOSCheckCommand(command, args...)
	}
	return sdk.RunCommand(command, args...)
}

// checkFinderHiddenFiles reads the setting as the user whose Finder
// applyFinderHiddenFiles changes, who under sudo is not the process's user. It
// is not configured while Finder still has to restart to use it.
func (p *SystemSetupPlugin) checkFinderHiddenFiles(ctx context.Context) bool {
	if paths, err := sdk.ResolvePaths(); err != nil || restartPending(paths, "Finder") {
		return false
	}
	args := []string{"read", "com.apple.finder", "AppleShowAllFiles"}
	var output string
	var err error
	if p.macOSCheckCommand != nil {
		output, err = p.macOSCheckCommand("defaults", args...)
	} else {
		var stdout []byte
		stdout, err = p.dockOutput(ctx, "defaults", args...)
		output = string(stdout)
	}
	if err != nil {
		return false
	}
	return strings.TrimSpace(output) == "YES" || strings.TrimSpace(output) == "1"
}

func (p *SystemSetupPlugin) applyFinderHiddenFiles(ctx context.Context) error {
	paths, err := sdk.ResolvePaths()
	if err != nil {
		return err
	}
	if err := markRestart(paths, "Finder"); err != nil {
		return err
	}
	if err := sdk.ExecOperationWithContext(ctx, sdk.OperationPrivilege{Scope: sdk.ScopeUser}, "defaults", "write", "com.apple.finder", "AppleShowAllFiles", "YES"); err != nil {
		return fmt.Errorf("write Finder preference: %w", err)
	}
	if err := restartUserApp(ctx, "Finder"); err != nil {
		return fmt.Errorf("restart Finder (run the command again to retry): %w", err)
	}
	return clearRestart(paths, "Finder")
}

func (p *SystemSetupPlugin) checkDeveloperMode() bool {
	output, err := p.runMacOSCheck("DevToolsSecurity", "-status")
	if err != nil {
		return false
	}
	return strings.Contains(output, "Developer mode is currently enabled")
}

func (p *SystemSetupPlugin) applyDeveloperMode(ctx context.Context) error {
	if err := sdk.ExecOperationWithContext(ctx, sdk.OperationPrivilege{Scope: sdk.ScopeSystem}, "DevToolsSecurity", "-enable"); err != nil {
		return fmt.Errorf("enable developer mode (approve the macOS administrator prompt): %w", err)
	}
	return nil
}

func (p *SystemSetupPlugin) checkGatekeeper() bool {
	output, err := p.runMacOSCheck("spctl", "--status")
	if err != nil {
		return false
	}
	return strings.Contains(output, "assessments disabled")
}

func (p *SystemSetupPlugin) applyGatekeeper(ctx context.Context) error {
	fmt.Println("WARNING: This will disable Gatekeeper security. Use with caution!")
	if err := sdk.ExecOperationWithContext(ctx, sdk.OperationPrivilege{Scope: sdk.ScopeSystem}, "spctl", "--master-disable"); err != nil {
		return fmt.Errorf("disable Gatekeeper (approve the macOS administrator prompt): %w", err)
	}
	return nil
}

// Helper functions for Windows
func (p *SystemSetupPlugin) checkWindowsDeveloperMode() bool {
	// Check registry for developer mode
	output, err := sdk.RunCommand("reg", "query", "HKLM\\SOFTWARE\\Microsoft\\Windows\\CurrentVersion\\AppModelUnlock", "/v", "AllowDevelopmentWithoutDevLicense")
	if err != nil {
		return false
	}
	return strings.Contains(output, "0x1")
}

func (p *SystemSetupPlugin) applyWindowsDeveloperMode(ctx context.Context) error {
	return sdk.ExecCommandWithContext(ctx, true, "reg", "add", "HKLM\\SOFTWARE\\Microsoft\\Windows\\CurrentVersion\\AppModelUnlock", "/v", "AllowDevelopmentWithoutDevLicense", "/t", "REG_DWORD", "/d", "1", "/f")
}

func (p *SystemSetupPlugin) checkWindowsTerminal() bool {
	return sdk.CommandExists("wt")
}

func (p *SystemSetupPlugin) applyWindowsTerminal(ctx context.Context) error {
	if sdk.CommandExists("winget") {
		return sdk.ExecCommandWithContext(ctx, false, "winget", "install", "Microsoft.WindowsTerminal")
	}
	return fmt.Errorf("winget not available to install Windows Terminal")
}

func (p *SystemSetupPlugin) checkWSL(ctx context.Context) bool {
	output, err := sdk.NewCommandContext(ctx, "wsl", "--version").CombinedOutput()
	installed, builtIn := hasWSL(string(output), err)
	if !builtIn {
		return installed
	}
	state, err := sdk.ExecCommandOutputWithContext(ctx, windowsPowerShell(), "-NoProfile", "-NonInteractive", "-Command",
		"(Get-CimInstance -ClassName Win32_OptionalFeature -Filter \"Name='Microsoft-Windows-Subsystem-Linux'\").InstallState")
	return err != nil || strings.TrimSpace(state) == "1" // Leave it alone when nobody knows.
}

// hasWSL tells WSL from the wsl.exe that Windows has for installing it. That one
// exits with 1. An installed WSL exits with 0, or names its error, such as
// Wsl/Service/0x8007274c, and the one built into older Windows versions, which
// is only there while its feature is on, exits with another code. All other text is in the language of Windows. The output is
// UTF-16 when it is not a console.
func hasWSL(output string, err error) (installed, builtIn bool) {
	var exit interface{ ExitCode() int }
	switch {
	case err == nil:
		return true, false
	case !errors.As(err, &exit):
		return false, false
	}
	installed = strings.Contains(strings.ReplaceAll(output, "\x00", ""), "Wsl/")
	return installed, !installed && exit.ExitCode() != 1
}

// wslInstall leaves the choice of a distribution to the user, like the WSL
// entry in the catalog. Plain --install also installs Ubuntu.
var wslInstall = []string{"--install", "--no-distribution"}

func (p *SystemSetupPlugin) applyWSL(ctx context.Context) error {
	return sdk.ExecCommandWithContext(ctx, true, "wsl", wslInstall...)
}

var defaultLinuxBackupSources = []string{
	"/etc/sysctl.conf",
	"/etc/sysctl.d/",
	"/etc/security/limits.conf",
}

// Backup helper functions
func (p *SystemSetupPlugin) backupLinuxConfigs(ctx context.Context, backupPath string, sources []string) []string {
	var failed []string
	for _, config := range sources {
		if _, err := os.Stat(config); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			failed = append(failed, fmt.Sprintf("%s: %v", config, err))
			continue
		}
		name := strings.ReplaceAll(config, "/", "_")
		// Files copied from /etc keep their source mode; the 0700 backup folder keeps other users out.
		if err := sdk.ExecCommandWithContext(ctx, false, "cp", "-r", config, filepath.Join(backupPath, name)); err != nil {
			failed = append(failed, fmt.Sprintf("%s: %v", config, err))
		}
	}
	return failed
}

func (p *SystemSetupPlugin) backupMacOSConfigs(ctx context.Context, backupPath string) []string {
	// Backup macOS preferences
	prefs := []string{
		"com.apple.finder",
		"com.apple.dock",
		"com.apple.Terminal",
	}

	var failed []string
	// defaults export writes a real plist that defaults import can restore.
	for _, pref := range prefs {
		output, err := p.dockOutput(ctx, "defaults", "export", pref, "-")
		if err != nil {
			failed = append(failed, fmt.Sprintf("%s: %v", pref, err))
			continue
		}
		prefFile := filepath.Join(backupPath, pref+".plist")
		if err := os.WriteFile(prefFile, output, 0o600); err != nil {
			failed = append(failed, fmt.Sprintf("%s: %v", pref, err))
		}
	}
	return failed
}

func (p *SystemSetupPlugin) backupWindowsConfigs(ctx context.Context, backupPath string) []string {
	// Backup Windows registry keys
	keys := []string{
		"HKLM\\SOFTWARE\\Microsoft\\Windows\\CurrentVersion\\AppModelUnlock",
	}

	var failed []string
	for _, key := range keys {
		// reg query exits non-zero for a missing key. If reg cannot start at
		// all, the export below fails and is reported.
		var exitErr *exec.ExitError
		output, err := sdk.NewCommandContext(ctx, "reg", "query", key).CombinedOutput()
		if ctx.Err() != nil {
			// A stopped query also exits non-zero, but the key can exist.
			return append(failed, fmt.Sprintf("%s: %v", key, ctx.Err()))
		}
		if errors.As(err, &exitErr) {
			fmt.Printf("Skipping registry key %s: %s\n", key, strings.TrimSpace(string(output)))
			continue
		}
		name := strings.ReplaceAll(key, "\\", "_") + ".reg"
		if err := sdk.ExecCommandWithContext(ctx, false, "reg", "export", key, filepath.Join(backupPath, name)); err != nil {
			failed = append(failed, fmt.Sprintf("%s: %v", key, err))
		}
	}
	return failed
}

func getHostname() string {
	hostname, err := os.Hostname()
	if err != nil {
		return "unknown"
	}
	return hostname
}

func main() {
	sdk.Serve(NewSystemSetupPlugin())
}
