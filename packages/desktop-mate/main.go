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

// MATEItem is a typed per-item payload accepted by desktop-mate commands.
type MATEItem struct {
	ID    string `json:"id,omitempty"`
	Path  string `json:"path,omitempty"`
	Theme string `json:"theme,omitempty"`
}

// MATESettings holds provider-wide settings for desktop-mate commands.
type MATESettings struct {
	Wallpaper  string `json:"wallpaper,omitempty"`
	Theme      string `json:"theme,omitempty"`
	Path       string `json:"path,omitempty"`
	BackupDir  string `json:"backup_dir,omitempty"`
	BackupFile string `json:"backup_file,omitempty"`
}

// MATEPlugin implements MATE desktop environment configuration over protocol v2.
type MATEPlugin struct {
	*sdk.BasePlugin
	provider *sdk.Provider[MATEItem, MATESettings]
}

type gsettingEntry struct {
	schema string
	key    string
	value  string
}

var mateConfigureSettings = []gsettingEntry{
	// Panel settings
	{"org.mate.panel", "default-layout", "default"},
	{"org.mate.panel.general", "tooltips-enabled", "true"},
	{"org.mate.panel.general", "enable-animations", "true"},
	// Desktop settings
	{"org.mate.interface", "gtk-theme", "TraditionalOk"},
	{"org.mate.interface", "icon-theme", "mate"},
	{"org.mate.interface", "font-name", "Sans 10"},
	// Window management
	{"org.mate.Marco.general", "theme", "TraditionalOk"},
	{"org.mate.Marco.general", "button-layout", "menu:minimize,maximize,close"},
	{"org.mate.Marco.general", "focus-mode", "click"},
	{"org.mate.Marco.general", "auto-raise", "false"},
	// File manager settings
	{"org.mate.caja.preferences", "default-folder-viewer", "list-view"},
	{"org.mate.caja.preferences", "show-hidden-files", "false"},
	// Sound settings
	{"org.mate.sound", "event-sounds", "false"},
	// Session settings
	{"org.mate.session", "logout-prompt", "true"},
	{"org.mate.session", "auto-save-session", "false"},
	// Background settings
	{"org.mate.background", "picture-options", "zoom"},
	{"org.mate.background", "color-shading-type", "solid"},
	{"org.mate.background", "primary-color", "#58589191"},
}

var matePanelSettings = []gsettingEntry{
	{"org.mate.panel.general", "tooltips-enabled", "true"},
	{"org.mate.panel.general", "enable-animations", "true"},
	{"org.mate.panel.general", "show-program-list", "false"},
	{"org.mate.panel.general", "confirm-panel-removal", "true"},
}

// NewMATEPlugin creates a new MATE plugin wired for protocol v2.
func NewMATEPlugin() *MATEPlugin {
	info := sdk.PluginInfo{
		APIVersion:  sdk.APIVersion,
		Name:        "desktop-mate",
		Version:     version,
		Description: "MATE desktop environment configuration for DevEx",
		Author:      "DevEx Team",
		Repository:  "https://github.com/jameswlane/devex",
		Tags:        []string{"desktop", "mate", "linux", "gtk"},
		Provides:    []string{"mate"},
		Roles:       []string{"desktop"},
		Requires:    []string{},
		Schemas:     []string{},
		Commands: []sdk.PluginCommand{
			{
				Name:        "configure",
				Description: "Configure MATE desktop settings",
				Usage:       "Apply DevEx MATE desktop configuration including themes, panels, and settings",
			},
			{
				Name:        "set-background",
				Description: "Set desktop wallpaper",
				Usage:       "Set MATE desktop wallpaper from a file path or URL",
			},
			{
				Name:        "configure-panel",
				Description: "Configure MATE panel",
				Usage:       "Configure MATE panel appearance and behavior",
			},
			{
				Name:        "install-applets",
				Description: "Install MATE applets",
				Usage:       "Install and configure MATE desktop applets",
			},
			{
				Name:        "apply-theme",
				Description: "Apply MATE themes",
				Usage:       "Apply GTK, icon, and Marco themes",
			},
			{
				Name:        "backup",
				Description: "Backup current MATE settings",
				Usage:       "Create a backup of current MATE configuration",
			},
			{
				Name:        "restore",
				Description: "Restore MATE settings from backup",
				Usage:       "Restore MATE configuration from a previous backup",
			},
		},
	}

	plugin := &MATEPlugin{
		BasePlugin: sdk.NewBasePlugin(info),
	}
	plugin.initProvider(info)
	return plugin
}

func (p *MATEPlugin) initProvider(info sdk.PluginInfo) {
	prov := sdk.NewProvider[MATEItem, MATESettings](info)
	prov.Handle("configure", noArguments(p.handleConfigure))
	prov.Handle("set-background", p.handleSetBackground)
	prov.Handle("configure-panel", noArguments(p.handleConfigurePanel))
	prov.Handle("install-applets", noArguments(p.handleInstallApplets))
	prov.Handle("apply-theme", p.handleApplyTheme)
	prov.Handle("backup", p.handleBackup)
	prov.Handle("restore", p.handleRestore)
	prov.HandleDescribe(describeNoArguments(p.handleDescribe, "configure", "configure-panel"))
	p.provider = prov
}

// Info returns the plugin's protocol v2 manifest.
func (p *MATEPlugin) Info() sdk.PluginInfo {
	if p.provider != nil {
		return p.provider.Info()
	}
	return p.BasePlugin.Info()
}

// ExecuteRequest dispatches a protocol v2 request.
func (p *MATEPlugin) ExecuteRequest(ctx context.Context, req sdk.Request, emitter *sdk.EventEmitter) ([]sdk.Result, error) {
	if p.provider == nil {
		p.initProvider(p.BasePlugin.Info())
	}
	return p.provider.ExecuteRequest(ctx, req, emitter)
}

func (p *MATEPlugin) handleDescribe(_ context.Context, _ *sdk.CommandContext, targetCommand string, _ []MATEItem, _ MATESettings) (sdk.Description, error) {
	desc := sdk.Description{
		SchemaVersion: sdk.DescriptionSchemaVersion,
		Plugin:        p.Info().Name,
		Command:       targetCommand,
		Actions:       []sdk.PlannedAction{},
	}
	var entries []gsettingEntry
	switch targetCommand {
	case "configure":
		entries = mateConfigureSettings
	case "configure-panel":
		entries = append(append([]gsettingEntry{}, matePanelSettings...), gsettingEntry{"org.mate.panel", "default-layout", "default"})
	default:
		return sdk.Description{}, sdk.ErrDescribeUnsupported
	}
	for _, cfg := range entries {
		desc.Actions = append(desc.Actions, sdk.PlannedAction{
			Kind:   sdk.ActionShell,
			Target: fmt.Sprintf("gsettings set %s %s %s", cfg.schema, cfg.key, cfg.value),
			Scope:  sdk.ScopeUser,
			Detail: "Apply MATE desktop setting",
		})
	}
	return desc, nil
}

func (p *MATEPlugin) requireMATE() error {
	if !isMATEAvailable() {
		return fmt.Errorf("MATE desktop environment is not available on this system")
	}
	return nil
}

// isMATEAvailable checks if MATE is available.
func isMATEAvailable() bool {
	if !sdk.CommandExists("gsettings") {
		return false
	}
	desktop := os.Getenv("XDG_CURRENT_DESKTOP")
	sessionType := os.Getenv("XDG_SESSION_DESKTOP")
	return strings.Contains(strings.ToLower(desktop), "mate") ||
		strings.Contains(strings.ToLower(sessionType), "mate")
}

func (p *MATEPlugin) handleConfigure(ctx context.Context, cc *sdk.CommandContext, _ []MATEItem, _ MATESettings) ([]sdk.Result, error) {
	if err := p.requireMATE(); err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: "configure", Status: sdk.StatusPlanned}}, nil
	}
	fmt.Println("Configuring MATE desktop environment...")

	var batch settingsBatch
	var changes []sdk.Change
	for _, config := range mateConfigureSettings {
		if err := batch.record(setGSetting(ctx, config.schema, config.key, config.value)); err != nil {
			fmt.Printf("Warning: Failed to set %s.%s: %v\n", config.schema, config.key, err)
		} else {
			fmt.Printf("✓ Set %s.%s to %s\n", config.schema, config.key, config.value)
			changes = append(changes, sdk.Change{
				Kind:   "gsetting",
				Action: "set",
				Name:   config.schema + "." + config.key,
				Detail: map[string]any{"value": config.value},
			})
		}
	}
	if err := batch.err("mate configuration"); err != nil {
		return nil, err
	}

	fmt.Println("MATE configuration complete!")
	return []sdk.Result{{Item: "configure", Status: sdk.StatusInstalled, Changes: changes}}, nil
}

func (p *MATEPlugin) handleSetBackground(ctx context.Context, cc *sdk.CommandContext, items []MATEItem, settings MATESettings) ([]sdk.Result, error) {
	if err := oneValue(cc, len(items), "image", "wallpaper", firstNonEmpty(settings.Wallpaper, settings.Path)); err != nil {
		return nil, err
	}
	if err := p.requireMATE(); err != nil {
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

	if err := setGSetting(ctx, "org.mate.background", "picture-filename", absPath); err != nil {
		return nil, fmt.Errorf("failed to set wallpaper: %w", err)
	}
	if err := setGSetting(ctx, "org.mate.background", "picture-options", "zoom"); err != nil {
		fmt.Printf("Warning: Failed to set wallpaper options: %v\n", err)
	}
	if err := setGSetting(ctx, "org.mate.background", "draw-background", "true"); err != nil {
		fmt.Printf("Warning: Failed to enable wallpaper: %v\n", err)
	}

	fmt.Printf("✓ Wallpaper set to: %s\n", wallpaperPath)
	return []sdk.Result{{
		Item:    wallpaperPath,
		Status:  sdk.StatusInstalled,
		Changes: []sdk.Change{{Kind: "gsetting", Action: "set", Name: "org.mate.background.picture-filename", Detail: map[string]any{"path": wallpaperPath}}},
	}}, nil
}

func (p *MATEPlugin) handleConfigurePanel(ctx context.Context, cc *sdk.CommandContext, _ []MATEItem, _ MATESettings) ([]sdk.Result, error) {
	if err := p.requireMATE(); err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: "configure-panel", Status: sdk.StatusPlanned}}, nil
	}
	fmt.Println("Configuring MATE panel...")

	var batch settingsBatch
	var changes []sdk.Change
	for _, config := range matePanelSettings {
		if err := batch.record(setGSetting(ctx, config.schema, config.key, config.value)); err != nil {
			fmt.Printf("Warning: Failed to set %s.%s: %v\n", config.schema, config.key, err)
		} else {
			fmt.Printf("✓ Set %s to %s\n", config.key, config.value)
			changes = append(changes, sdk.Change{
				Kind:   "gsetting",
				Action: "set",
				Name:   config.schema + "." + config.key,
				Detail: map[string]any{"value": config.value},
			})
		}
	}

	if err := batch.record(setGSetting(ctx, "org.mate.panel", "default-layout", "default")); err != nil {
		fmt.Printf("Warning: Failed to set default panel layout: %v\n", err)
	} else {
		fmt.Println("✓ Set default panel layout")
		changes = append(changes, sdk.Change{
			Kind:   "gsetting",
			Action: "set",
			Name:   "org.mate.panel.default-layout",
			Detail: map[string]any{"value": "default"},
		})
	}
	if err := batch.err("mate panel configuration"); err != nil {
		return nil, err
	}

	fmt.Println("Panel configuration complete!")
	return []sdk.Result{{Item: "configure-panel", Status: sdk.StatusInstalled, Changes: changes}}, nil
}

func (p *MATEPlugin) handleInstallApplets(_ context.Context, cc *sdk.CommandContext, _ []MATEItem, _ MATESettings) ([]sdk.Result, error) {
	if err := p.requireMATE(); err != nil {
		return nil, err
	}
	if !sdk.CommandExists("mate-panel") {
		return nil, fmt.Errorf("mate-panel command not found")
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: "install-applets", Status: sdk.StatusPlanned}}, nil
	}

	fmt.Println("Installing MATE applets...")
	applets := []struct {
		name        string
		description string
	}{
		{name: "Clock", description: "Date and time display"},
		{name: "Window List", description: "Show running applications"},
		{name: "Notification Area", description: "System tray for applications"},
		{name: "Volume Control", description: "Audio volume control"},
		{name: "Network Manager", description: "Network connection manager"},
		{name: "Weather Report", description: "Weather information display"},
	}

	fmt.Println("\nRecommended applets:")
	for i, applet := range applets {
		fmt.Printf("%d. %s - %s\n", i+1, applet.name, applet.description)
	}
	fmt.Println("\nNote: Applets can be managed through:")
	fmt.Println("1. Right-click panel > Add to Panel")
	fmt.Println("2. MATE Control Center > Panels")
	fmt.Println("3. mate-panel-preferences command")

	return []sdk.Result{{Item: "install-applets", Status: sdk.StatusInstalled}}, nil
}

func (p *MATEPlugin) handleApplyTheme(ctx context.Context, cc *sdk.CommandContext, items []MATEItem, settings MATESettings) ([]sdk.Result, error) {
	if err := oneValue(cc, len(items), "theme", "theme", firstNonEmpty(settings.Theme)); err != nil {
		return nil, err
	}
	if err := p.requireMATE(); err != nil {
		return nil, err
	}
	themeName := firstNonEmpty(settings.Theme, itemTheme(items))
	if themeName == "" {
		return nil, fmt.Errorf("please provide a theme name")
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: themeName, Status: sdk.StatusPlanned}}, nil
	}
	fmt.Printf("Applying theme: %s\n", themeName)

	if err := setGSetting(ctx, "org.mate.interface", "gtk-theme", themeName); err != nil {
		return nil, fmt.Errorf("failed to set GTK theme: %w", err)
	}
	if strings.Contains(strings.ToLower(themeName), "icon") {
		if err := setGSetting(ctx, "org.mate.interface", "icon-theme", themeName); err != nil {
			fmt.Printf("Warning: Failed to set icon theme: %v\n", err)
		}
	}
	if err := setGSetting(ctx, "org.mate.Marco.general", "theme", themeName); err != nil {
		fmt.Printf("Note: Failed to set Marco theme. Theme may not be installed.\n")
	}

	fmt.Printf("✓ Theme '%s' applied successfully!\n", themeName)
	return []sdk.Result{{
		Item:    themeName,
		Status:  sdk.StatusInstalled,
		Changes: []sdk.Change{{Kind: "gsetting", Action: "set", Name: "org.mate.interface.gtk-theme", Detail: map[string]any{"theme": themeName}}},
	}}, nil
}

func (p *MATEPlugin) handleBackup(ctx context.Context, cc *sdk.CommandContext, items []MATEItem, settings MATESettings) ([]sdk.Result, error) {
	if err := oneDirectory(cc, len(items), firstNonEmpty(settings.BackupDir, settings.Path)); err != nil {
		return nil, err
	}
	if err := p.requireMATE(); err != nil {
		return nil, err
	}
	backupDir := firstNonEmpty(settings.BackupDir, settings.Path, itemPath(items))
	isDefault := backupDir == ""
	if isDefault {
		backupDir = filepath.Join(sdk.PathsForHome("").Backups(), "mate")
	}
	if cc.Options.DryRun {
		return cc.ItemResults("backup", sdk.Result{Status: sdk.StatusPlanned}), nil
	}

	if err := settingsfile.MakeBackupDir(backupDir, isDefault); err != nil {
		return nil, fmt.Errorf("failed to create backup directory: %w", err)
	}

	cmd := exec.CommandContext(ctx, "dconf", "dump", "/org/mate/")
	output, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("failed to dump dconf settings: %w", err)
	}

	backupFile, err := settingsfile.NewBackup(backupDir, "mate-settings-", ".conf")
	if err != nil {
		return nil, fmt.Errorf("failed to create backup file: %w", err)
	}
	fmt.Printf("Creating backup at: %s\n", backupFile)
	if err := os.WriteFile(backupFile, output, 0o600); err != nil {
		_ = os.Remove(backupFile)
		return nil, fmt.Errorf("failed to write backup file: %w", err)
	}

	settingsfile.TightenBackups(backupDir, "mate-settings-", ".conf")
	fmt.Printf("✓ Backup created successfully: %s\n", backupFile)
	return cc.ItemResults("backup", sdk.Result{
		Status:  sdk.StatusInstalled,
		Changes: []sdk.Change{{Kind: "file", Action: "create", Name: backupFile}},
	}), nil
}

func (p *MATEPlugin) handleRestore(ctx context.Context, cc *sdk.CommandContext, items []MATEItem, settings MATESettings) ([]sdk.Result, error) {
	if err := oneValue(cc, len(items), "backup file", "backup-file", firstNonEmpty(settings.BackupFile, settings.Path)); err != nil {
		return nil, err
	}
	if err := p.requireMATE(); err != nil {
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
	fmt.Println("WARNING: This will overwrite your current MATE settings!")
	fmt.Print("Continue? [y/N]: ")

	response, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && (!errors.Is(err, io.EOF) || response == "") {
		return nil, fmt.Errorf("failed to read user input: %w", err)
	}
	if strings.ToLower(strings.TrimSpace(response)) != "y" {
		fmt.Println("Restore cancelled.")
		return []sdk.Result{{Item: backupFile, Status: sdk.StatusSkipped}}, nil
	}

	data, err := os.ReadFile(backupFile)
	if err != nil {
		return nil, fmt.Errorf("failed to read backup file: %w", err)
	}

	cmd := exec.CommandContext(ctx, "dconf", "load", "/org/mate/")
	cmd.Stdin = strings.NewReader(string(data))
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("failed to restore dconf settings: %w", err)
	}

	fmt.Println("✓ Settings restored successfully!")
	fmt.Println("You may need to restart MATE for all changes to take effect.")
	return []sdk.Result{{
		Item:    backupFile,
		Status:  sdk.StatusInstalled,
		Changes: []sdk.Change{{Kind: "dconf", Action: "restore", Name: backupFile}},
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

func itemPath(items []MATEItem) string {
	if len(items) == 0 {
		return ""
	}
	return firstNonEmpty(items[0].Path, items[0].ID)
}

func itemTheme(items []MATEItem) string {
	if len(items) == 0 {
		return ""
	}
	return firstNonEmpty(items[0].Theme, items[0].ID)
}

// setGSetting sets a MATE setting using gsettings.
func setGSetting(ctx context.Context, schema, key, value string) error {
	cmd := exec.CommandContext(ctx, "gsettings", "set", schema, key, value)
	return cmd.Run()
}

func main() {
	sdk.Serve(NewMATEPlugin())
}
