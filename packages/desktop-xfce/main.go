package main

import (
	"context"
	"encoding/xml"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/settingsfile"
)

var version = "dev" // Set by goreleaser

// XFCEItem is a typed per-item payload accepted by desktop-xfce commands.
type XFCEItem struct {
	ID    string `json:"id,omitempty"`
	Path  string `json:"path,omitempty"`
	Theme string `json:"theme,omitempty"`
}

// XFCESettings holds provider-wide settings for desktop-xfce commands.
type XFCESettings struct {
	Wallpaper  string `json:"wallpaper,omitempty"`
	Theme      string `json:"theme,omitempty"`
	Path       string `json:"path,omitempty"`
	BackupDir  string `json:"backup_dir,omitempty"`
	BackupFile string `json:"backup_file,omitempty"`
}

// XFCEPlugin implements XFCE desktop environment configuration over protocol v2.
type XFCEPlugin struct {
	*sdk.BasePlugin
	provider *sdk.Provider[XFCEItem, XFCESettings]
}

type xfceSettingEntry struct {
	channel  string
	property string
	value    string
	dataType string
}

var xfceConfigureSettings = []xfceSettingEntry{
	// Desktop settings
	{"xfce4-desktop", "/backdrop/screen0/monitorVGA-1/workspace0/image-style", "5", "int"},
	{"xfce4-desktop", "/backdrop/screen0/monitorVGA-1/workspace0/color-style", "0", "int"},
	// Panel settings
	{"xfce4-panel", "/panels/panel-1/size", "32", "int"},
	{"xfce4-panel", "/panels/panel-1/length", "100", "int"},
	{"xfce4-panel", "/panels/panel-1/autohide-behavior", "0", "int"},
	// Window manager settings
	{"xfwm4", "/general/theme", "Default", "string"},
	{"xfwm4", "/general/button_layout", "O|SHMC", "string"},
	{"xfwm4", "/general/click_to_focus", "true", "bool"},
	{"xfwm4", "/general/focus_delay", "250", "int"},
	// Appearance settings
	{"xsettings", "/Net/ThemeName", "Adwaita", "string"},
	{"xsettings", "/Net/IconThemeName", "Adwaita", "string"},
	{"xsettings", "/Gtk/FontName", "Sans 10", "string"},
	// Keyboard settings
	{"keyboard-layout", "/Default/XkbDisable", "false", "bool"},
	{"keyboard-layout", "/Default/XkbLayout", "us", "string"},
}

var xfcePanelSettings = []xfceSettingEntry{
	{"xfce4-panel", "/panels/panel-1/position", "p=8;x=0;y=0", "string"},
	{"xfce4-panel", "/panels/panel-1/size", "32", "int"},
	{"xfce4-panel", "/panels/panel-1/length", "100", "int"},
	{"xfce4-panel", "/panels/panel-1/length-adjust", "true", "bool"},
	{"xfce4-panel", "/panels/panel-1/span-monitors", "false", "bool"},
	{"xfce4-panel", "/panels/panel-1/autohide-behavior", "0", "int"},
	{"xfce4-panel", "/panels/panel-1/background-style", "0", "int"},
}

var xfceWMSettings = []xfceSettingEntry{
	{"xfwm4", "/general/theme", "Default", "string"},
	{"xfwm4", "/general/button_layout", "O|SHMC", "string"},
	{"xfwm4", "/general/click_to_focus", "true", "bool"},
	{"xfwm4", "/general/focus_delay", "250", "int"},
	{"xfwm4", "/general/raise_delay", "250", "int"},
	{"xfwm4", "/general/double_click_time", "400", "int"},
	{"xfwm4", "/general/double_click_distance", "5", "int"},
	{"xfwm4", "/general/wrap_windows", "true", "bool"},
	{"xfwm4", "/general/wrap_workspaces", "false", "bool"},
	{"xfwm4", "/general/zoom_desktop", "true", "bool"},
}

// NewXFCEPlugin creates a new XFCE plugin wired for protocol v2.
func NewXFCEPlugin() *XFCEPlugin {
	info := sdk.PluginInfo{
		APIVersion:  sdk.APIVersion,
		Name:        "desktop-xfce",
		Version:     version,
		Description: "XFCE desktop environment configuration for DevEx",
		Author:      "DevEx Team",
		Repository:  "https://github.com/jameswlane/devex",
		Tags:        []string{"desktop", "xfce", "linux", "gtk"},
		Provides:    []string{"xfce"},
		Roles:       []string{"desktop"},
		Requires:    []string{},
		Schemas:     []string{},
		Commands: []sdk.PluginCommand{
			{
				Name:        "configure",
				Description: "Configure XFCE desktop settings",
				Usage:       "Apply DevEx XFCE desktop configuration including themes, panels, and settings",
			},
			{
				Name:        "set-background",
				Description: "Set desktop wallpaper",
				Usage:       "Set XFCE desktop wallpaper from a file path or URL",
			},
			{
				Name:        "configure-panel",
				Description: "Configure XFCE panel",
				Usage:       "Configure XFCE panel appearance and behavior",
			},
			{
				Name:        "configure-wm",
				Description: "Configure window manager",
				Usage:       "Configure XFWM4 window manager settings",
			},
			{
				Name:        "apply-theme",
				Description: "Apply XFCE themes",
				Usage:       "Apply GTK, icon, and window manager themes",
			},
			{
				Name:        "backup",
				Description: "Backup current XFCE settings",
				Usage:       "Create a backup of current XFCE configuration",
			},
			{
				Name:        "restore",
				Description: "Restore XFCE settings from backup",
				Usage:       "Restore XFCE configuration from a previous backup",
			},
		},
	}

	plugin := &XFCEPlugin{
		BasePlugin: sdk.NewBasePlugin(info),
	}
	plugin.initProvider(info)
	return plugin
}

func (p *XFCEPlugin) initProvider(info sdk.PluginInfo) {
	prov := sdk.NewProvider[XFCEItem, XFCESettings](info)
	prov.Handle("configure", noArguments(p.handleConfigure))
	prov.Handle("set-background", p.handleSetBackground)
	prov.Handle("configure-panel", noArguments(p.handleConfigurePanel))
	prov.Handle("configure-wm", noArguments(p.handleConfigureWM))
	prov.Handle("apply-theme", p.handleApplyTheme)
	prov.Handle("backup", p.handleBackupReq)
	prov.Handle("restore", p.handleRestoreReq)
	prov.HandleDescribe(describeNoArguments(p.handleDescribe, "configure", "configure-panel", "configure-wm"))
	p.provider = prov
}

// Info returns the plugin's protocol v2 manifest.
func (p *XFCEPlugin) Info() sdk.PluginInfo {
	if p.provider != nil {
		return p.provider.Info()
	}
	return p.BasePlugin.Info()
}

// ExecuteRequest dispatches a protocol v2 request.
func (p *XFCEPlugin) ExecuteRequest(ctx context.Context, req sdk.Request, emitter *sdk.EventEmitter) ([]sdk.Result, error) {
	if p.provider == nil {
		p.initProvider(p.BasePlugin.Info())
	}
	return p.provider.ExecuteRequest(ctx, req, emitter)
}

func (p *XFCEPlugin) handleDescribe(_ context.Context, _ *sdk.CommandContext, targetCommand string, _ []XFCEItem, _ XFCESettings) (sdk.Description, error) {
	desc := sdk.Description{
		SchemaVersion: sdk.DescriptionSchemaVersion,
		Plugin:        p.Info().Name,
		Command:       targetCommand,
		Actions:       []sdk.PlannedAction{},
	}
	var entries []xfceSettingEntry
	switch targetCommand {
	case "configure":
		entries = xfceConfigureSettings
	case "configure-panel":
		entries = xfcePanelSettings
	case "configure-wm":
		entries = xfceWMSettings
	default:
		return sdk.Description{}, sdk.ErrDescribeUnsupported
	}
	for _, cfg := range entries {
		target := fmt.Sprintf("xfconf-query -c %s -p %s -s %s", cfg.channel, cfg.property, cfg.value)
		if cfg.dataType == "int" || cfg.dataType == "bool" {
			target = fmt.Sprintf("xfconf-query -c %s -p %s -t %s -s %s", cfg.channel, cfg.property, cfg.dataType, cfg.value)
		}
		desc.Actions = append(desc.Actions, sdk.PlannedAction{
			Kind:   sdk.ActionShell,
			Target: target,
			Scope:  sdk.ScopeUser,
			Detail: "Apply XFCE desktop setting",
		})
	}
	return desc, nil
}

func (p *XFCEPlugin) requireXFCE() error {
	if !isXFCEAvailable() {
		return fmt.Errorf("XFCE desktop environment is not available on this system")
	}
	return nil
}

// isXFCEAvailable checks if XFCE is available.
func isXFCEAvailable() bool {
	if !sdk.CommandExists("xfconf-query") {
		return false
	}
	desktop := os.Getenv("XDG_CURRENT_DESKTOP")
	sessionType := os.Getenv("XDG_SESSION_DESKTOP")
	return strings.Contains(strings.ToLower(desktop), "xfce") ||
		strings.Contains(strings.ToLower(sessionType), "xfce")
}

func (p *XFCEPlugin) handleConfigure(ctx context.Context, cc *sdk.CommandContext, _ []XFCEItem, _ XFCESettings) ([]sdk.Result, error) {
	if err := p.requireXFCE(); err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: "configure", Status: sdk.StatusPlanned}}, nil
	}
	fmt.Println("Configuring XFCE desktop environment...")

	var batch settingsBatch
	var changes []sdk.Change
	for _, config := range xfceConfigureSettings {
		if err := batch.record(setXFCESetting(ctx, config.channel, config.property, config.value, config.dataType)); err != nil {
			fmt.Printf("Warning: Failed to set %s.%s: %v\n", config.channel, config.property, err)
		} else {
			fmt.Printf("✓ Set %s.%s to %s\n", config.channel, config.property, config.value)
			changes = append(changes, sdk.Change{
				Kind:   "xfconf",
				Action: "set",
				Name:   config.channel + config.property,
				Detail: map[string]any{"value": config.value, "type": config.dataType},
			})
		}
	}
	if err := batch.err("xfce configuration"); err != nil {
		return nil, err
	}

	fmt.Println("XFCE configuration complete!")
	return []sdk.Result{{Item: "configure", Status: sdk.StatusInstalled, Changes: changes}}, nil
}

func (p *XFCEPlugin) handleSetBackground(ctx context.Context, cc *sdk.CommandContext, items []XFCEItem, settings XFCESettings) ([]sdk.Result, error) {
	if err := oneValue(cc, len(items), "image", "wallpaper", firstNonEmpty(settings.Wallpaper, settings.Path)); err != nil {
		return nil, err
	}
	if err := p.requireXFCE(); err != nil {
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

	properties := []string{
		"/backdrop/screen0/monitor0/workspace0/last-image",
		"/backdrop/screen0/monitorVGA-1/workspace0/last-image",
		"/backdrop/screen0/monitorHDMI-1/workspace0/last-image",
		"/backdrop/screen0/monitorDP-1/workspace0/last-image",
	}

	success := false
	for _, prop := range properties {
		if err := setXFCESetting(ctx, "xfce4-desktop", prop, absPath, "string"); err == nil {
			success = true
			fmt.Printf("✓ Set wallpaper property: %s\n", prop)
		}
	}
	if !success {
		return nil, fmt.Errorf("failed to set wallpaper on any monitor")
	}

	_ = setXFCESetting(ctx, "xfce4-desktop", "/backdrop/screen0/monitor0/workspace0/image-style", "5", "int")

	fmt.Printf("✓ Wallpaper set to: %s\n", wallpaperPath)
	return []sdk.Result{{
		Item:    wallpaperPath,
		Status:  sdk.StatusInstalled,
		Changes: []sdk.Change{{Kind: "xfconf", Action: "set", Name: "xfce4-desktop/wallpaper", Detail: map[string]any{"path": wallpaperPath}}},
	}}, nil
}

func (p *XFCEPlugin) handleConfigurePanel(ctx context.Context, cc *sdk.CommandContext, _ []XFCEItem, _ XFCESettings) ([]sdk.Result, error) {
	if err := p.requireXFCE(); err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: "configure-panel", Status: sdk.StatusPlanned}}, nil
	}
	fmt.Println("Configuring XFCE panel...")

	var batch settingsBatch
	var changes []sdk.Change
	for _, config := range xfcePanelSettings {
		if err := batch.record(setXFCESetting(ctx, config.channel, config.property, config.value, config.dataType)); err != nil {
			fmt.Printf("Warning: Failed to set %s.%s: %v\n", config.channel, config.property, err)
		} else {
			fmt.Printf("✓ Set %s to %s\n", config.property, config.value)
			changes = append(changes, sdk.Change{
				Kind:   "xfconf",
				Action: "set",
				Name:   config.channel + config.property,
				Detail: map[string]any{"value": config.value, "type": config.dataType},
			})
		}
	}
	if err := batch.err("xfce panel configuration"); err != nil {
		return nil, err
	}

	fmt.Println("Panel configuration complete!")
	return []sdk.Result{{Item: "configure-panel", Status: sdk.StatusInstalled, Changes: changes}}, nil
}

func (p *XFCEPlugin) handleConfigureWM(ctx context.Context, cc *sdk.CommandContext, _ []XFCEItem, _ XFCESettings) ([]sdk.Result, error) {
	if err := p.requireXFCE(); err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: "configure-wm", Status: sdk.StatusPlanned}}, nil
	}
	fmt.Println("Configuring XFCE window manager...")

	var batch settingsBatch
	var changes []sdk.Change
	for _, config := range xfceWMSettings {
		if err := batch.record(setXFCESetting(ctx, config.channel, config.property, config.value, config.dataType)); err != nil {
			fmt.Printf("Warning: Failed to set %s.%s: %v\n", config.channel, config.property, err)
		} else {
			fmt.Printf("✓ Set %s to %s\n", config.property, config.value)
			changes = append(changes, sdk.Change{
				Kind:   "xfconf",
				Action: "set",
				Name:   config.channel + config.property,
				Detail: map[string]any{"value": config.value, "type": config.dataType},
			})
		}
	}
	if err := batch.err("xfce window manager configuration"); err != nil {
		return nil, err
	}

	fmt.Println("Window manager configuration complete!")
	return []sdk.Result{{Item: "configure-wm", Status: sdk.StatusInstalled, Changes: changes}}, nil
}

func (p *XFCEPlugin) handleApplyTheme(ctx context.Context, cc *sdk.CommandContext, items []XFCEItem, settings XFCESettings) ([]sdk.Result, error) {
	if err := oneValue(cc, len(items), "theme", "theme", firstNonEmpty(settings.Theme)); err != nil {
		return nil, err
	}
	if err := p.requireXFCE(); err != nil {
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

	if err := setXFCESetting(ctx, "xsettings", "/Net/ThemeName", themeName, "string"); err != nil {
		return nil, fmt.Errorf("failed to set GTK theme: %w", err)
	}
	if strings.Contains(strings.ToLower(themeName), "icon") {
		if err := setXFCESetting(ctx, "xsettings", "/Net/IconThemeName", themeName, "string"); err != nil {
			fmt.Printf("Warning: Failed to set icon theme: %v\n", err)
		}
	}
	if err := setXFCESetting(ctx, "xfwm4", "/general/theme", themeName, "string"); err != nil {
		fmt.Printf("Note: Failed to set window manager theme. Theme may not be installed.\n")
	}

	fmt.Printf("✓ Theme '%s' applied successfully!\n", themeName)
	return []sdk.Result{{
		Item:    themeName,
		Status:  sdk.StatusInstalled,
		Changes: []sdk.Change{{Kind: "xfconf", Action: "set", Name: "xsettings/Net/ThemeName", Detail: map[string]any{"theme": themeName}}},
	}}, nil
}

func (p *XFCEPlugin) handleBackupReq(ctx context.Context, cc *sdk.CommandContext, items []XFCEItem, settings XFCESettings) ([]sdk.Result, error) {
	if err := oneDirectory(cc, len(items), firstNonEmpty(settings.BackupDir, settings.Path)); err != nil {
		return nil, err
	}
	if err := p.requireXFCE(); err != nil {
		return nil, err
	}
	dir := firstNonEmpty(settings.BackupDir, settings.Path, itemPath(items))
	if cc.Options.DryRun {
		return cc.ItemResults("backup", sdk.Result{Status: sdk.StatusPlanned}), nil
	}
	backupFile, err := p.handleBackupContext(ctx, dir)
	if err != nil {
		return nil, err
	}
	return cc.ItemResults("backup", sdk.Result{
		Status:  sdk.StatusInstalled,
		Changes: []sdk.Change{{Kind: "file", Action: "create", Name: backupFile}},
	}), nil
}

func (p *XFCEPlugin) handleRestoreReq(ctx context.Context, cc *sdk.CommandContext, items []XFCEItem, settings XFCESettings) ([]sdk.Result, error) {
	if err := oneValue(cc, len(items), "backup file", "backup-file", firstNonEmpty(settings.BackupFile, settings.Path)); err != nil {
		return nil, err
	}
	if err := p.requireXFCE(); err != nil {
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
	restored, err := p.handleRestoreContext(ctx, backupFile)
	if err != nil {
		return nil, err
	}
	if !restored {
		return []sdk.Result{{Item: backupFile, Status: sdk.StatusSkipped}}, nil
	}
	return []sdk.Result{{
		Item:    backupFile,
		Status:  sdk.StatusInstalled,
		Changes: []sdk.Change{{Kind: "xfconf", Action: "restore", Name: backupFile}},
	}}, nil
}

// handleBackup creates a backup of XFCE settings with signal cancellation.
func (p *XFCEPlugin) handleBackup(dir string) error {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	_, err := p.handleBackupContext(ctx, dir)
	return err
}

func (p *XFCEPlugin) handleBackupContext(ctx context.Context, backupDir string) (string, error) {
	isDefault := backupDir == ""
	if isDefault {
		backupDir = filepath.Join(sdk.PathsForHome("").Backups(), "xfce")
	}

	if err := settingsfile.MakeBackupDir(backupDir, isDefault); err != nil {
		return "", fmt.Errorf("failed to create backup directory: %w", err)
	}

	listing, err := xfconfQuery(ctx, "-l")
	if err != nil {
		return "", fmt.Errorf("failed to list xfconf channels: %w", err)
	}
	channels := parseChannelListing(string(listing))
	if len(channels) == 0 {
		return "", fmt.Errorf("failed to back up XFCE settings: xfconf-query -l listed no channels")
	}

	backup := xfceBackup{Format: xfceBackupFormat, Version: xfceBackupVersion}
	var readable settingsBatch
	captured := 0
	for _, channel := range channels {
		props, err := xfconfQuery(ctx, "-c", channel, "-l")
		if stop := xfceInterruption(ctx, err); stop != nil {
			return "", fmt.Errorf("backup interrupted listing channel %s: %w", channel, stop)
		}
		if readable.record(err) != nil {
			fmt.Printf("Warning: Failed to list channel %s: %v\n", channel, err)
			continue
		}

		entry := xfceChannel{Name: channel}
		for _, prop := range parsePropertyListing(string(props)) {
			property, err := readXFCEProperty(ctx, channel, prop)
			if stop := xfceInterruption(ctx, err); stop != nil {
				return "", fmt.Errorf("backup interrupted reading %s%s: %w", channel, prop, stop)
			}
			if err != nil {
				fmt.Printf("Warning: Skipping %s%s: %v\n", channel, prop, err)
				continue
			}
			entry.Properties = append(entry.Properties, property)
			captured++
		}
		backup.Channels = append(backup.Channels, entry)
	}
	if readable.applied == 0 {
		return "", fmt.Errorf("failed to back up XFCE settings: no channel could be read: %w", readable.first)
	}

	if captured == 0 {
		return "", fmt.Errorf("failed to back up XFCE settings: no properties could be captured")
	}
	if err := ctx.Err(); err != nil {
		return "", fmt.Errorf("backup interrupted: %w", err)
	}
	encoded, err := xml.MarshalIndent(backup, "", "  ")
	if err != nil {
		return "", fmt.Errorf("failed to encode backup: %w", err)
	}
	backupContent := fmt.Sprintf("<!-- XFCE Settings Backup - %s -->\n%s\n", time.Now().Format(time.RFC3339), encoded)

	backupFile, err := settingsfile.NewBackup(backupDir, "xfce-settings-", ".xml")
	if err != nil {
		return "", fmt.Errorf("failed to create backup file: %w", err)
	}
	fmt.Printf("Creating backup at: %s\n", backupFile)
	if err := os.WriteFile(backupFile, []byte(backupContent), 0o600); err != nil {
		_ = os.Remove(backupFile)
		return "", fmt.Errorf("failed to write backup file: %w", err)
	}

	settingsfile.TightenBackups(backupDir, "xfce-settings-", ".xml")
	fmt.Printf("✓ Backup created successfully: %s\n", backupFile)
	return backupFile, nil
}

// handleRestore restores XFCE settings from backup with signal cancellation.
func (p *XFCEPlugin) handleRestore(backupFile string) error {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	_, err := p.handleRestoreContext(ctx, backupFile)
	return err
}

func (p *XFCEPlugin) handleRestoreContext(ctx context.Context, backupFile string) (bool, error) {
	if backupFile == "" {
		return false, fmt.Errorf("please provide path to backup file")
	}
	if _, err := os.Stat(backupFile); err != nil {
		return false, fmt.Errorf("backup file not found: %s", backupFile)
	}

	fmt.Printf("Restoring from backup: %s\n", backupFile)
	fmt.Println("WARNING: This will overwrite your current XFCE settings!")
	fmt.Print("Continue? [y/N]: ")

	var response string
	_, _ = fmt.Scanln(&response)
	if strings.ToLower(response) != "y" {
		fmt.Println("Restore cancelled.")
		return false, nil
	}

	content, err := os.ReadFile(backupFile)
	if err != nil {
		return false, fmt.Errorf("failed to read backup file: %w", err)
	}
	backup, err := parseXFCEBackup(content)
	if err != nil {
		return false, fmt.Errorf("invalid backup %s: %w", backupFile, err)
	}

	total := 0
	var failures []string
	var firstErr error
	for _, channel := range backup.Channels {
		for _, property := range channel.Properties {
			if err := ctx.Err(); err != nil {
				return false, fmt.Errorf("restore interrupted: %w", err)
			}
			total++
			if err := restoreXFCEProperty(ctx, channel.Name, property); err != nil {
				if stop := xfceInterruption(ctx, err); stop != nil {
					return false, fmt.Errorf("restore interrupted at %s%s: %w", channel.Name, property.Name, stop)
				}
				fmt.Printf("✗ Failed to restore %s%s: %v\n", channel.Name, property.Name, err)
				failures = append(failures, channel.Name+property.Name)
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			fmt.Printf("✓ Restored %s%s\n", channel.Name, property.Name)
		}
	}
	if firstErr != nil {
		return false, fmt.Errorf("restored %d of %d properties; failed: %s: %w", total-len(failures), total, strings.Join(failures, ", "), firstErr)
	}

	fmt.Println("✓ XFCE settings restored successfully!")
	return true, nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func itemPath(items []XFCEItem) string {
	if len(items) == 0 {
		return ""
	}
	return firstNonEmpty(items[0].Path, items[0].ID)
}

func itemTheme(items []XFCEItem) string {
	if len(items) == 0 {
		return ""
	}
	return firstNonEmpty(items[0].Theme, items[0].ID)
}

// setXFCESetting sets an XFCE setting using xfconf-query.
func setXFCESetting(ctx context.Context, channel, property, value, dataType string) error {
	var cmd *exec.Cmd
	switch dataType {
	case "string":
		cmd = exec.CommandContext(ctx, "xfconf-query", "-c", channel, "-p", property, "-s", value)
	case "int":
		cmd = exec.CommandContext(ctx, "xfconf-query", "-c", channel, "-p", property, "-t", "int", "-s", value)
	case "bool":
		cmd = exec.CommandContext(ctx, "xfconf-query", "-c", channel, "-p", property, "-t", "bool", "-s", value)
	default:
		cmd = exec.CommandContext(ctx, "xfconf-query", "-c", channel, "-p", property, "-s", value)
	}
	return cmd.Run()
}

func main() {
	sdk.Serve(NewXFCEPlugin())
}
