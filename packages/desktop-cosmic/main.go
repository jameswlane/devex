package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/settingsfile"
)

var version = "dev" // Set by goreleaser

// CosmicItem is a typed per-item payload accepted by desktop-cosmic commands.
type CosmicItem struct {
	ID    string `json:"id,omitempty"`
	Path  string `json:"path,omitempty"`
	Theme string `json:"theme,omitempty"`
}

// CosmicSettings holds provider-wide settings for desktop-cosmic commands.
type CosmicSettings struct {
	Wallpaper  string `json:"wallpaper,omitempty"`
	Theme      string `json:"theme,omitempty"`
	Path       string `json:"path,omitempty"`
	BackupDir  string `json:"backup_dir,omitempty"`
	BackupFile string `json:"backup_file,omitempty"`
}

// CosmicPlugin implements COSMIC desktop environment configuration over protocol v2.
type CosmicPlugin struct {
	*sdk.BasePlugin
	provider *sdk.Provider[CosmicItem, CosmicSettings]
}

// NewCosmicPlugin creates a new COSMIC plugin wired for protocol v2.
func NewCosmicPlugin() *CosmicPlugin {
	info := sdk.PluginInfo{
		APIVersion:  sdk.APIVersion,
		Name:        "desktop-cosmic",
		Version:     version,
		Description: "COSMIC desktop environment configuration for DevEx",
		Author:      "DevEx Team",
		Repository:  "https://github.com/jameswlane/devex",
		Tags:        []string{"desktop", "cosmic", "linux", "system76", "rust"},
		Provides:    []string{"cosmic"},
		Roles:       []string{"desktop"},
		Requires:    []string{},
		Schemas:     []string{},
		Commands: []sdk.PluginCommand{
			{
				Name:        "configure",
				Description: "Configure COSMIC desktop settings",
				Usage:       "Apply DevEx COSMIC desktop configuration including themes, panels, and settings",
			},
			{
				Name:        "set-background",
				Description: "Set desktop wallpaper",
				Usage:       "Set COSMIC desktop wallpaper from a file path or URL",
			},
			{
				Name:        "configure-panel",
				Description: "Configure COSMIC panel",
				Usage:       "Configure COSMIC panel appearance and behavior",
			},
			{
				Name:        "configure-comp",
				Description: "Configure COSMIC compositor",
				Usage:       "Configure COSMIC compositor and window management",
			},
			{
				Name:        "apply-theme",
				Description: "Apply COSMIC themes",
				Usage:       "Apply COSMIC themes and appearance settings",
			},
			{
				Name:        "backup",
				Description: "Backup current COSMIC settings",
				Usage:       "Create a backup of current COSMIC configuration",
			},
			{
				Name:        "restore",
				Description: "Restore COSMIC settings from backup",
				Usage:       "Restore COSMIC configuration from a previous backup",
			},
		},
	}

	plugin := &CosmicPlugin{
		BasePlugin: sdk.NewBasePlugin(info),
	}
	plugin.initProvider(info)
	return plugin
}

func (p *CosmicPlugin) initProvider(info sdk.PluginInfo) {
	prov := sdk.NewProvider[CosmicItem, CosmicSettings](info)
	prov.Handle("configure", noArguments(p.handleConfigure))
	prov.Handle("set-background", p.handleSetBackground)
	prov.Handle("configure-panel", noArguments(p.handleConfigurePanel))
	prov.Handle("configure-comp", noArguments(p.handleConfigureComp))
	prov.Handle("apply-theme", p.handleApplyTheme)
	prov.Handle("backup", p.handleBackup)
	prov.Handle("restore", p.handleRestore)
	prov.HandleDescribe(describeNoArguments(p.handleDescribe, "configure", "configure-panel", "configure-comp"))
	p.provider = prov
}

// Info returns the plugin's protocol v2 manifest.
func (p *CosmicPlugin) Info() sdk.PluginInfo {
	if p.provider != nil {
		return p.provider.Info()
	}
	return p.BasePlugin.Info()
}

// ExecuteRequest dispatches a protocol v2 request.
func (p *CosmicPlugin) ExecuteRequest(ctx context.Context, req sdk.Request, emitter *sdk.EventEmitter) ([]sdk.Result, error) {
	if p.provider == nil {
		p.initProvider(p.BasePlugin.Info())
	}
	return p.provider.ExecuteRequest(ctx, req, emitter)
}

func (p *CosmicPlugin) handleDescribe(_ context.Context, _ *sdk.CommandContext, targetCommand string, _ []CosmicItem, _ CosmicSettings) (sdk.Description, error) {
	desc := sdk.Description{
		SchemaVersion: sdk.DescriptionSchemaVersion,
		Plugin:        p.Info().Name,
		Command:       targetCommand,
		Actions:       []sdk.PlannedAction{},
	}
	configDir := filepath.Join(os.Getenv("HOME"), ".config", "cosmic")
	switch targetCommand {
	case "configure":
		for _, name := range []string{"com.system76.CosmicPanel.ron", "com.system76.CosmicBackground.ron", "com.system76.CosmicComp.ron"} {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionFile,
				Target: filepath.Join(configDir, name),
				Scope:  sdk.ScopeUser,
				Detail: "Write COSMIC configuration file",
			})
		}
		return desc, nil
	case "configure-panel":
		desc.Actions = append(desc.Actions, sdk.PlannedAction{
			Kind:   sdk.ActionFile,
			Target: filepath.Join(configDir, "com.system76.CosmicPanel.ron"),
			Scope:  sdk.ScopeUser,
			Detail: "Write COSMIC panel configuration file",
		})
		return desc, nil
	case "configure-comp":
		desc.Actions = append(desc.Actions, sdk.PlannedAction{
			Kind:   sdk.ActionFile,
			Target: filepath.Join(configDir, "com.system76.CosmicComp.ron"),
			Scope:  sdk.ScopeUser,
			Detail: "Write COSMIC compositor configuration file",
		})
		return desc, nil
	default:
		return sdk.Description{}, sdk.ErrDescribeUnsupported
	}
}

func (p *CosmicPlugin) requireCosmic() error {
	if !isCosmicAvailable() {
		return fmt.Errorf("COSMIC desktop environment is not available on this system")
	}
	return nil
}

// isCosmicAvailable checks if COSMIC is available.
func isCosmicAvailable() bool {
	if !sdk.CommandExists("cosmic-settings") && !sdk.CommandExists("cosmic-panel") {
		return false
	}
	desktop := os.Getenv("XDG_CURRENT_DESKTOP")
	sessionType := os.Getenv("XDG_SESSION_DESKTOP")
	compositor := os.Getenv("XDG_SESSION_TYPE")

	return strings.Contains(strings.ToLower(desktop), "cosmic") ||
		strings.Contains(strings.ToLower(sessionType), "cosmic") ||
		(compositor == "wayland" && sdk.CommandExists("cosmic-comp"))
}

func (p *CosmicPlugin) handleConfigure(_ context.Context, cc *sdk.CommandContext, _ []CosmicItem, _ CosmicSettings) ([]sdk.Result, error) {
	if err := p.requireCosmic(); err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: "configure", Status: sdk.StatusPlanned}}, nil
	}
	fmt.Println("Configuring COSMIC desktop environment...")

	configDir := filepath.Join(os.Getenv("HOME"), ".config", "cosmic")
	if err := os.MkdirAll(configDir, 0755); err != nil {
		return nil, fmt.Errorf("failed to create COSMIC config directory: %w", err)
	}
	fmt.Println("✓ Created COSMIC configuration directory")

	var batch settingsBatch
	var changes []sdk.Change
	if c, err := p.configureCosmicPanel(); batch.record(err) != nil {
		fmt.Printf("Warning: Failed to configure panel: %v\n", err)
	} else {
		fmt.Println("✓ Configured COSMIC panel")
		changes = append(changes, c...)
	}
	if c, err := p.configureCosmicDesktop(); batch.record(err) != nil {
		fmt.Printf("Warning: Failed to configure desktop: %v\n", err)
	} else {
		fmt.Println("✓ Configured COSMIC desktop")
		changes = append(changes, c...)
	}
	if c, err := p.configureCosmicCompositor(); batch.record(err) != nil {
		fmt.Printf("Warning: Failed to configure compositor: %v\n", err)
	} else {
		fmt.Println("✓ Configured COSMIC compositor")
		changes = append(changes, c...)
	}

	if err := batch.err("cosmic configuration"); err != nil {
		return nil, err
	}

	status := settingsfile.Status(changes)
	if batch.failed > 0 {
		status = sdk.StatusInstalled
	}
	fmt.Println("COSMIC configuration complete!")
	fmt.Println("Note: COSMIC is still in alpha. Some features may be experimental.")
	return []sdk.Result{{Item: "configure", Status: status, Changes: changes}}, nil
}

// configureCosmicPanel creates basic panel configuration.
func (p *CosmicPlugin) configureCosmicPanel() ([]sdk.Change, error) {
	configDir := filepath.Join(os.Getenv("HOME"), ".config", "cosmic")
	panelConfig := filepath.Join(configDir, "com.system76.CosmicPanel.ron")

	panelSettings := `(
    output: "default",
    layer: Top,
    anchor: (
        top: true,
        bottom: false,
        left: true,
        right: true,
    ),
    size: (
        width: 0,
        height: 32,
    ),
    margin: (
        top: 0,
        bottom: 0,
        left: 0,
        right: 0,
    ),
    applets: [
        (
            id: "cosmic-applet-launcher",
            config: {},
        ),
        (
            id: "cosmic-applet-workspaces",
            config: {},
        ),
        (
            id: "cosmic-applet-time",
            config: {},
        ),
        (
            id: "cosmic-applet-system-tray",
            config: {},
        ),
        (
            id: "cosmic-applet-network",
            config: {},
        ),
        (
            id: "cosmic-applet-battery",
            config: {},
        ),
        (
            id: "cosmic-applet-audio",
            config: {},
        ),
    ],
)`

	return settingsfile.Replace(panelConfig, panelSettings)
}

// configureCosmicDesktop creates basic desktop configuration.
func (p *CosmicPlugin) configureCosmicDesktop() ([]sdk.Change, error) {
	configDir := filepath.Join(os.Getenv("HOME"), ".config", "cosmic")
	desktopConfig := filepath.Join(configDir, "com.system76.CosmicBackground.ron")

	desktopSettings := `(
    wallpaper: Some("/usr/share/backgrounds/cosmic/default.png"),
    mode: Zoom,
    color_background: (0.0, 0.0, 0.0, 1.0),
)`

	return settingsfile.Replace(desktopConfig, desktopSettings)
}

// configureCosmicCompositor creates basic compositor configuration.
func (p *CosmicPlugin) configureCosmicCompositor() ([]sdk.Change, error) {
	configDir := filepath.Join(os.Getenv("HOME"), ".config", "cosmic")
	compConfig := filepath.Join(configDir, "com.system76.CosmicComp.ron")

	compSettings := `(
    border_radius: 12,
    gaps: (
        inner: 8,
        outer: 8,
    ),
    active_hint: true,
    focus_follows_cursor: false,
    cursor_follows_focus: false,
    workspaces: [
        "Workspace 1",
        "Workspace 2",
        "Workspace 3",
        "Workspace 4",
    ],
)`

	return settingsfile.Replace(compConfig, compSettings)
}

func (p *CosmicPlugin) handleSetBackground(_ context.Context, cc *sdk.CommandContext, items []CosmicItem, settings CosmicSettings) ([]sdk.Result, error) {
	if err := oneValue(cc, len(items), "image", "wallpaper", firstNonEmpty(settings.Wallpaper, settings.Path)); err != nil {
		return nil, err
	}
	if err := p.requireCosmic(); err != nil {
		return nil, err
	}
	wallpaperPath := firstNonEmpty(settings.Wallpaper, settings.Path, itemPath(items))
	if wallpaperPath == "" {
		return nil, fmt.Errorf("please provide a path to the wallpaper image")
	}
	if _, err := os.Stat(wallpaperPath); err != nil {
		return nil, fmt.Errorf("wallpaper file not found: %s", wallpaperPath)
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: wallpaperPath, Status: sdk.StatusPlanned}}, nil
	}

	absPath, err := filepath.Abs(wallpaperPath)
	if err != nil {
		return nil, fmt.Errorf("failed to get absolute path: %w", err)
	}

	configDir := filepath.Join(os.Getenv("HOME"), ".config", "cosmic")
	desktopConfig := filepath.Join(configDir, "com.system76.CosmicBackground.ron")
	wallpaper := `Some("` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(absPath) + `")`
	backgroundSettings := fmt.Sprintf(`(
    wallpaper: %s,
    mode: Zoom,
    color_background: (0.0, 0.0, 0.0, 1.0),
)`, wallpaper)

	changes, err := settingsfile.Edit(desktopConfig, func(old string) string {
		if edited, ok := setRONField(old, "wallpaper", wallpaper); ok {
			return edited
		}
		return backgroundSettings
	})
	if err != nil {
		return nil, fmt.Errorf("failed to set wallpaper: %w", err)
	}

	fmt.Printf("✓ Wallpaper set to: %s\n", wallpaperPath)
	fmt.Println("Note: You may need to restart COSMIC for changes to take effect.")
	return []sdk.Result{{
		Item:    wallpaperPath,
		Status:  settingsfile.Status(changes),
		Changes: changes,
	}}, nil
}

func (p *CosmicPlugin) handleConfigurePanel(_ context.Context, cc *sdk.CommandContext, _ []CosmicItem, _ CosmicSettings) ([]sdk.Result, error) {
	if err := p.requireCosmic(); err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: "configure-panel", Status: sdk.StatusPlanned}}, nil
	}
	fmt.Println("Configuring COSMIC panel...")

	changes, err := p.configureCosmicPanel()
	if err != nil {
		return nil, fmt.Errorf("failed to configure panel: %w", err)
	}

	fmt.Println("Panel configuration complete!")
	fmt.Println("Note: You may need to restart cosmic-panel for changes to take effect:")
	fmt.Println("  systemctl --user restart cosmic-panel")
	return []sdk.Result{{
		Item:    "configure-panel",
		Status:  settingsfile.Status(changes),
		Changes: changes,
	}}, nil
}

func (p *CosmicPlugin) handleConfigureComp(_ context.Context, cc *sdk.CommandContext, _ []CosmicItem, _ CosmicSettings) ([]sdk.Result, error) {
	if err := p.requireCosmic(); err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: "configure-comp", Status: sdk.StatusPlanned}}, nil
	}
	fmt.Println("Configuring COSMIC compositor...")

	changes, err := p.configureCosmicCompositor()
	if err != nil {
		return nil, fmt.Errorf("failed to configure compositor: %w", err)
	}

	fmt.Println("Compositor configuration complete!")
	fmt.Println("Note: You may need to restart the compositor for changes to take effect:")
	fmt.Println("  systemctl --user restart cosmic-comp")
	return []sdk.Result{{
		Item:    "configure-comp",
		Status:  settingsfile.Status(changes),
		Changes: changes,
	}}, nil
}

func (p *CosmicPlugin) handleApplyTheme(_ context.Context, cc *sdk.CommandContext, items []CosmicItem, settings CosmicSettings) ([]sdk.Result, error) {
	if err := oneValue(cc, len(items), "theme", "theme", firstNonEmpty(settings.Theme)); err != nil {
		return nil, err
	}
	if err := p.requireCosmic(); err != nil {
		return nil, err
	}
	rawTheme := firstNonEmpty(settings.Theme, itemTheme(items))
	if rawTheme == "" {
		return nil, fmt.Errorf("please provide a theme name (light, dark, cosmic-light, or cosmic-dark)")
	}
	var isDark bool
	switch strings.ToLower(strings.TrimSpace(rawTheme)) {
	case "dark", "cosmic-dark":
		isDark = true
	case "light", "cosmic-light":
		isDark = false
	default:
		return nil, fmt.Errorf("unsupported theme %q; use light, dark, cosmic-light, or cosmic-dark", rawTheme)
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: rawTheme, Status: sdk.StatusPlanned}}, nil
	}
	fmt.Printf("Applying theme: %s\n", rawTheme)

	configDir := filepath.Join(os.Getenv("HOME"), ".config", "cosmic")
	themeConfig := filepath.Join(configDir, "com.system76.CosmicTheme.ron")

	themeMode, windowHint := "Light", "Some((1.0, 1.0, 1.0, 0.9))"
	if isDark {
		themeMode, windowHint = "Dark", "Some((0.1, 0.1, 0.1, 0.9))"
	}
	changes, err := settingsfile.Edit(themeConfig, func(old string) string {
		if hinted, ok := setRONField(old, "window_hint", windowHint); ok {
			if edited, ok := setRONField(hinted, "theme_mode", themeMode); ok {
				return edited
			}
		}
		return fmt.Sprintf(`(
    theme_mode: %s,
    accent_color: Some((0.2, 0.6, 1.0, 1.0)),
    window_hint: %s,
)`, themeMode, windowHint)
	})
	if err != nil {
		return nil, fmt.Errorf("failed to apply theme: %w", err)
	}

	fmt.Printf("✓ Theme '%s' applied successfully!\n", rawTheme)
	fmt.Println("Note: You may need to restart COSMIC session for theme changes to take effect.")
	return []sdk.Result{{
		Item:    rawTheme,
		Status:  settingsfile.Status(changes),
		Changes: changes,
	}}, nil
}

func (p *CosmicPlugin) handleBackup(ctx context.Context, cc *sdk.CommandContext, items []CosmicItem, settings CosmicSettings) ([]sdk.Result, error) {
	if err := oneDirectory(cc, len(items), firstNonEmpty(settings.BackupDir, settings.Path)); err != nil {
		return nil, err
	}
	if err := p.requireCosmic(); err != nil {
		return nil, err
	}
	backupDir := firstNonEmpty(settings.BackupDir, settings.Path, itemPath(items))
	isDefault := backupDir == ""
	if isDefault {
		backupDir = filepath.Join(sdk.PathsForHome("").Backups(), "cosmic")
	}
	if cc.Options.DryRun {
		return cc.ItemResults("backup", sdk.Result{Status: sdk.StatusPlanned}), nil
	}

	if err := settingsfile.MakeBackupDir(backupDir, isDefault); err != nil {
		return nil, fmt.Errorf("failed to create backup directory: %w", err)
	}

	backupFile, err := settingsfile.NewBackup(backupDir, "cosmic-settings-", ".tar.gz")
	if err != nil {
		return nil, fmt.Errorf("failed to create backup file: %w", err)
	}
	fmt.Printf("Creating backup at: %s\n", backupFile)

	cmd := exec.CommandContext(ctx, "tar", "-czf", backupFile, "-C", filepath.Join(os.Getenv("HOME"), ".config"), "cosmic")
	if err := cmd.Run(); err != nil {
		_ = os.Remove(backupFile)
		return nil, fmt.Errorf("failed to create backup: %w", err)
	}

	settingsfile.TightenBackups(backupDir, "cosmic-settings-", ".tar.gz")
	fmt.Printf("✓ Backup created successfully: %s\n", backupFile)
	return cc.ItemResults("backup", sdk.Result{
		Status:  sdk.StatusInstalled,
		Changes: []sdk.Change{{Kind: "file", Action: "create", Name: backupFile}},
	}), nil
}

func (p *CosmicPlugin) handleRestore(ctx context.Context, cc *sdk.CommandContext, items []CosmicItem, settings CosmicSettings) ([]sdk.Result, error) {
	if err := oneValue(cc, len(items), "backup file", "backup-file", firstNonEmpty(settings.BackupFile, settings.Path)); err != nil {
		return nil, err
	}
	if err := p.requireCosmic(); err != nil {
		return nil, err
	}
	backupFile := firstNonEmpty(settings.BackupFile, settings.Path, itemPath(items))
	if backupFile == "" {
		return nil, fmt.Errorf("please provide path to backup file")
	}
	if _, err := os.Stat(backupFile); err != nil {
		return nil, fmt.Errorf("backup file not found: %s", backupFile)
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: backupFile, Status: sdk.StatusPlanned}}, nil
	}

	fmt.Printf("Restoring from backup: %s\n", backupFile)
	fmt.Println("WARNING: This will overwrite your current COSMIC settings!")
	fmt.Print("Continue? [y/N]: ")

	response, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && (!errors.Is(err, io.EOF) || response == "") {
		return nil, fmt.Errorf("failed to read user input: %w", err)
	}
	if strings.ToLower(strings.TrimSpace(response)) != "y" {
		fmt.Println("Restore cancelled.")
		return []sdk.Result{{Item: backupFile, Status: sdk.StatusSkipped}}, nil
	}

	cmd := exec.CommandContext(ctx, "tar", "-xzf", backupFile, "-C", filepath.Join(os.Getenv("HOME"), ".config"))
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("failed to restore settings: %w", err)
	}

	fmt.Println("✓ Settings restored successfully!")
	fmt.Println("You may need to restart COSMIC session for all changes to take effect.")
	return []sdk.Result{{
		Item:    backupFile,
		Status:  sdk.StatusInstalled,
		Changes: []sdk.Change{{Kind: "file", Action: "restore", Name: backupFile}},
	}}, nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func itemPath(items []CosmicItem) string {
	if len(items) == 0 {
		return ""
	}
	return firstNonEmpty(items[0].Path, items[0].ID)
}

func itemTheme(items []CosmicItem) string {
	if len(items) == 0 {
		return ""
	}
	return firstNonEmpty(items[0].Theme, items[0].ID)
}

func main() {
	sdk.Serve(NewCosmicPlugin())
}
