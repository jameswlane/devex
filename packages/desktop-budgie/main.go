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

// BudgieItem is a typed per-item payload accepted by desktop-budgie commands.
type BudgieItem struct {
	ID    string `json:"id,omitempty"`
	Path  string `json:"path,omitempty"`
	Theme string `json:"theme,omitempty"`
}

// BudgieSettings holds provider-wide settings for desktop-budgie commands.
type BudgieSettings struct {
	Wallpaper  string `json:"wallpaper,omitempty"`
	Theme      string `json:"theme,omitempty"`
	Path       string `json:"path,omitempty"`
	BackupDir  string `json:"backup_dir,omitempty"`
	BackupFile string `json:"backup_file,omitempty"`
}

// BudgiePlugin implements Budgie desktop environment configuration over protocol v2.
type BudgiePlugin struct {
	*sdk.BasePlugin
	provider *sdk.Provider[BudgieItem, BudgieSettings]
}

type gsettingEntry struct {
	schema string
	key    string
	value  string
}

var budgieConfigureSettings = []gsettingEntry{
	// Panel settings
	{"com.solus-project.budgie-panel", "dark-theme", "true"},
	{"com.solus-project.budgie-panel", "builtin-theme", "true"},
	// Desktop settings
	{"org.gnome.desktop.interface", "clock-show-seconds", "false"},
	{"org.gnome.desktop.interface", "clock-show-date", "true"},
	{"org.gnome.desktop.interface", "show-battery-percentage", "true"},
	// Window management
	{"org.gnome.desktop.wm.preferences", "button-layout", "appmenu:minimize,maximize,close"},
	{"org.gnome.desktop.wm.preferences", "titlebar-uses-system-font", "true"},
	// Theme settings
	{"org.gnome.desktop.interface", "gtk-theme", "Arc-Dark"},
	{"org.gnome.desktop.interface", "icon-theme", "Arc"},
	{"org.gnome.desktop.interface", "cursor-theme", "Adwaita"},
	// Sound settings
	{"org.gnome.desktop.sound", "event-sounds", "false"},
	// Raven settings (Budgie sidebar)
	{"com.solus-project.budgie-raven", "show-power-strip", "true"},
	{"com.solus-project.budgie-raven", "show-calendar-widget", "true"},
	{"com.solus-project.budgie-raven", "show-sound-output-widget", "true"},
}

var budgiePanelSettings = []gsettingEntry{
	{"com.solus-project.budgie-panel", "dark-theme", "true"},
	{"com.solus-project.budgie-panel", "builtin-theme", "true"},
	{"com.solus-project.budgie-panel", "migration-level", "1"},
}

// NewBudgiePlugin creates a new Budgie plugin wired for protocol v2.
func NewBudgiePlugin() *BudgiePlugin {
	info := sdk.PluginInfo{
		APIVersion:  sdk.APIVersion,
		Name:        "desktop-budgie",
		Version:     version,
		Description: "Budgie desktop environment configuration for DevEx",
		Author:      "DevEx Team",
		Repository:  "https://github.com/jameswlane/devex",
		Tags:        []string{"desktop", "budgie", "linux", "solus"},
		Provides:    []string{"budgie"},
		Roles:       []string{"desktop"},
		Requires:    []string{},
		Schemas:     []string{},
		Commands: []sdk.PluginCommand{
			{
				Name:        "configure",
				Description: "Configure Budgie desktop settings",
				Usage:       "Apply DevEx Budgie desktop configuration including themes, panel, and settings",
			},
			{
				Name:        "set-background",
				Description: "Set desktop wallpaper",
				Usage:       "Set Budgie desktop wallpaper from a file path or URL",
			},
			{
				Name:        "configure-panel",
				Description: "Configure Budgie panel",
				Usage:       "Configure Budgie panel appearance and behavior",
			},
			{
				Name:        "install-applets",
				Description: "Install Budgie applets",
				Usage:       "Install and configure Budgie desktop applets",
			},
			{
				Name:        "apply-theme",
				Description: "Apply Budgie themes",
				Usage:       "Apply GTK, icon, and Budgie themes",
			},
			{
				Name:        "backup",
				Description: "Backup current Budgie settings",
				Usage:       "Create a backup of current Budgie configuration",
			},
			{
				Name:        "restore",
				Description: "Restore Budgie settings from backup",
				Usage:       "Restore Budgie configuration from a previous backup",
			},
		},
	}

	plugin := &BudgiePlugin{
		BasePlugin: sdk.NewBasePlugin(info),
	}
	plugin.initProvider(info)
	return plugin
}

func (p *BudgiePlugin) initProvider(info sdk.PluginInfo) {
	prov := sdk.NewProvider[BudgieItem, BudgieSettings](info)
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
func (p *BudgiePlugin) Info() sdk.PluginInfo {
	if p.provider != nil {
		return p.provider.Info()
	}
	return p.BasePlugin.Info()
}

// ExecuteRequest dispatches a protocol v2 request.
func (p *BudgiePlugin) ExecuteRequest(ctx context.Context, req sdk.Request, emitter *sdk.EventEmitter) ([]sdk.Result, error) {
	if p.provider == nil {
		p.initProvider(p.BasePlugin.Info())
	}
	return p.provider.ExecuteRequest(ctx, req, emitter)
}

func (p *BudgiePlugin) handleDescribe(_ context.Context, _ *sdk.CommandContext, targetCommand string, _ []BudgieItem, _ BudgieSettings) (sdk.Description, error) {
	desc := sdk.Description{
		SchemaVersion: sdk.DescriptionSchemaVersion,
		Plugin:        p.Info().Name,
		Command:       targetCommand,
		Actions:       []sdk.PlannedAction{},
	}
	var entries []gsettingEntry
	switch targetCommand {
	case "configure":
		entries = budgieConfigureSettings
	case "configure-panel":
		entries = budgiePanelSettings
	default:
		return sdk.Description{}, sdk.ErrDescribeUnsupported
	}
	for _, cfg := range entries {
		desc.Actions = append(desc.Actions, sdk.PlannedAction{
			Kind:   sdk.ActionShell,
			Target: fmt.Sprintf("gsettings set %s %s %s", cfg.schema, cfg.key, cfg.value),
			Scope:  sdk.ScopeUser,
			Detail: "Apply Budgie desktop setting",
		})
	}
	return desc, nil
}

func (p *BudgiePlugin) requireBudgie() error {
	if !isBudgieAvailable() {
		return fmt.Errorf("budgie desktop environment is not available on this system")
	}
	return nil
}

// isBudgieAvailable checks if Budgie is available.
func isBudgieAvailable() bool {
	if !sdk.CommandExists("gsettings") {
		return false
	}
	desktop := os.Getenv("XDG_CURRENT_DESKTOP")
	sessionType := os.Getenv("XDG_SESSION_DESKTOP")
	return strings.Contains(strings.ToLower(desktop), "budgie") ||
		strings.Contains(strings.ToLower(sessionType), "budgie")
}

func (p *BudgiePlugin) handleConfigure(ctx context.Context, cc *sdk.CommandContext, _ []BudgieItem, _ BudgieSettings) ([]sdk.Result, error) {
	if err := p.requireBudgie(); err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: "configure", Status: sdk.StatusPlanned}}, nil
	}
	fmt.Println("Configuring Budgie desktop environment...")

	var batch settingsBatch
	var changes []sdk.Change
	for _, config := range budgieConfigureSettings {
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
	if err := batch.err("budgie configuration"); err != nil {
		return nil, err
	}

	fmt.Println("Budgie configuration complete!")
	return []sdk.Result{{Item: "configure", Status: sdk.StatusInstalled, Changes: changes}}, nil
}

func (p *BudgiePlugin) handleSetBackground(ctx context.Context, cc *sdk.CommandContext, items []BudgieItem, settings BudgieSettings) ([]sdk.Result, error) {
	if err := oneValue(cc, len(items), "image", "wallpaper", firstNonEmpty(settings.Wallpaper, settings.Path)); err != nil {
		return nil, err
	}
	if err := p.requireBudgie(); err != nil {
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
	if err := setGSetting(ctx, "org.gnome.desktop.background", "picture-uri", uri); err != nil {
		return nil, fmt.Errorf("failed to set wallpaper: %w", err)
	}
	if err := setGSetting(ctx, "org.gnome.desktop.background", "picture-uri-dark", uri); err != nil {
		fmt.Printf("Warning: Failed to set dark mode wallpaper: %v\n", err)
	}
	if err := setGSetting(ctx, "org.gnome.desktop.background", "picture-options", "zoom"); err != nil {
		fmt.Printf("Warning: Failed to set wallpaper options: %v\n", err)
	}

	fmt.Printf("✓ Wallpaper set to: %s\n", wallpaperPath)
	return []sdk.Result{{
		Item:    wallpaperPath,
		Status:  sdk.StatusInstalled,
		Changes: []sdk.Change{{Kind: "gsetting", Action: "set", Name: "org.gnome.desktop.background.picture-uri", Detail: map[string]any{"path": wallpaperPath}}},
	}}, nil
}

func (p *BudgiePlugin) handleConfigurePanel(ctx context.Context, cc *sdk.CommandContext, _ []BudgieItem, _ BudgieSettings) ([]sdk.Result, error) {
	if err := p.requireBudgie(); err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: "configure-panel", Status: sdk.StatusPlanned}}, nil
	}
	fmt.Println("Configuring Budgie panel...")

	var batch settingsBatch
	var changes []sdk.Change
	for _, config := range budgiePanelSettings {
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
	if err := batch.err("budgie panel configuration"); err != nil {
		return nil, err
	}

	fmt.Println("Panel configuration complete!")
	return []sdk.Result{{Item: "configure-panel", Status: sdk.StatusInstalled, Changes: changes}}, nil
}

func (p *BudgiePlugin) handleInstallApplets(_ context.Context, cc *sdk.CommandContext, _ []BudgieItem, _ BudgieSettings) ([]sdk.Result, error) {
	if err := p.requireBudgie(); err != nil {
		return nil, err
	}
	if !sdk.CommandExists("budgie-panel") {
		return nil, fmt.Errorf("budgie-panel command not found")
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: "install-applets", Status: sdk.StatusPlanned}}, nil
	}

	fmt.Println("Installing Budgie applets...")
	applets := []struct {
		name        string
		description string
	}{
		{name: "WeatherShow", description: "Weather information applet"},
		{name: "Workspace Switcher", description: "Switch between workspaces"},
		{name: "Night Light", description: "Blue light filter control"},
		{name: "Applications Menu", description: "Application launcher menu"},
		{name: "System Tray", description: "System tray for applications"},
	}

	fmt.Println("\nRecommended applets:")
	for i, applet := range applets {
		fmt.Printf("%d. %s - %s\n", i+1, applet.name, applet.description)
	}
	fmt.Println("\nNote: Applets can be managed through:")
	fmt.Println("1. Right-click panel > Panel settings > Applets")
	fmt.Println("2. Budgie Desktop Settings")
	fmt.Println("3. Install additional applets from package manager")

	return []sdk.Result{{Item: "install-applets", Status: sdk.StatusInstalled}}, nil
}

func (p *BudgiePlugin) handleApplyTheme(ctx context.Context, cc *sdk.CommandContext, items []BudgieItem, settings BudgieSettings) ([]sdk.Result, error) {
	if err := oneValue(cc, len(items), "theme", "theme", firstNonEmpty(settings.Theme)); err != nil {
		return nil, err
	}
	if err := p.requireBudgie(); err != nil {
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

	if err := setGSetting(ctx, "org.gnome.desktop.interface", "gtk-theme", themeName); err != nil {
		return nil, fmt.Errorf("failed to set GTK theme: %w", err)
	}
	if strings.Contains(strings.ToLower(themeName), "icon") {
		if err := setGSetting(ctx, "org.gnome.desktop.interface", "icon-theme", themeName); err != nil {
			fmt.Printf("Warning: Failed to set icon theme: %v\n", err)
		}
	}
	if strings.Contains(strings.ToLower(themeName), "dark") {
		if err := setGSetting(ctx, "com.solus-project.budgie-panel", "dark-theme", "true"); err != nil {
			fmt.Printf("Note: Failed to set Budgie panel theme.\n")
		}
	} else {
		if err := setGSetting(ctx, "com.solus-project.budgie-panel", "dark-theme", "false"); err != nil {
			fmt.Printf("Note: Failed to set Budgie panel theme.\n")
		}
	}

	fmt.Printf("✓ Theme '%s' applied successfully!\n", themeName)
	return []sdk.Result{{
		Item:    themeName,
		Status:  sdk.StatusInstalled,
		Changes: []sdk.Change{{Kind: "gsetting", Action: "set", Name: "org.gnome.desktop.interface.gtk-theme", Detail: map[string]any{"theme": themeName}}},
	}}, nil
}

func (p *BudgiePlugin) handleBackup(ctx context.Context, cc *sdk.CommandContext, items []BudgieItem, settings BudgieSettings) ([]sdk.Result, error) {
	if err := oneDirectory(cc, len(items), firstNonEmpty(settings.BackupDir, settings.Path)); err != nil {
		return nil, err
	}
	if err := p.requireBudgie(); err != nil {
		return nil, err
	}
	backupDir := firstNonEmpty(settings.BackupDir, settings.Path, itemPath(items))
	isDefault := backupDir == ""
	if isDefault {
		backupDir = filepath.Join(sdk.PathsForHome("").Backups(), "budgie")
	}
	if cc.Options.DryRun {
		return cc.ItemResults("backup", sdk.Result{Status: sdk.StatusPlanned}), nil
	}

	if err := settingsfile.MakeBackupDir(backupDir, isDefault); err != nil {
		return nil, fmt.Errorf("failed to create backup directory: %w", err)
	}

	cmd := exec.CommandContext(ctx, "dconf", "dump", "/com/solus-project/budgie-panel/")
	output, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("failed to dump dconf settings: %w", err)
	}

	backupFile, err := settingsfile.NewBackup(backupDir, "budgie-settings-", ".conf")
	if err != nil {
		return nil, fmt.Errorf("failed to create backup file: %w", err)
	}
	fmt.Printf("Creating backup at: %s\n", backupFile)
	if err := os.WriteFile(backupFile, output, 0o600); err != nil {
		_ = os.Remove(backupFile)
		return nil, fmt.Errorf("failed to write backup file: %w", err)
	}

	settingsfile.TightenBackups(backupDir, "budgie-settings-", ".conf")
	fmt.Printf("✓ Backup created successfully: %s\n", backupFile)
	return cc.ItemResults("backup", sdk.Result{
		Status:  sdk.StatusInstalled,
		Changes: []sdk.Change{{Kind: "file", Action: "create", Name: backupFile}},
	}), nil
}

func (p *BudgiePlugin) handleRestore(ctx context.Context, cc *sdk.CommandContext, items []BudgieItem, settings BudgieSettings) ([]sdk.Result, error) {
	if err := oneValue(cc, len(items), "backup file", "backup-file", firstNonEmpty(settings.BackupFile, settings.Path)); err != nil {
		return nil, err
	}
	if err := p.requireBudgie(); err != nil {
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
	fmt.Println("WARNING: This will overwrite your current Budgie settings!")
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

	cmd := exec.CommandContext(ctx, "dconf", "load", "/com/solus-project/budgie-panel/")
	cmd.Stdin = strings.NewReader(string(data))
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("failed to restore dconf settings: %w", err)
	}

	fmt.Println("✓ Settings restored successfully!")
	fmt.Println("You may need to restart Budgie for all changes to take effect.")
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

func itemPath(items []BudgieItem) string {
	if len(items) == 0 {
		return ""
	}
	return firstNonEmpty(items[0].Path, items[0].ID)
}

func itemTheme(items []BudgieItem) string {
	if len(items) == 0 {
		return ""
	}
	return firstNonEmpty(items[0].Theme, items[0].ID)
}

// setGSetting sets a Budgie setting using gsettings.
func setGSetting(ctx context.Context, schema, key, value string) error {
	cmd := exec.CommandContext(ctx, "gsettings", "set", schema, key, value)
	return cmd.Run()
}

func main() {
	sdk.Serve(NewBudgiePlugin())
}
