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

// LXQtItem is a typed per-item payload accepted by desktop-lxqt commands.
type LXQtItem struct {
	ID    string `json:"id,omitempty"`
	Path  string `json:"path,omitempty"`
	Theme string `json:"theme,omitempty"`
}

// LXQtSettings holds provider-wide settings for desktop-lxqt commands.
type LXQtSettings struct {
	Wallpaper  string `json:"wallpaper,omitempty"`
	Theme      string `json:"theme,omitempty"`
	Path       string `json:"path,omitempty"`
	BackupDir  string `json:"backup_dir,omitempty"`
	BackupFile string `json:"backup_file,omitempty"`
}

// LXQtPlugin implements LXQt desktop environment configuration over protocol v2.
type LXQtPlugin struct {
	*sdk.BasePlugin
	provider *sdk.Provider[LXQtItem, LXQtSettings]
}

// NewLXQtPlugin creates a new LXQt plugin wired for protocol v2.
func NewLXQtPlugin() *LXQtPlugin {
	info := sdk.PluginInfo{
		APIVersion:  sdk.APIVersion,
		Name:        "desktop-lxqt",
		Version:     version,
		Description: "LXQt desktop environment configuration for DevEx",
		Author:      "DevEx Team",
		Repository:  "https://github.com/jameswlane/devex",
		Tags:        []string{"desktop", "lxqt", "linux", "qt"},
		Provides:    []string{"lxqt"},
		Roles:       []string{"desktop"},
		Requires:    []string{},
		Schemas:     []string{},
		Commands: []sdk.PluginCommand{
			{
				Name:        "configure",
				Description: "Configure LXQt desktop settings",
				Usage:       "Apply DevEx LXQt desktop configuration including themes, panels, and settings",
			},
			{
				Name:        "set-background",
				Description: "Set desktop wallpaper",
				Usage:       "Set LXQt desktop wallpaper from a file path or URL",
			},
			{
				Name:        "configure-panel",
				Description: "Configure LXQt panel",
				Usage:       "Configure LXQt panel appearance and behavior",
			},
			{
				Name:        "configure-openbox",
				Description: "Configure Openbox window manager",
				Usage:       "Configure Openbox window manager settings",
			},
			{
				Name:        "apply-theme",
				Description: "Apply LXQt themes",
				Usage:       "Apply Qt, icon, and Openbox themes",
			},
			{
				Name:        "backup",
				Description: "Backup current LXQt settings",
				Usage:       "Create a backup of current LXQt configuration",
			},
			{
				Name:        "restore",
				Description: "Restore LXQt settings from backup",
				Usage:       "Restore LXQt configuration from a previous backup",
			},
		},
	}

	plugin := &LXQtPlugin{
		BasePlugin: sdk.NewBasePlugin(info),
	}
	plugin.initProvider(info)
	return plugin
}

func (p *LXQtPlugin) initProvider(info sdk.PluginInfo) {
	prov := sdk.NewProvider[LXQtItem, LXQtSettings](info)
	prov.Handle("configure", noArguments(p.handleConfigure))
	prov.Handle("set-background", p.handleSetBackground)
	prov.Handle("configure-panel", noArguments(p.handleConfigurePanel))
	prov.Handle("configure-openbox", noArguments(p.handleConfigureOpenbox))
	prov.Handle("apply-theme", p.handleApplyTheme)
	prov.Handle("backup", p.handleBackup)
	prov.Handle("restore", p.handleRestore)
	prov.HandleDescribe(describeNoArguments(p.handleDescribe, "configure", "configure-panel", "configure-openbox"))
	p.provider = prov
}

// Info returns the plugin's protocol v2 manifest.
func (p *LXQtPlugin) Info() sdk.PluginInfo {
	if p.provider != nil {
		return p.provider.Info()
	}
	return p.BasePlugin.Info()
}

// ExecuteRequest dispatches a protocol v2 request.
func (p *LXQtPlugin) ExecuteRequest(ctx context.Context, req sdk.Request, emitter *sdk.EventEmitter) ([]sdk.Result, error) {
	if p.provider == nil {
		p.initProvider(p.BasePlugin.Info())
	}
	return p.provider.ExecuteRequest(ctx, req, emitter)
}

func (p *LXQtPlugin) handleDescribe(_ context.Context, _ *sdk.CommandContext, targetCommand string, _ []LXQtItem, _ LXQtSettings) (sdk.Description, error) {
	desc := sdk.Description{
		SchemaVersion: sdk.DescriptionSchemaVersion,
		Plugin:        p.Info().Name,
		Command:       targetCommand,
		Actions:       []sdk.PlannedAction{},
	}
	configDir := filepath.Join(os.Getenv("HOME"), ".config", "lxqt")
	switch targetCommand {
	case "configure":
		for _, name := range []string{"panel.conf", "desktop.conf", "session.conf"} {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionFile,
				Target: filepath.Join(configDir, name),
				Scope:  sdk.ScopeUser,
				Detail: "Write LXQt configuration file",
			})
		}
		return desc, nil
	case "configure-panel":
		desc.Actions = append(desc.Actions, sdk.PlannedAction{
			Kind:   sdk.ActionFile,
			Target: filepath.Join(configDir, "panel.conf"),
			Scope:  sdk.ScopeUser,
			Detail: "Write LXQt panel configuration file",
		})
		return desc, nil
	case "configure-openbox":
		desc.Actions = append(desc.Actions, sdk.PlannedAction{
			Kind:   sdk.ActionFile,
			Target: filepath.Join(os.Getenv("HOME"), ".config", "openbox", "lxqt-rc.xml"),
			Scope:  sdk.ScopeUser,
			Detail: "Write Openbox configuration file",
		})
		return desc, nil
	default:
		return sdk.Description{}, sdk.ErrDescribeUnsupported
	}
}

func (p *LXQtPlugin) requireLXQt() error {
	if !isLXQtAvailable() {
		return fmt.Errorf("LXQt desktop environment is not available on this system")
	}
	return nil
}

// isLXQtAvailable checks if LXQt is available.
func isLXQtAvailable() bool {
	if !sdk.CommandExists("lxqt-config") && !sdk.CommandExists("pcmanfm-qt") {
		return false
	}
	desktop := os.Getenv("XDG_CURRENT_DESKTOP")
	sessionType := os.Getenv("XDG_SESSION_DESKTOP")
	return strings.Contains(strings.ToLower(desktop), "lxqt") ||
		strings.Contains(strings.ToLower(sessionType), "lxqt")
}

func (p *LXQtPlugin) handleConfigure(_ context.Context, cc *sdk.CommandContext, _ []LXQtItem, _ LXQtSettings) ([]sdk.Result, error) {
	if err := p.requireLXQt(); err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: "configure", Status: sdk.StatusPlanned}}, nil
	}
	fmt.Println("Configuring LXQt desktop environment...")

	configDir := filepath.Join(os.Getenv("HOME"), ".config", "lxqt")
	if err := os.MkdirAll(configDir, 0755); err != nil {
		return nil, fmt.Errorf("failed to create config directory: %w", err)
	}
	fmt.Println("✓ Created LXQt configuration directory")

	var batch settingsBatch
	var changes []sdk.Change
	if c, err := p.configureLXQtPanel(); batch.record(err) != nil {
		fmt.Printf("Warning: Failed to configure panel: %v\n", err)
	} else {
		fmt.Println("✓ Configured LXQt panel")
		changes = append(changes, c...)
	}
	if c, err := p.configureLXQtDesktop(); batch.record(err) != nil {
		fmt.Printf("Warning: Failed to configure desktop: %v\n", err)
	} else {
		fmt.Println("✓ Configured LXQt desktop")
		changes = append(changes, c...)
	}
	if c, err := p.configureLXQtSession(); batch.record(err) != nil {
		fmt.Printf("Warning: Failed to configure session: %v\n", err)
	} else {
		fmt.Println("✓ Configured LXQt session")
		changes = append(changes, c...)
	}

	if err := batch.err("lxqt configuration"); err != nil {
		return nil, err
	}

	status := settingsfile.Status(changes)
	if batch.failed > 0 {
		status = sdk.StatusInstalled
	}
	fmt.Println("LXQt configuration complete!")
	return []sdk.Result{{Item: "configure", Status: status, Changes: changes}}, nil
}

// configureLXQtPanel creates basic panel configuration.
func (p *LXQtPlugin) configureLXQtPanel() ([]sdk.Change, error) {
	configDir := filepath.Join(os.Getenv("HOME"), ".config", "lxqt")
	panelConfig := filepath.Join(configDir, "panel.conf")

	panelSettings := `[General]
iconTheme=
panels=panel1

[panel1]
alignment=-1
animation-duration=0
background-color=@Variant(\0\0\0\x43\0\xff\xff\0\0\0\0\0\0\0\0)
background-image=
desktop=0
font-color=@Variant(\0\0\0\x43\0\xff\xff\0\0\0\0\0\0\0\0)
hidable=false
hide-on-overlap=false
iconSize=22
lineCount=1
lockPanel=false
opacity=100
panelSize=32
plugins=mainmenu, taskbar, tray, clock
position=Bottom
reserve-space=true
show-delay=0
visible-margin=true
width=100
width-percent=true

[mainmenu]
type=mainmenu

[taskbar]
type=taskbar

[tray]
type=tray

[clock]
type=clock
`

	return settingsfile.Replace(panelConfig, panelSettings)
}

// configureLXQtDesktop creates basic desktop configuration.
func (p *LXQtPlugin) configureLXQtDesktop() ([]sdk.Change, error) {
	configDir := filepath.Join(os.Getenv("HOME"), ".config", "lxqt")
	desktopConfig := filepath.Join(configDir, "desktop.conf")

	desktopSettings := `[General]
desktopFont=@Variant(\0\0\0@\0\0\0\x12\0S\0\x61\0n\0s\0 \0S\0\x65\0r\0i\0\x66@\x1c\0\0\0\0\0\0\xff\xff\xff\xff\x5\x1\0\x32\x10)
wallpaper=/usr/share/pixmaps/lxqt-logo.png
wallpaperMode=stretch

[Network]
ProxyType=0
`

	return settingsfile.Replace(desktopConfig, desktopSettings)
}

// configureLXQtSession creates basic session configuration.
func (p *LXQtPlugin) configureLXQtSession() ([]sdk.Change, error) {
	configDir := filepath.Join(os.Getenv("HOME"), ".config", "lxqt")
	sessionConfig := filepath.Join(configDir, "session.conf")

	sessionSettings := `[General]
__userfile__=true

[Environment]
GTK_CSD=0
QT_STYLE_OVERRIDE=

[Keyboard]
delay=500
interval=30

[Mouse]
accel_factor=20
accel_threshold=10
left_handed=false

[Qt]
doubleClickInterval=400
wheelScrollLines=3
style=
`

	return settingsfile.Replace(sessionConfig, sessionSettings)
}

func (p *LXQtPlugin) handleSetBackground(ctx context.Context, cc *sdk.CommandContext, items []LXQtItem, settings LXQtSettings) ([]sdk.Result, error) {
	if err := oneValue(cc, len(items), "image", "wallpaper", firstNonEmpty(settings.Wallpaper, settings.Path)); err != nil {
		return nil, err
	}
	if err := p.requireLXQt(); err != nil {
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

	changes := []sdk.Change{{Kind: "lxqt", Action: "set", Name: "wallpaper", Detail: map[string]any{"path": wallpaperPath}}}
	if sdk.CommandExists("pcmanfm-qt") {
		cmd := exec.CommandContext(ctx, "pcmanfm-qt", "--set-wallpaper", absPath)
		if err := cmd.Run(); err != nil {
			return nil, fmt.Errorf("failed to set wallpaper: %w", err)
		}
	} else {
		configDir := filepath.Join(os.Getenv("HOME"), ".config", "lxqt")
		desktopConfig := filepath.Join(configDir, "desktop.conf")
		changes, err = settingsfile.Edit(desktopConfig, func(old string) string {
			// Keep the user's mode, but "none" would hide the wallpaper.
			if mode := iniValue(old, "General", "wallpaperMode"); mode == "" || mode == "none" {
				old = setINIValue(old, "General", "wallpaperMode", "stretch")
			}
			return setINIValue(old, "General", "wallpaper", absPath)
		})
		if err != nil {
			return nil, fmt.Errorf("failed to update desktop config: %w", err)
		}
	}

	fmt.Printf("✓ Wallpaper set to: %s\n", wallpaperPath)
	return []sdk.Result{{
		Item:    wallpaperPath,
		Status:  settingsfile.Status(changes),
		Changes: changes,
	}}, nil
}

func (p *LXQtPlugin) handleConfigurePanel(_ context.Context, cc *sdk.CommandContext, _ []LXQtItem, _ LXQtSettings) ([]sdk.Result, error) {
	if err := p.requireLXQt(); err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: "configure-panel", Status: sdk.StatusPlanned}}, nil
	}
	fmt.Println("Configuring LXQt panel...")

	changes, err := p.configureLXQtPanel()
	if err != nil {
		return nil, fmt.Errorf("failed to configure panel: %w", err)
	}

	fmt.Println("Panel configuration complete!")
	fmt.Println("Note: You may need to restart the LXQt panel for changes to take effect:")
	fmt.Println("  killall lxqt-panel && lxqt-panel &")
	return []sdk.Result{{
		Item:    "configure-panel",
		Status:  settingsfile.Status(changes),
		Changes: changes,
	}}, nil
}

func (p *LXQtPlugin) handleConfigureOpenbox(_ context.Context, cc *sdk.CommandContext, _ []LXQtItem, _ LXQtSettings) ([]sdk.Result, error) {
	if err := p.requireLXQt(); err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: "configure-openbox", Status: sdk.StatusPlanned}}, nil
	}
	fmt.Println("Configuring Openbox window manager...")

	configDir := filepath.Join(os.Getenv("HOME"), ".config", "openbox")
	if err := os.MkdirAll(configDir, 0755); err != nil {
		return nil, fmt.Errorf("failed to create openbox config directory: %w", err)
	}

	rcXML := filepath.Join(configDir, "lxqt-rc.xml")
	rcConfig := `<?xml version="1.0" encoding="UTF-8"?>
<openbox_config xmlns="http://openbox.org/3.4/rc" xmlns:xi="http://www.w3.org/2001/XInclude">
  <resistance>
    <strength>10</strength>
    <screen_edge_strength>20</screen_edge_strength>
  </resistance>
  <focus>
    <focusNew>yes</focusNew>
    <followMouse>no</followMouse>
    <focusLast>yes</focusLast>
    <underMouse>no</underMouse>
    <focusDelay>200</focusDelay>
    <raiseOnFocus>no</raiseOnFocus>
  </focus>
  <placement>
    <policy>Smart</policy>
    <center>yes</center>
    <monitor>Primary</monitor>
    <primaryMonitor>1</primaryMonitor>
  </placement>
  <theme>
    <name>Clearlooks</name>
    <titleLayout>NLIMC</titleLayout>
    <keepBorder>yes</keepBorder>
    <animateIconify>yes</animateIconify>
    <font place="ActiveWindow">
      <name>sans</name>
      <size>8</size>
      <weight>bold</weight>
      <slant>normal</slant>
    </font>
    <font place="InactiveWindow">
      <name>sans</name>
      <size>8</size>
      <weight>bold</weight>
      <slant>normal</slant>
    </font>
  </theme>
  <desktops>
    <number>4</number>
    <firstdesk>1</firstdesk>
    <names>
      <name>Desktop 1</name>
      <name>Desktop 2</name>
      <name>Desktop 3</name>
      <name>Desktop 4</name>
    </names>
    <popupTime>875</popupTime>
  </desktops>
</openbox_config>`

	changes, err := settingsfile.Replace(rcXML, rcConfig)
	if err != nil {
		return nil, fmt.Errorf("failed to write openbox config: %w", err)
	}

	fmt.Println("✓ Configured Openbox window manager")
	fmt.Println("Note: You may need to restart Openbox for changes to take effect:")
	fmt.Println("  openbox --reconfigure")
	return []sdk.Result{{
		Item:    "configure-openbox",
		Status:  settingsfile.Status(changes),
		Changes: changes,
	}}, nil
}

func (p *LXQtPlugin) handleApplyTheme(_ context.Context, cc *sdk.CommandContext, items []LXQtItem, settings LXQtSettings) ([]sdk.Result, error) {
	if err := oneValue(cc, len(items), "theme", "theme", firstNonEmpty(settings.Theme)); err != nil {
		return nil, err
	}
	if err := p.requireLXQt(); err != nil {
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

	configDir := filepath.Join(os.Getenv("HOME"), ".config", "lxqt")
	sessionConfig := filepath.Join(configDir, "session.conf")
	changes, err := settingsfile.Edit(sessionConfig, func(old string) string {
		return setINIValue(setINIValue(old, "Qt", "style", themeName), "General", "theme", themeName)
	})
	if err != nil {
		return nil, fmt.Errorf("failed to apply theme: %w", err)
	}

	fmt.Printf("✓ Theme '%s' applied successfully!\n", themeName)
	fmt.Println("Note: You may need to restart LXQt session for theme changes to take full effect.")
	return []sdk.Result{{
		Item:    themeName,
		Status:  settingsfile.Status(changes),
		Changes: changes,
	}}, nil
}

func (p *LXQtPlugin) handleBackup(ctx context.Context, cc *sdk.CommandContext, items []LXQtItem, settings LXQtSettings) ([]sdk.Result, error) {
	if err := oneDirectory(cc, len(items), firstNonEmpty(settings.BackupDir, settings.Path)); err != nil {
		return nil, err
	}
	if err := p.requireLXQt(); err != nil {
		return nil, err
	}
	backupDir := firstNonEmpty(settings.BackupDir, settings.Path, itemPath(items))
	isDefault := backupDir == ""
	if isDefault {
		backupDir = filepath.Join(sdk.PathsForHome("").Backups(), "lxqt")
	}
	if cc.Options.DryRun {
		return cc.ItemResults("backup", sdk.Result{Status: sdk.StatusPlanned}), nil
	}

	if err := settingsfile.MakeBackupDir(backupDir, isDefault); err != nil {
		return nil, fmt.Errorf("failed to create backup directory: %w", err)
	}

	backupFile, err := settingsfile.NewBackup(backupDir, "lxqt-settings-", ".tar.gz")
	if err != nil {
		return nil, fmt.Errorf("failed to create backup file: %w", err)
	}
	fmt.Printf("Creating backup at: %s\n", backupFile)

	cmd := exec.CommandContext(ctx, "tar", "-czf", backupFile, "-C", filepath.Join(os.Getenv("HOME"), ".config"), "lxqt", "openbox")
	if err := cmd.Run(); err != nil {
		_ = os.Remove(backupFile)
		return nil, fmt.Errorf("failed to create backup: %w", err)
	}

	settingsfile.TightenBackups(backupDir, "lxqt-settings-", ".tar.gz")
	fmt.Printf("✓ Backup created successfully: %s\n", backupFile)
	return cc.ItemResults("backup", sdk.Result{
		Status:  sdk.StatusInstalled,
		Changes: []sdk.Change{{Kind: "file", Action: "create", Name: backupFile}},
	}), nil
}

func (p *LXQtPlugin) handleRestore(ctx context.Context, cc *sdk.CommandContext, items []LXQtItem, settings LXQtSettings) ([]sdk.Result, error) {
	if err := oneValue(cc, len(items), "backup file", "backup-file", firstNonEmpty(settings.BackupFile, settings.Path)); err != nil {
		return nil, err
	}
	if err := p.requireLXQt(); err != nil {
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
	fmt.Println("WARNING: This will overwrite your current LXQt settings!")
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
	fmt.Println("You may need to restart LXQt session for all changes to take effect.")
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

func itemPath(items []LXQtItem) string {
	if len(items) == 0 {
		return ""
	}
	return firstNonEmpty(items[0].Path, items[0].ID)
}

func itemTheme(items []LXQtItem) string {
	if len(items) == 0 {
		return ""
	}
	return firstNonEmpty(items[0].Theme, items[0].ID)
}

func main() {
	sdk.Serve(NewLXQtPlugin())
}
