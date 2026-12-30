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
	"slices"
	"strings"
	"time"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/settingsfile"
)

var version = "dev" // Set by goreleaser

// PantheonItem is a typed per-item payload accepted by desktop-pantheon commands.
type PantheonItem struct {
	ID    string `json:"id,omitempty"`
	Path  string `json:"path,omitempty"`
	Theme string `json:"theme,omitempty"`
}

// PantheonSettings holds provider-wide settings for desktop-pantheon commands.
type PantheonSettings struct {
	Wallpaper  string `json:"wallpaper,omitempty"`
	Theme      string `json:"theme,omitempty"`
	Path       string `json:"path,omitempty"`
	BackupDir  string `json:"backup_dir,omitempty"`
	BackupFile string `json:"backup_file,omitempty"`
}

// PantheonPlugin implements Pantheon desktop environment configuration over protocol v2.
type PantheonPlugin struct {
	*sdk.BasePlugin
	provider *sdk.Provider[PantheonItem, PantheonSettings]
}

type gsettingEntry struct {
	schema string
	key    string
	value  string
}

var pantheonConfigureSettings = []gsettingEntry{
	// Interface settings
	{"org.gnome.desktop.interface", "gtk-theme", "elementary"},
	{"org.gnome.desktop.interface", "icon-theme", "elementary"},
	{"org.gnome.desktop.interface", "cursor-theme", "elementary"},
	{"org.gnome.desktop.interface", "font-name", "Open Sans 9"},
	{"org.gnome.desktop.interface", "document-font-name", "Open Sans 10"},
	{"org.gnome.desktop.interface", "monospace-font-name", "Roboto Mono 10"},
	// Desktop settings
	{"org.gnome.desktop.background", "show-desktop-icons", "false"},
	{"org.gnome.desktop.background", "picture-options", "zoom"},
	// Dock (Plank) settings
	{"net.launchpad.plank.dock.settings", "theme", "Gtk+"},
	{"net.launchpad.plank.dock.settings", "icon-size", "48"},
	{"net.launchpad.plank.dock.settings", "hide-mode", "intelligent"},
	{"net.launchpad.plank.dock.settings", "position", "bottom"},
	{"net.launchpad.plank.dock.settings", "alignment", "center"},
	// Window management
	{"org.gnome.desktop.wm.preferences", "button-layout", "close:maximize"},
	{"org.gnome.desktop.wm.preferences", "titlebar-font", "Open Sans Bold 9"},
	{"org.gnome.desktop.wm.preferences", "focus-mode", "click"},
	// Files (elementary Files) settings
	{"io.elementary.files.preferences", "default-viewmode", "list"},
	{"io.elementary.files.preferences", "sidebar-width", "200"},
	// Sound settings
	{"org.gnome.desktop.sound", "event-sounds", "true"},
	// Privacy settings
	{"org.gnome.desktop.privacy", "remember-recent-files", "true"},
	{"org.gnome.desktop.privacy", "recent-files-max-age", "30"},
	// Power settings
	{"org.gnome.desktop.session", "idle-delay", "300"},
}

var pantheonDockSettings = []gsettingEntry{
	{"net.launchpad.plank.dock.settings", "theme", "Gtk+"},
	{"net.launchpad.plank.dock.settings", "icon-size", "48"},
	{"net.launchpad.plank.dock.settings", "hide-mode", "intelligent"},
	{"net.launchpad.plank.dock.settings", "position", "bottom"},
	{"net.launchpad.plank.dock.settings", "alignment", "center"},
	{"net.launchpad.plank.dock.settings", "items-alignment", "center"},
	{"net.launchpad.plank.dock.settings", "show-dock-item", "false"},
	{"net.launchpad.plank.dock.settings", "lock-items", "false"},
	{"net.launchpad.plank.dock.settings", "pinned-only", "false"},
}

var pantheonWingpanelSettings = []gsettingEntry{
	{"io.elementary.desktop.wingpanel", "use-transparency", "true"},
	{"io.elementary.desktop.wingpanel.datetime", "format", "%A, %B %e %H:%M"},
	{"io.elementary.desktop.wingpanel.datetime", "clock-show-seconds", "false"},
	{"io.elementary.desktop.wingpanel.datetime", "clock-show-weekday", "true"},
}

// NewPantheonPlugin creates a new Pantheon plugin wired for protocol v2.
func NewPantheonPlugin() *PantheonPlugin {
	info := sdk.PluginInfo{
		APIVersion:  sdk.APIVersion,
		Name:        "desktop-pantheon",
		Version:     version,
		Description: "Pantheon desktop environment configuration for DevEx",
		Author:      "DevEx Team",
		Repository:  "https://github.com/jameswlane/devex",
		Tags:        []string{"desktop", "pantheon", "linux", "elementary"},
		Provides:    []string{"pantheon"},
		Roles:       []string{"desktop"},
		Requires:    []string{},
		Schemas:     []string{},
		Commands: []sdk.PluginCommand{
			{
				Name:        "configure",
				Description: "Configure Pantheon desktop settings",
				Usage:       "Apply DevEx Pantheon desktop configuration including themes, dock, and settings",
			},
			{
				Name:        "set-background",
				Description: "Set desktop wallpaper",
				Usage:       "Set Pantheon desktop wallpaper from a file path or URL",
			},
			{
				Name:        "configure-dock",
				Description: "Configure Pantheon dock (Plank)",
				Usage:       "Configure Pantheon dock appearance and behavior",
			},
			{
				Name:        "configure-wingpanel",
				Description: "Configure Pantheon top panel (Wingpanel)",
				Usage:       "Configure Pantheon top panel settings",
			},
			{
				Name:        "apply-theme",
				Description: "Apply Pantheon themes",
				Usage:       "Apply GTK, icon, and Elementary themes",
			},
			{
				Name:        "backup",
				Description: "Backup current Pantheon settings",
				Usage:       "Create a backup of current Pantheon configuration",
			},
			{
				Name:        "restore",
				Description: "Restore Pantheon settings from backup",
				Usage:       "Restore Pantheon configuration from a previous backup",
			},
		},
	}

	plugin := &PantheonPlugin{
		BasePlugin: sdk.NewBasePlugin(info),
	}
	plugin.initProvider(info)
	return plugin
}

func (p *PantheonPlugin) initProvider(info sdk.PluginInfo) {
	prov := sdk.NewProvider[PantheonItem, PantheonSettings](info)
	prov.Handle("configure", noArguments(p.handleConfigure))
	prov.Handle("set-background", p.handleSetBackground)
	prov.Handle("configure-dock", noArguments(p.handleConfigureDock))
	prov.Handle("configure-wingpanel", noArguments(p.handleConfigureWingpanel))
	prov.Handle("apply-theme", p.handleApplyTheme)
	prov.Handle("backup", p.handleBackup)
	prov.Handle("restore", p.handleRestore)
	prov.HandleDescribe(describeNoArguments(p.handleDescribe, "configure", "configure-dock", "configure-wingpanel"))
	p.provider = prov
}

// Info returns the plugin's protocol v2 manifest.
func (p *PantheonPlugin) Info() sdk.PluginInfo {
	if p.provider != nil {
		return p.provider.Info()
	}
	return p.BasePlugin.Info()
}

// ExecuteRequest dispatches a protocol v2 request.
func (p *PantheonPlugin) ExecuteRequest(ctx context.Context, req sdk.Request, emitter *sdk.EventEmitter) ([]sdk.Result, error) {
	if p.provider == nil {
		p.initProvider(p.BasePlugin.Info())
	}
	return p.provider.ExecuteRequest(ctx, req, emitter)
}

func (p *PantheonPlugin) handleDescribe(_ context.Context, _ *sdk.CommandContext, targetCommand string, _ []PantheonItem, _ PantheonSettings) (sdk.Description, error) {
	desc := sdk.Description{
		SchemaVersion: sdk.DescriptionSchemaVersion,
		Plugin:        p.Info().Name,
		Command:       targetCommand,
		Actions:       []sdk.PlannedAction{},
	}
	var entries []gsettingEntry
	switch targetCommand {
	case "configure":
		entries = pantheonConfigureSettings
	case "configure-dock":
		entries = pantheonDockSettings
	case "configure-wingpanel":
		entries = pantheonWingpanelSettings
	default:
		return sdk.Description{}, sdk.ErrDescribeUnsupported
	}
	for _, cfg := range entries {
		desc.Actions = append(desc.Actions, sdk.PlannedAction{
			Kind:   sdk.ActionShell,
			Target: fmt.Sprintf("gsettings set %s %s %s", cfg.schema, cfg.key, cfg.value),
			Scope:  sdk.ScopeUser,
			Detail: "Apply Pantheon desktop setting",
		})
	}
	return desc, nil
}

func (p *PantheonPlugin) requirePantheon() error {
	if !isPantheonAvailable() {
		return fmt.Errorf("pantheon desktop environment is not available on this system")
	}
	return nil
}

// isPantheonAvailable checks if Pantheon is available.
func isPantheonAvailable() bool {
	if !sdk.CommandExists("gsettings") {
		return false
	}
	desktop := os.Getenv("XDG_CURRENT_DESKTOP")
	sessionType := os.Getenv("XDG_SESSION_DESKTOP")
	return strings.Contains(strings.ToLower(desktop), "pantheon") ||
		strings.Contains(strings.ToLower(sessionType), "pantheon") ||
		strings.Contains(strings.ToLower(desktop), "elementary")
}

func (p *PantheonPlugin) handleConfigure(ctx context.Context, cc *sdk.CommandContext, _ []PantheonItem, _ PantheonSettings) ([]sdk.Result, error) {
	if err := p.requirePantheon(); err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: "configure", Status: sdk.StatusPlanned}}, nil
	}
	fmt.Println("Configuring Pantheon desktop environment...")

	var batch settingsBatch
	var changes []sdk.Change
	for _, config := range pantheonConfigureSettings {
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
	if err := batch.err("pantheon configuration"); err != nil {
		return nil, err
	}

	fmt.Println("Pantheon configuration complete!")
	return []sdk.Result{{Item: "configure", Status: sdk.StatusInstalled, Changes: changes}}, nil
}

func (p *PantheonPlugin) handleSetBackground(ctx context.Context, cc *sdk.CommandContext, items []PantheonItem, settings PantheonSettings) ([]sdk.Result, error) {
	if err := oneValue(cc, len(items), "image", "wallpaper", firstNonEmpty(settings.Wallpaper, settings.Path)); err != nil {
		return nil, err
	}
	if err := p.requirePantheon(); err != nil {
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

func (p *PantheonPlugin) handleConfigureDock(ctx context.Context, cc *sdk.CommandContext, _ []PantheonItem, _ PantheonSettings) ([]sdk.Result, error) {
	if err := p.requirePantheon(); err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: "configure-dock", Status: sdk.StatusPlanned}}, nil
	}
	fmt.Println("Configuring Pantheon dock (Plank)...")

	var batch settingsBatch
	var changes []sdk.Change
	for _, config := range pantheonDockSettings {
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

	if err := batch.err("pantheon dock configuration"); err != nil {
		return nil, fmt.Errorf("%w; Plank may not be installed or running, install it with: sudo apt install plank", err)
	}
	if batch.failed > 0 {
		fmt.Println("Note: Some dock settings failed. Plank may not be installed or running.")
		fmt.Println("Install Plank with: sudo apt install plank")
	}

	fmt.Println("Dock configuration complete!")
	return []sdk.Result{{Item: "configure-dock", Status: sdk.StatusInstalled, Changes: changes}}, nil
}

func (p *PantheonPlugin) handleConfigureWingpanel(ctx context.Context, cc *sdk.CommandContext, _ []PantheonItem, _ PantheonSettings) ([]sdk.Result, error) {
	if err := p.requirePantheon(); err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: "configure-wingpanel", Status: sdk.StatusPlanned}}, nil
	}
	fmt.Println("Configuring Pantheon top panel (Wingpanel)...")

	var batch settingsBatch
	var changes []sdk.Change
	for _, config := range pantheonWingpanelSettings {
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

	if err := batch.err("pantheon wingpanel configuration"); err != nil {
		return nil, fmt.Errorf("%w; the Wingpanel schemas may not be installed", err)
	}
	if batch.failed > 0 {
		fmt.Println("Note: Some wingpanel settings failed. This is normal on non-elementary systems.")
	}

	fmt.Println("Wingpanel configuration complete!")
	return []sdk.Result{{Item: "configure-wingpanel", Status: sdk.StatusInstalled, Changes: changes}}, nil
}

func (p *PantheonPlugin) handleApplyTheme(ctx context.Context, cc *sdk.CommandContext, items []PantheonItem, settings PantheonSettings) ([]sdk.Result, error) {
	if err := oneValue(cc, len(items), "theme", "theme", firstNonEmpty(settings.Theme)); err != nil {
		return nil, err
	}
	if err := p.requirePantheon(); err != nil {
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
	if strings.Contains(strings.ToLower(themeName), "elementary") {
		if err := setGSetting(ctx, "org.gnome.desktop.interface", "cursor-theme", "elementary"); err != nil {
			fmt.Printf("Note: Failed to set cursor theme.\n")
		}
	}

	fmt.Printf("✓ Theme '%s' applied successfully!\n", themeName)
	return []sdk.Result{{
		Item:    themeName,
		Status:  sdk.StatusInstalled,
		Changes: []sdk.Change{{Kind: "gsetting", Action: "set", Name: "org.gnome.desktop.interface.gtk-theme", Detail: map[string]any{"theme": themeName}}},
	}}, nil
}

func (p *PantheonPlugin) handleBackup(ctx context.Context, cc *sdk.CommandContext, items []PantheonItem, settings PantheonSettings) ([]sdk.Result, error) {
	if err := oneDirectory(cc, len(items), firstNonEmpty(settings.BackupDir, settings.Path)); err != nil {
		return nil, err
	}
	if err := p.requirePantheon(); err != nil {
		return nil, err
	}
	backupDir := firstNonEmpty(settings.BackupDir, settings.Path, itemPath(items))
	isDefault := backupDir == ""
	if isDefault {
		backupDir = filepath.Join(sdk.PathsForHome("").Backups(), "pantheon")
	}
	if cc.Options.DryRun {
		return cc.ItemResults("backup", sdk.Result{Status: sdk.StatusPlanned}), nil
	}

	if err := settingsfile.MakeBackupDir(backupDir, isDefault); err != nil {
		return nil, fmt.Errorf("failed to create backup directory: %w", err)
	}

	var allOutput strings.Builder
	fmt.Fprintf(&allOutput, "# Pantheon Settings Backup - %s\n", time.Now().Format(time.RFC3339))

	var dumped settingsBatch
	for _, schema := range pantheonSchemas {
		cmd := exec.CommandContext(ctx, "dconf", "dump", schema)
		output, err := cmd.Output()
		if dumped.record(err) != nil {
			fmt.Printf("Warning: Failed to dump %s: %v\n", schema, err)
			continue
		}

		fmt.Fprintf(&allOutput, "\n%s%s\n", pantheonSchemaHeader, schema)
		allOutput.Write(output)
	}
	if dumped.applied == 0 {
		return nil, fmt.Errorf("failed to back up Pantheon settings: no schema could be dumped: %w", dumped.first)
	}

	if _, err := parsePantheonBackup(allOutput.String()); err != nil {
		return nil, fmt.Errorf("failed to back up Pantheon settings: %w", err)
	}

	backupFile, err := settingsfile.NewBackup(backupDir, "pantheon-settings-", ".conf")
	if err != nil {
		return nil, fmt.Errorf("failed to create backup file: %w", err)
	}
	fmt.Printf("Creating backup at: %s\n", backupFile)
	if err := os.WriteFile(backupFile, []byte(allOutput.String()), 0o600); err != nil {
		_ = os.Remove(backupFile)
		return nil, fmt.Errorf("failed to write backup file: %w", err)
	}

	settingsfile.TightenBackups(backupDir, "pantheon-settings-", ".conf")
	fmt.Printf("✓ Backup created successfully: %s\n", backupFile)
	return cc.ItemResults("backup", sdk.Result{
		Status:  sdk.StatusInstalled,
		Changes: []sdk.Change{{Kind: "file", Action: "create", Name: backupFile}},
	}), nil
}

func (p *PantheonPlugin) handleRestore(ctx context.Context, cc *sdk.CommandContext, items []PantheonItem, settings PantheonSettings) ([]sdk.Result, error) {
	if err := oneValue(cc, len(items), "backup file", "backup-file", firstNonEmpty(settings.BackupFile, settings.Path)); err != nil {
		return nil, err
	}
	if err := p.requirePantheon(); err != nil {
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
	fmt.Println("WARNING: This will overwrite your current Pantheon settings!")
	fmt.Print("Continue? [y/N]: ")

	response, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && (!errors.Is(err, io.EOF) || response == "") {
		return nil, fmt.Errorf("failed to read user input: %w", err)
	}
	if strings.ToLower(strings.TrimSpace(response)) != "y" {
		fmt.Println("Restore cancelled.")
		return []sdk.Result{{Item: backupFile, Status: sdk.StatusSkipped}}, nil
	}

	content, err := os.ReadFile(backupFile)
	if err != nil {
		return nil, fmt.Errorf("failed to read backup file: %w", err)
	}
	sections, err := parsePantheonBackup(string(content))
	if err != nil {
		return nil, fmt.Errorf("invalid backup %s: %w", backupFile, err)
	}

	var failures []string
	var firstErr error
	for _, section := range sections {
		if err := dconfLoad(ctx, section.schema, section.content); err != nil {
			fmt.Printf("✗ Failed to restore %s: %v\n", section.schema, err)
			failures = append(failures, section.schema)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		fmt.Printf("✓ Restored %s\n", section.schema)
	}
	if firstErr != nil {
		return nil, fmt.Errorf("restored %d of %d schemas; failed: %s: %w", len(sections)-len(failures), len(sections), strings.Join(failures, ", "), firstErr)
	}

	fmt.Println("✓ Pantheon settings restored successfully!")
	return []sdk.Result{{
		Item:    backupFile,
		Status:  sdk.StatusInstalled,
		Changes: []sdk.Change{{Kind: "dconf", Action: "restore", Name: backupFile}},
	}}, nil
}

// pantheonSchemas are the dconf directories handleBackup dumps, in order. A
// restore loads only these directories.
var pantheonSchemas = []string{
	"/org/gnome/desktop/",
	"/io/elementary/",
	"/net/launchpad/plank/",
}

// pantheonSection is one schema's `dconf dump` output from a backup.
type pantheonSection struct {
	schema  string
	content string
}

const pantheonSchemaHeader = "# Schema: "

// parsePantheonBackup splits a handleBackup file into `# Schema: <dir>` sections.
func parsePantheonBackup(content string) ([]pantheonSection, error) {
	var sections []pantheonSection
	seen := map[string]bool{}
	var current *pantheonSection
	var body []string
	flush := func() error {
		if current == nil {
			return nil
		}
		for len(body) > 0 && strings.TrimSpace(body[len(body)-1]) == "" {
			body = body[:len(body)-1]
		}
		for len(body) > 0 && strings.TrimSpace(body[0]) == "" {
			body = body[1:]
		}
		if len(body) > 0 {
			if first := strings.TrimSpace(body[0]); !strings.HasPrefix(first, "[") || !strings.HasSuffix(first, "]") {
				return fmt.Errorf("schema %s does not start with a [group] line; recreate the backup with 'devex desktop-pantheon backup'", current.schema)
			}
			current.content = strings.Join(body, "\n") + "\n"
			sections = append(sections, *current)
		}
		current, body = nil, nil
		return nil
	}

	for number, line := range strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n") {
		if strings.HasPrefix(line, pantheonSchemaHeader) {
			if err := flush(); err != nil {
				return nil, err
			}
			schema := strings.TrimSpace(strings.TrimPrefix(line, pantheonSchemaHeader))
			if !slices.Contains(pantheonSchemas, schema) {
				return nil, fmt.Errorf("line %d: unsupported schema %q; expected one of %s", number+1, schema, strings.Join(pantheonSchemas, ", "))
			}
			if seen[schema] {
				return nil, fmt.Errorf("line %d: schema %s appears more than once", number+1, schema)
			}
			seen[schema] = true
			current = &pantheonSection{schema: schema}
			continue
		}
		if current == nil {
			if trimmed := strings.TrimSpace(line); trimmed != "" && !strings.HasPrefix(trimmed, "#") {
				return nil, fmt.Errorf("line %d: settings appear before the first %q header; this is not a Pantheon backup", number+1, strings.TrimSpace(pantheonSchemaHeader))
			}
			continue
		}
		body = append(body, line)
	}
	if err := flush(); err != nil {
		return nil, err
	}
	if len(sections) == 0 {
		return nil, fmt.Errorf("no settings to restore; the backup has no non-empty %q sections", strings.TrimSpace(pantheonSchemaHeader))
	}
	return sections, nil
}

// dconfLoad writes one dconf directory's keyfile through `dconf load` stdin.
func dconfLoad(ctx context.Context, schema, content string) error {
	cmd := sdk.NewCommandContext(ctx, "dconf", "load", schema)
	cmd.Stdin = strings.NewReader(content)
	return cmd.Run()
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func itemPath(items []PantheonItem) string {
	if len(items) == 0 {
		return ""
	}
	return firstNonEmpty(items[0].Path, items[0].ID)
}

func itemTheme(items []PantheonItem) string {
	if len(items) == 0 {
		return ""
	}
	return firstNonEmpty(items[0].Theme, items[0].ID)
}

// setGSetting sets a Pantheon setting using gsettings.
func setGSetting(ctx context.Context, schema, key, value string) error {
	cmd := exec.CommandContext(ctx, "gsettings", "set", schema, key, value)
	return cmd.Run()
}

func main() {
	sdk.Serve(NewPantheonPlugin())
}
