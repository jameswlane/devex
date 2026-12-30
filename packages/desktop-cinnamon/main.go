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

// CinnamonItem is a typed per-item payload accepted by desktop-cinnamon commands.
type CinnamonItem struct {
	ID    string `json:"id,omitempty"`
	Path  string `json:"path,omitempty"`
	Theme string `json:"theme,omitempty"`
}

// CinnamonSettings holds provider-wide settings for desktop-cinnamon commands.
type CinnamonSettings struct {
	Wallpaper  string `json:"wallpaper,omitempty"`
	Theme      string `json:"theme,omitempty"`
	Path       string `json:"path,omitempty"`
	BackupDir  string `json:"backup_dir,omitempty"`
	BackupFile string `json:"backup_file,omitempty"`
}

// CinnamonPlugin implements Cinnamon desktop environment configuration over protocol v2.
type CinnamonPlugin struct {
	*sdk.BasePlugin
	provider *sdk.Provider[CinnamonItem, CinnamonSettings]
}

type gsettingEntry struct {
	schema string
	key    string
	value  string
}

var cinnamonConfigureSettings = []gsettingEntry{
	// Panel settings
	{"org.cinnamon", "panel-height", "32"},
	{"org.cinnamon", "panel-zone-text-sizes", "{'left': 0, 'center': 0, 'right': 0}"},
	// Desktop settings
	{"org.cinnamon.desktop.interface", "clock-show-seconds", "false"},
	{"org.cinnamon.desktop.interface", "clock-show-date", "true"},
	// Window management
	{"org.cinnamon.desktop.wm.preferences", "button-layout", "close,minimize,maximize:menu"},
	{"org.cinnamon.desktop.wm.preferences", "titlebar-font", "Sans Bold 10"},
	// Theme settings
	{"org.cinnamon.theme", "name", "cinnamon"},
	{"org.cinnamon.desktop.interface", "gtk-theme", "Mint-Y"},
	{"org.cinnamon.desktop.interface", "icon-theme", "Mint-Y"},
	// Sound settings
	{"org.cinnamon.desktop.sound", "event-sounds", "false"},
}

var cinnamonPanelSettings = []gsettingEntry{
	{"org.cinnamon", "panel-height", "32"},
	{"org.cinnamon", "panel-edit-mode", "false"},
	{"org.cinnamon", "panel-autohide", "false"},
	{"org.cinnamon", "panel-zone-icon-sizes", "{'left': 24, 'center': 24, 'right': 24}"},
}

// NewCinnamonPlugin creates a new Cinnamon plugin wired for protocol v2.
func NewCinnamonPlugin() *CinnamonPlugin {
	info := sdk.PluginInfo{
		APIVersion:  sdk.APIVersion,
		Name:        "desktop-cinnamon",
		Version:     version,
		Description: "Cinnamon desktop environment configuration for DevEx",
		Author:      "DevEx Team",
		Repository:  "https://github.com/jameswlane/devex",
		Tags:        []string{"desktop", "cinnamon", "linux", "mint"},
		Provides:    []string{"cinnamon"},
		Roles:       []string{"desktop"},
		Requires:    []string{},
		Schemas:     []string{},
		Commands: []sdk.PluginCommand{
			{
				Name:        "configure",
				Description: "Configure Cinnamon desktop settings",
				Usage:       "Apply DevEx Cinnamon desktop configuration including themes, applets, and settings",
			},
			{
				Name:        "set-background",
				Description: "Set desktop wallpaper",
				Usage:       "Set Cinnamon desktop wallpaper from a file path or URL",
			},
			{
				Name:        "configure-panel",
				Description: "Configure Cinnamon panel",
				Usage:       "Configure Cinnamon panel appearance and behavior",
			},
			{
				Name:        "install-applets",
				Description: "Install Cinnamon applets",
				Usage:       "Install and configure Cinnamon desktop applets",
			},
			{
				Name:        "apply-theme",
				Description: "Apply Cinnamon themes",
				Usage:       "Apply GTK, icon, and Cinnamon themes",
			},
			{
				Name:        "backup",
				Description: "Backup current Cinnamon settings",
				Usage:       "Create a backup of current Cinnamon configuration",
			},
			{
				Name:        "restore",
				Description: "Restore Cinnamon settings from backup",
				Usage:       "Restore Cinnamon configuration from a previous backup",
			},
		},
	}

	plugin := &CinnamonPlugin{
		BasePlugin: sdk.NewBasePlugin(info),
	}
	plugin.initProvider(info)
	return plugin
}

func (p *CinnamonPlugin) initProvider(info sdk.PluginInfo) {
	prov := sdk.NewProvider[CinnamonItem, CinnamonSettings](info)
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
func (p *CinnamonPlugin) Info() sdk.PluginInfo {
	if p.provider != nil {
		return p.provider.Info()
	}
	return p.BasePlugin.Info()
}

// ExecuteRequest dispatches a protocol v2 request.
func (p *CinnamonPlugin) ExecuteRequest(ctx context.Context, req sdk.Request, emitter *sdk.EventEmitter) ([]sdk.Result, error) {
	if p.provider == nil {
		p.initProvider(p.BasePlugin.Info())
	}
	return p.provider.ExecuteRequest(ctx, req, emitter)
}

func (p *CinnamonPlugin) handleDescribe(_ context.Context, _ *sdk.CommandContext, targetCommand string, _ []CinnamonItem, _ CinnamonSettings) (sdk.Description, error) {
	desc := sdk.Description{
		SchemaVersion: sdk.DescriptionSchemaVersion,
		Plugin:        p.Info().Name,
		Command:       targetCommand,
		Actions:       []sdk.PlannedAction{},
	}
	var entries []gsettingEntry
	switch targetCommand {
	case "configure":
		entries = cinnamonConfigureSettings
	case "configure-panel":
		entries = cinnamonPanelSettings
	default:
		return sdk.Description{}, sdk.ErrDescribeUnsupported
	}
	for _, cfg := range entries {
		desc.Actions = append(desc.Actions, sdk.PlannedAction{
			Kind:   sdk.ActionShell,
			Target: fmt.Sprintf("gsettings set %s %s %s", cfg.schema, cfg.key, cfg.value),
			Scope:  sdk.ScopeUser,
			Detail: "Apply Cinnamon desktop setting",
		})
	}
	return desc, nil
}

func (p *CinnamonPlugin) requireCinnamon() error {
	if !isCinnamonAvailable() {
		return fmt.Errorf("cinnamon desktop environment is not available on this system")
	}
	return nil
}

// isCinnamonAvailable checks if Cinnamon is available.
func isCinnamonAvailable() bool {
	if !sdk.CommandExists("gsettings") {
		return false
	}
	desktop := os.Getenv("XDG_CURRENT_DESKTOP")
	sessionType := os.Getenv("XDG_SESSION_DESKTOP")
	return strings.Contains(strings.ToLower(desktop), "cinnamon") ||
		strings.Contains(strings.ToLower(sessionType), "cinnamon")
}

func (p *CinnamonPlugin) handleConfigure(ctx context.Context, cc *sdk.CommandContext, _ []CinnamonItem, _ CinnamonSettings) ([]sdk.Result, error) {
	if err := p.requireCinnamon(); err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: "configure", Status: sdk.StatusPlanned}}, nil
	}
	fmt.Println("Configuring Cinnamon desktop environment...")

	var batch settingsBatch
	var changes []sdk.Change
	for _, config := range cinnamonConfigureSettings {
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
	if err := batch.err("cinnamon configuration"); err != nil {
		return nil, err
	}

	fmt.Println("Cinnamon configuration complete!")
	return []sdk.Result{{Item: "configure", Status: sdk.StatusInstalled, Changes: changes}}, nil
}

func (p *CinnamonPlugin) handleSetBackground(ctx context.Context, cc *sdk.CommandContext, items []CinnamonItem, settings CinnamonSettings) ([]sdk.Result, error) {
	if err := oneValue(cc, len(items), "image", "wallpaper", firstNonEmpty(settings.Wallpaper, settings.Path)); err != nil {
		return nil, err
	}
	if err := p.requireCinnamon(); err != nil {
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

	uri := fmt.Sprintf("file://%s", absPath)
	if err := setGSetting(ctx, "org.cinnamon.desktop.background", "picture-uri", uri); err != nil {
		return nil, fmt.Errorf("failed to set wallpaper: %w", err)
	}
	if err := setGSetting(ctx, "org.cinnamon.desktop.background", "picture-options", "zoom"); err != nil {
		fmt.Printf("Warning: Failed to set wallpaper options: %v\n", err)
	}

	fmt.Printf("✓ Wallpaper set to: %s\n", wallpaperPath)
	return []sdk.Result{{
		Item:    wallpaperPath,
		Status:  sdk.StatusInstalled,
		Changes: []sdk.Change{{Kind: "gsetting", Action: "set", Name: "org.cinnamon.desktop.background.picture-uri", Detail: map[string]any{"path": wallpaperPath}}},
	}}, nil
}

func (p *CinnamonPlugin) handleConfigurePanel(ctx context.Context, cc *sdk.CommandContext, _ []CinnamonItem, _ CinnamonSettings) ([]sdk.Result, error) {
	if err := p.requireCinnamon(); err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: "configure-panel", Status: sdk.StatusPlanned}}, nil
	}
	fmt.Println("Configuring Cinnamon panel...")

	var batch settingsBatch
	var changes []sdk.Change
	for _, config := range cinnamonPanelSettings {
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
	if err := batch.err("cinnamon panel configuration"); err != nil {
		return nil, err
	}

	fmt.Println("Panel configuration complete!")
	return []sdk.Result{{Item: "configure-panel", Status: sdk.StatusInstalled, Changes: changes}}, nil
}

func (p *CinnamonPlugin) handleInstallApplets(_ context.Context, cc *sdk.CommandContext, _ []CinnamonItem, _ CinnamonSettings) ([]sdk.Result, error) {
	if err := p.requireCinnamon(); err != nil {
		return nil, err
	}
	if !sdk.CommandExists("cinnamon") {
		return nil, fmt.Errorf("cinnamon command not found")
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: "install-applets", Status: sdk.StatusPlanned}}, nil
	}

	fmt.Println("Installing Cinnamon applets...")
	applets := []struct {
		name        string
		description string
	}{
		{name: "weather@mockturtl", description: "Weather applet with forecasts"},
		{name: "system-monitor@pixunil", description: "System resource monitor"},
		{name: "calendar@cinnamon.org", description: "Calendar with agenda view"},
		{name: "download-and-upload-speed@cardsurf", description: "Network speed monitor"},
	}

	fmt.Println("\nRecommended applets:")
	for i, applet := range applets {
		fmt.Printf("%d. %s - %s\n", i+1, applet.name, applet.description)
	}
	fmt.Println("\nNote: Applets can be installed through:")
	fmt.Println("1. System Settings > Applets > Download tab")
	fmt.Println("2. Cinnamon Spices website: https://cinnamon-spices.linuxmint.com/applets")
	fmt.Println("3. Right-click panel > Applets > Download")

	return []sdk.Result{{Item: "install-applets", Status: sdk.StatusInstalled}}, nil
}

func (p *CinnamonPlugin) handleApplyTheme(ctx context.Context, cc *sdk.CommandContext, items []CinnamonItem, settings CinnamonSettings) ([]sdk.Result, error) {
	if err := oneValue(cc, len(items), "theme", "theme", firstNonEmpty(settings.Theme)); err != nil {
		return nil, err
	}
	if err := p.requireCinnamon(); err != nil {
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

	if err := setGSetting(ctx, "org.cinnamon.desktop.interface", "gtk-theme", themeName); err != nil {
		return nil, fmt.Errorf("failed to set GTK theme: %w", err)
	}
	if strings.Contains(strings.ToLower(themeName), "icon") {
		if err := setGSetting(ctx, "org.cinnamon.desktop.interface", "icon-theme", themeName); err != nil {
			fmt.Printf("Warning: Failed to set icon theme: %v\n", err)
		}
	}
	if err := setGSetting(ctx, "org.cinnamon.theme", "name", themeName); err != nil {
		fmt.Printf("Note: Failed to set Cinnamon theme. Theme may not be installed.\n")
	}

	fmt.Printf("✓ Theme '%s' applied successfully!\n", themeName)
	return []sdk.Result{{
		Item:    themeName,
		Status:  sdk.StatusInstalled,
		Changes: []sdk.Change{{Kind: "gsetting", Action: "set", Name: "org.cinnamon.desktop.interface.gtk-theme", Detail: map[string]any{"theme": themeName}}},
	}}, nil
}

func (p *CinnamonPlugin) handleBackup(ctx context.Context, cc *sdk.CommandContext, items []CinnamonItem, settings CinnamonSettings) ([]sdk.Result, error) {
	if err := oneDirectory(cc, len(items), firstNonEmpty(settings.BackupDir, settings.Path)); err != nil {
		return nil, err
	}
	if err := p.requireCinnamon(); err != nil {
		return nil, err
	}
	backupDir := firstNonEmpty(settings.BackupDir, settings.Path, itemPath(items))
	isDefault := backupDir == ""
	if isDefault {
		backupDir = filepath.Join(sdk.PathsForHome("").Backups(), "cinnamon")
	}
	if cc.Options.DryRun {
		return cc.ItemResults("backup", sdk.Result{Status: sdk.StatusPlanned}), nil
	}

	if err := settingsfile.MakeBackupDir(backupDir, isDefault); err != nil {
		return nil, fmt.Errorf("failed to create backup directory: %w", err)
	}

	cmd := exec.CommandContext(ctx, "dconf", "dump", "/org/cinnamon/")
	output, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("failed to dump dconf settings: %w", err)
	}

	backupFile, err := settingsfile.NewBackup(backupDir, "cinnamon-settings-", ".conf")
	if err != nil {
		return nil, fmt.Errorf("failed to create backup file: %w", err)
	}
	fmt.Printf("Creating backup at: %s\n", backupFile)
	if err := os.WriteFile(backupFile, output, 0o600); err != nil {
		_ = os.Remove(backupFile)
		return nil, fmt.Errorf("failed to write backup file: %w", err)
	}

	settingsfile.TightenBackups(backupDir, "cinnamon-settings-", ".conf")
	fmt.Printf("✓ Backup created successfully: %s\n", backupFile)
	return cc.ItemResults("backup", sdk.Result{
		Status:  sdk.StatusInstalled,
		Changes: []sdk.Change{{Kind: "file", Action: "create", Name: backupFile}},
	}), nil
}

func (p *CinnamonPlugin) handleRestore(ctx context.Context, cc *sdk.CommandContext, items []CinnamonItem, settings CinnamonSettings) ([]sdk.Result, error) {
	if err := oneValue(cc, len(items), "backup file", "backup-file", firstNonEmpty(settings.BackupFile, settings.Path)); err != nil {
		return nil, err
	}
	if err := p.requireCinnamon(); err != nil {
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
	fmt.Println("WARNING: This will overwrite your current Cinnamon settings!")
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

	cmd := exec.CommandContext(ctx, "dconf", "load", "/org/cinnamon/")
	cmd.Stdin = strings.NewReader(string(data))
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("failed to restore dconf settings: %w", err)
	}

	fmt.Println("✓ Settings restored successfully!")
	fmt.Println("You may need to restart Cinnamon for all changes to take effect.")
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

func itemPath(items []CinnamonItem) string {
	if len(items) == 0 {
		return ""
	}
	return firstNonEmpty(items[0].Path, items[0].ID)
}

func itemTheme(items []CinnamonItem) string {
	if len(items) == 0 {
		return ""
	}
	return firstNonEmpty(items[0].Theme, items[0].ID)
}

// setGSetting sets a Cinnamon setting using gsettings.
func setGSetting(ctx context.Context, schema, key, value string) error {
	cmd := exec.CommandContext(ctx, "gsettings", "set", schema, key, value)
	return cmd.Run()
}

func main() {
	sdk.Serve(NewCinnamonPlugin())
}
