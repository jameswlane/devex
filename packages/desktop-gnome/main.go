package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var version = "dev" // Set by goreleaser

// GNOMEItem is a typed per-item payload accepted by desktop-gnome commands.
type GNOMEItem struct {
	ID       string   `json:"id,omitempty" devex:"describes=install-extensions|describe"`
	Packages []string `json:"packages,omitempty"`
	Path     string   `json:"path,omitempty"`
	Theme    string   `json:"theme,omitempty"`
	Font     string   `json:"font,omitempty"`
}

// GNOMESettings holds provider-wide settings for desktop-gnome commands.
type GNOMESettings struct {
	ExpectedPlan string   `json:"expected_plan,omitempty"`
	Extensions   string   `json:"extensions,omitempty"`
	Theme        string   `json:"theme,omitempty"`
	Wallpaper    string   `json:"wallpaper,omitempty"`
	Path         string   `json:"path,omitempty"`
	BackupDir    string   `json:"backup_dir,omitempty"`
	BackupFile   string   `json:"backup_file,omitempty"`
	Fonts        []string `json:"fonts,omitempty"`
}

// GNOMEPlugin implements GNOME desktop environment configuration over protocol v2.
type GNOMEPlugin struct {
	*sdk.BasePlugin
	provider   *sdk.Provider[GNOMEItem, GNOMESettings]
	desktop    *DesktopManager
	extensions *ExtensionManager
	fonts      *FontManager
	themes     *ThemeManager
	backup     *BackupManager
}

// NewGNOMEPlugin creates a new GNOME plugin wired for protocol v2.
func NewGNOMEPlugin() *GNOMEPlugin {
	info := sdk.PluginInfo{
		APIVersion:  sdk.APIVersion,
		Name:        "desktop-gnome",
		Version:     version,
		Description: "GNOME desktop environment configuration for DevEx",
		Author:      "DevEx Team",
		Repository:  "https://github.com/jameswlane/devex",
		Tags:        []string{"desktop", "gnome", "linux", "gtk"},
		Provides:    []string{"gnome"},
		Roles:       []string{"desktop"},
		Requires:    []string{},
		Schemas:     []string{},
		Commands: []sdk.PluginCommand{
			{Name: "describe", Description: "Preview configure commands, or describe install-extensions --extensions FILE or install-fonts [font...]"},
			{
				Name:        "configure",
				Description: "Configure GNOME desktop settings",
				Usage:       "Apply DevEx GNOME desktop configuration including themes, extensions, and settings",
				Flags: map[string]string{
					"expected-plan": "SHA-256 hash of a previously previewed plan",
				},
			},
			{
				Name:        "set-background",
				Description: "Set desktop wallpaper",
				Usage:       "Set GNOME desktop wallpaper from a file path or URL",
			},
			{
				Name:        "configure-dock",
				Description: "Configure GNOME dock/dash",
				Usage:       "Configure GNOME dock appearance and behavior",
			},
			{
				Name:        "install-extensions",
				Description: "Install GNOME extensions",
				Usage:       "Install declared extensions: --extensions FILE --expected-plan HASH",
				Flags: map[string]string{
					"extensions":    "Path to extension declaration JSON file",
					"expected-plan": "SHA-256 hash of a previously previewed plan",
				},
			},
			{
				Name:        "apply-theme",
				Description: "Apply GTK and Shell themes",
				Usage:       "Apply GTK, icon, and GNOME Shell themes",
			},
			{
				Name:        "install-fonts",
				Description: "Install and configure fonts",
				Usage:       "Install development fonts and configure GNOME font settings",
				Privilege:   &systemScope,
			},
			{
				Name:        "configure-fonts",
				Description: "Configure font settings",
				Usage:       "Set system, document, and monospace fonts for GNOME",
			},
			{
				Name:        "list-themes",
				Description: "List available themes",
				Usage:       "List installed GTK, Shell, and icon themes",
			},
			{
				Name:        "backup",
				Description: "Backup current GNOME settings",
				Usage:       "Create a backup of current GNOME configuration",
			},
			{
				Name:        "restore",
				Description: "Restore GNOME settings from backup",
				Usage:       "Restore GNOME configuration from a previous backup",
			},
			{
				Name:        "list-backups",
				Description: "List available backups",
				Usage:       "List all available GNOME configuration backups",
			},
		},
	}

	plugin := &GNOMEPlugin{
		BasePlugin: sdk.NewBasePlugin(info),
		desktop:    NewDesktopManager(),
		extensions: NewExtensionManager(),
		fonts:      NewFontManager(),
		themes:     NewThemeManager(),
		backup:     NewBackupManager(),
	}
	plugin.initProvider(info)
	return plugin
}

func (p *GNOMEPlugin) initProvider(info sdk.PluginInfo) {
	prov := sdk.NewProvider[GNOMEItem, GNOMESettings](info)
	prov.Handle("configure", noArguments(p.handleConfigure))
	prov.Handle("set-background", p.handleSetBackground)
	prov.Handle("configure-dock", noArguments(p.handleConfigureDock))
	prov.Handle("install-extensions", noArguments(p.handleInstallExtensions))
	prov.Handle("apply-theme", p.handleApplyTheme)
	prov.Handle("install-fonts", p.handleInstallFonts)
	prov.Handle("configure-fonts", p.handleConfigureFonts)
	prov.Handle("list-themes", noArguments(p.handleListThemes))
	prov.Handle("backup", p.handleBackup)
	prov.Handle("restore", p.handleRestore)
	prov.Handle("list-backups", p.handleListBackups)
	prov.HandleDescribe(describeNoArguments(p.handleDescribe, "configure", "install-extensions"))
	p.provider = prov
}

// Info returns the plugin's protocol v2 manifest.
func (p *GNOMEPlugin) Info() sdk.PluginInfo {
	if p.provider != nil {
		return p.provider.Info()
	}
	return p.BasePlugin.Info()
}

// ExecuteRequest dispatches a protocol v2 request. A describe request without a
// target_command returns the raw [][]string native command plan consumed by
// setup desktop consent and plan-hash verification.
func (p *GNOMEPlugin) ExecuteRequest(ctx context.Context, req sdk.Request, emitter *sdk.EventEmitter) ([]sdk.Result, error) {
	if p.provider == nil {
		p.initProvider(p.BasePlugin.Info())
	}
	if req.Command == sdk.CommandDescribe && planDescribe(req) {
		if req.APIVersion != sdk.APIVersion {
			return nil, fmt.Errorf("plugin %s requires request api_version %d, got %d", p.Info().Name, sdk.APIVersion, req.APIVersion)
		}
		return p.handlePlanDescribe(ctx, req)
	}
	return p.provider.ExecuteRequest(ctx, req, emitter)
}

// planDescribe reports whether describe returns the raw command plan that
// setup consent and --expected-plan hash. devex plugin run describe
// install-fonts names the plan as its target; the SDK's structured preview
// of the same command always sets dry_run and gets a Description instead.
func planDescribe(req sdk.Request) bool {
	switch strings.TrimSpace(req.TargetCommand) {
	case "":
		return true
	case "install-extensions", "install-fonts":
		return !req.Options.DryRun
	}
	return false
}

func (p *GNOMEPlugin) handlePlanDescribe(ctx context.Context, req sdk.Request) ([]sdk.Result, error) {
	var settings GNOMESettings
	if len(req.Settings) > 0 && string(req.Settings) != "null" {
		if err := json.Unmarshal(req.Settings, &settings); err != nil {
			return nil, fmt.Errorf("decode describe settings: %w", err)
		}
	}
	items := make([]GNOMEItem, 0, len(req.Items))
	for i, raw := range req.Items {
		var item GNOMEItem
		if len(raw) > 0 && string(raw) != "null" {
			if err := json.Unmarshal(raw, &item); err != nil {
				return nil, fmt.Errorf("decode describe item %d: %w", i, err)
			}
		}
		items = append(items, item)
	}
	// devex plugin run names the plan as a target: describe install-fonts hack.
	if target := strings.TrimSpace(req.TargetCommand); target != "" {
		items = append([]GNOMEItem{{ID: target}}, items...)
	}

	if len(items) == 0 {
		data, err := p.desktop.Describe()
		if err != nil {
			return nil, err
		}
		return []sdk.Result{{Item: "configure", Status: sdk.StatusPlanned, Data: data}}, nil
	}

	switch items[0].ID {
	case "install-extensions":
		if len(items) > 1 {
			return nil, fmt.Errorf("install-extensions takes no arguments")
		}
		data, err := p.extensions.Describe(ctx, settings.Extensions)
		if err != nil {
			return nil, err
		}
		return []sdk.Result{{Item: "install-extensions", Status: sdk.StatusPlanned, Data: data}}, nil
	case "install-fonts":
		fonts := collectFontArgs(items[1:], settings)
		data, err := p.fonts.Describe(fonts)
		if err != nil {
			return nil, err
		}
		return []sdk.Result{{Item: "install-fonts", Status: sdk.StatusPlanned, Data: data}}, nil
	default:
		return nil, fmt.Errorf("usage: describe [install-extensions --extensions FILE | install-fonts [font...]]")
	}
}

func (p *GNOMEPlugin) handleDescribe(ctx context.Context, _ *sdk.CommandContext, targetCommand string, items []GNOMEItem, settings GNOMESettings) (sdk.Description, error) {
	desc := sdk.Description{
		SchemaVersion: sdk.DescriptionSchemaVersion,
		Plugin:        p.Info().Name,
		Command:       targetCommand,
		Actions:       []sdk.PlannedAction{},
	}
	switch targetCommand {
	case "configure":
		for _, command := range p.desktop.configurePlan() {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionShell,
				Target: strings.Join(command, " "),
				Scope:  sdk.ScopeUser,
				Detail: "Apply GNOME desktop setting",
			})
		}
		return desc, nil
	case "install-fonts":
		plan, err := p.fonts.installPlan(collectFontArgs(items, settings))
		if err != nil {
			return sdk.Description{}, err
		}
		for i, command := range plan {
			scope := sdk.ScopeUser
			kind := sdk.ActionShell
			if i == 0 {
				scope = sdk.ScopeSystem
				kind = sdk.ActionPackage
			}
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   kind,
				Target: strings.Join(command, " "),
				Scope:  scope,
			})
		}
		return desc, nil
	case "install-extensions":
		if strings.TrimSpace(settings.Extensions) == "" {
			return sdk.Description{}, fmt.Errorf("declare extensions with --extensions FILE; preview with describe install-extensions")
		}
		changes := sdk.NewChanges(true)
		plan, err := p.extensions.resolve(ctx, settings.Extensions, changes)
		if err != nil {
			return sdk.Description{}, err
		}
		desc.Downloads = changes.Description(desc.Plugin, desc.Command, nil).Downloads
		for _, step := range plan.steps {
			action := sdk.PlannedAction{
				Kind:   sdk.ActionShell,
				Target: strings.Join(step.command, " "),
				Scope:  sdk.ScopeUser,
			}
			if step.command[0] != extensionBundleRecord {
				action.Detail = step.named("")
			}
			desc.Actions = append(desc.Actions, action)
		}
		return desc, nil
	case sdk.CommandDescribe:
		// The raw plan setup and --expected-plan hash changes nothing, but it
		// downloads the extensions it names to hash them.
		if len(items) > 0 && items[0].ID == "install-extensions" {
			planned, err := p.handleDescribe(ctx, nil, items[0].ID, nil, settings)
			desc.Downloads = planned.Downloads
			desc.AlreadySatisfied = len(desc.Downloads) == 0
			return desc, err
		}
		desc.AlreadySatisfied = true
		return desc, nil
	default:
		return sdk.Description{}, sdk.ErrDescribeUnsupported
	}
}

func (p *GNOMEPlugin) requireGNOME(command string) error {
	if !isGNOMEAvailableFor(command) {
		return fmt.Errorf("GNOME desktop environment is not available on this system")
	}
	return nil
}

func (p *GNOMEPlugin) handleConfigure(ctx context.Context, cc *sdk.CommandContext, _ []GNOMEItem, settings GNOMESettings) ([]sdk.Result, error) {
	if err := p.requireGNOME("configure"); err != nil {
		return nil, err
	}
	hasExpected := settingsHasKey(cc.Request.Settings, "expected_plan")
	if err := p.desktop.checkAcceptedPlan(settings.ExpectedPlan, hasExpected); err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: "configure", Status: sdk.StatusPlanned}}, nil
	}
	changes, err := p.desktop.Configure(ctx)
	if err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "configure", Status: sdk.StatusInstalled, Changes: changes}}, nil
}

func (p *GNOMEPlugin) handleSetBackground(ctx context.Context, cc *sdk.CommandContext, items []GNOMEItem, settings GNOMESettings) ([]sdk.Result, error) {
	if err := oneValue(cc, len(items), "image", "wallpaper", firstNonEmpty(settings.Wallpaper, settings.Path)); err != nil {
		return nil, err
	}
	if err := p.requireGNOME("set-background"); err != nil {
		return nil, err
	}
	wallpaper := firstNonEmpty(settings.Wallpaper, settings.Path, itemValue(items))
	if cc.Options.DryRun {
		if err := p.desktop.ValidateBackground(wallpaper); err != nil {
			return nil, err
		}
		return []sdk.Result{{Item: wallpaper, Status: sdk.StatusPlanned}}, nil
	}
	if err := p.desktop.SetBackground(ctx, wallpaper); err != nil {
		return nil, err
	}
	return []sdk.Result{{
		Item:    wallpaper,
		Status:  sdk.StatusInstalled,
		Changes: []sdk.Change{{Kind: "gsetting", Action: "set", Name: "org.gnome.desktop.background.picture-uri", Detail: map[string]any{"path": wallpaper}}},
	}}, nil
}

func (p *GNOMEPlugin) handleConfigureDock(ctx context.Context, cc *sdk.CommandContext, _ []GNOMEItem, _ GNOMESettings) ([]sdk.Result, error) {
	if err := p.requireGNOME("configure-dock"); err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: "configure-dock", Status: sdk.StatusPlanned}}, nil
	}
	changes, err := p.desktop.ConfigureDock(ctx)
	if err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "configure-dock", Status: sdk.StatusInstalled, Changes: changes}}, nil
}

func (p *GNOMEPlugin) handleInstallExtensions(ctx context.Context, cc *sdk.CommandContext, _ []GNOMEItem, settings GNOMESettings) ([]sdk.Result, error) {
	if err := p.requireGNOME("install-extensions"); err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		plan, err := p.extensions.Preview(ctx, settings.Extensions, settings.ExpectedPlan)
		if err != nil {
			return nil, err
		}
		for _, line := range plan.preview() {
			cc.Progress("", line, 0)
		}
		return []sdk.Result{{Item: "install-extensions", Status: sdk.StatusPlanned, Changes: plan.changes()}}, nil
	}
	changes, err := p.extensions.InstallExtensions(ctx, settings.Extensions, settings.ExpectedPlan, func(message string, percent int) {
		cc.Progress("", message, percent)
	})
	if err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "install-extensions", Status: sdk.StatusInstalled, Changes: changes}}, nil
}

func (p *GNOMEPlugin) handleApplyTheme(ctx context.Context, cc *sdk.CommandContext, items []GNOMEItem, settings GNOMESettings) ([]sdk.Result, error) {
	if err := oneValue(cc, len(items), "theme", "theme", firstNonEmpty(settings.Theme)); err != nil {
		return nil, err
	}
	if err := p.requireGNOME("apply-theme"); err != nil {
		return nil, err
	}
	theme := firstNonEmpty(settings.Theme, itemTheme(items))
	if theme == "" {
		return nil, fmt.Errorf("please provide a theme name")
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: theme, Status: sdk.StatusPlanned}}, nil
	}
	if err := p.themes.ApplyTheme(ctx, theme); err != nil {
		return nil, err
	}
	return []sdk.Result{{
		Item:    theme,
		Status:  sdk.StatusInstalled,
		Changes: []sdk.Change{{Kind: "gsetting", Action: "set", Name: "org.gnome.desktop.interface.gtk-theme", Detail: map[string]any{"theme": theme}}},
	}}, nil
}

func (p *GNOMEPlugin) handleInstallFonts(ctx context.Context, cc *sdk.CommandContext, items []GNOMEItem, settings GNOMESettings) ([]sdk.Result, error) {
	if err := p.requireGNOME("install-fonts"); err != nil {
		return nil, err
	}
	fonts := collectFontArgs(items, settings)
	hasExpected := settingsHasKey(cc.Request.Settings, "expected_plan")
	if cc.Options.DryRun {
		if _, err := p.fonts.planWithAcceptance(fonts, settings.ExpectedPlan, hasExpected); err != nil {
			return nil, fmt.Errorf("failed to install fonts: %w", err)
		}
		return cc.ItemResults("install-fonts", sdk.Result{Status: sdk.StatusPlanned}), nil
	}
	if err := p.fonts.InstallFonts(ctx, fonts, settings.ExpectedPlan, hasExpected); err != nil {
		return nil, err
	}
	return cc.ItemResults("install-fonts", sdk.Result{
		Status:  sdk.StatusInstalled,
		Changes: []sdk.Change{{Kind: "package", Action: "install", Name: "gnome-fonts"}},
	}), nil
}

func (p *GNOMEPlugin) handleConfigureFonts(ctx context.Context, cc *sdk.CommandContext, items []GNOMEItem, settings GNOMESettings) ([]sdk.Result, error) {
	if err := oneValue(cc, len(items), "font", "fonts", firstNonEmpty(settings.Fonts...)); err != nil {
		return nil, err
	}
	fonts := collectFontArgs(items, settings)
	if len(fonts) > 1 {
		return nil, fmt.Errorf("%s takes one font, as an argument or with --fonts", cc.Request.Command)
	}
	if err := p.requireGNOME("configure-fonts"); err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		for _, font := range fonts {
			if err := validateFontName(font); err != nil {
				return nil, fmt.Errorf("invalid font name %q: %w", font, err)
			}
		}
		return cc.ItemResults("configure-fonts", sdk.Result{Status: sdk.StatusPlanned}), nil
	}
	changes, err := p.fonts.ConfigureFonts(ctx, fonts)
	if err != nil {
		return nil, err
	}
	return cc.ItemResults("configure-fonts", sdk.Result{Status: sdk.StatusInstalled, Changes: changes}), nil
}

func (p *GNOMEPlugin) handleListThemes(ctx context.Context, _ *sdk.CommandContext, _ []GNOMEItem, _ GNOMESettings) ([]sdk.Result, error) {
	if err := p.requireGNOME("list-themes"); err != nil {
		return nil, err
	}
	if err := p.themes.ListThemes(ctx); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "list-themes", Status: sdk.StatusInstalled}}, nil
}

func (p *GNOMEPlugin) handleBackup(ctx context.Context, cc *sdk.CommandContext, items []GNOMEItem, settings GNOMESettings) ([]sdk.Result, error) {
	if err := oneDirectory(cc, len(items), firstNonEmpty(settings.BackupDir, settings.Path)); err != nil {
		return nil, err
	}
	if err := p.requireGNOME("backup"); err != nil {
		return nil, err
	}
	dir := firstNonEmpty(settings.BackupDir, settings.Path, itemValue(items))
	if cc.Options.DryRun {
		return cc.ItemResults("backup", sdk.Result{Status: sdk.StatusPlanned}), nil
	}
	backupFile, err := p.backup.CreateBackup(ctx, dir)
	if err != nil {
		return nil, err
	}
	return cc.ItemResults("backup", sdk.Result{
		Status:  sdk.StatusInstalled,
		Changes: []sdk.Change{{Kind: "file", Action: "create", Name: backupFile}},
	}), nil
}

func (p *GNOMEPlugin) handleRestore(ctx context.Context, cc *sdk.CommandContext, items []GNOMEItem, settings GNOMESettings) ([]sdk.Result, error) {
	if err := oneValue(cc, len(items), "backup file", "backup-file", firstNonEmpty(settings.BackupFile, settings.Path)); err != nil {
		return nil, err
	}
	if err := p.requireGNOME("restore"); err != nil {
		return nil, err
	}
	backupFile := firstNonEmpty(settings.BackupFile, settings.Path, itemValue(items))
	if cc.Options.DryRun {
		if backupFile == "" {
			return nil, fmt.Errorf("please provide path to backup file")
		}
		if _, err := os.Stat(backupFile); err != nil {
			return nil, fmt.Errorf("backup file not found: %s", backupFile)
		}
		return []sdk.Result{{Item: backupFile, Status: sdk.StatusPlanned}}, nil
	}
	restored, err := p.backup.RestoreBackup(ctx, backupFile)
	if err != nil {
		return nil, err
	}
	if !restored {
		return []sdk.Result{{Item: backupFile, Status: sdk.StatusSkipped}}, nil
	}
	return []sdk.Result{{
		Item:    backupFile,
		Status:  sdk.StatusInstalled,
		Changes: []sdk.Change{{Kind: "dconf", Action: "restore", Name: backupFile}},
	}}, nil
}

func (p *GNOMEPlugin) handleListBackups(ctx context.Context, cc *sdk.CommandContext, items []GNOMEItem, settings GNOMESettings) ([]sdk.Result, error) {
	if err := oneDirectory(cc, len(items), firstNonEmpty(settings.BackupDir, settings.Path)); err != nil {
		return nil, err
	}
	if err := p.requireGNOME("list-backups"); err != nil {
		return nil, err
	}
	dir := firstNonEmpty(settings.BackupDir, settings.Path, itemValue(items))
	if err := p.backup.ListBackups(ctx, dir); err != nil {
		return nil, err
	}
	return cc.ItemResults("list-backups", sdk.Result{Status: sdk.StatusInstalled}), nil
}

func settingsHasKey(raw json.RawMessage, key string) bool {
	if len(raw) == 0 || string(raw) == "null" {
		return false
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return false
	}
	_, ok := m[key]
	return ok
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func itemValue(items []GNOMEItem) string {
	if len(items) == 0 {
		return ""
	}
	return firstNonEmpty(items[0].Path, items[0].ID)
}

func itemTheme(items []GNOMEItem) string {
	if len(items) == 0 {
		return ""
	}
	return firstNonEmpty(items[0].Theme, items[0].ID)
}

func collectFontArgs(items []GNOMEItem, settings GNOMESettings) []string {
	var fonts []string
	fonts = append(fonts, settings.Fonts...)
	for _, item := range items {
		switch {
		case item.Font != "":
			fonts = append(fonts, item.Font)
		case len(item.Packages) > 0:
			fonts = append(fonts, item.Packages...)
		case item.ID != "":
			fonts = append(fonts, item.ID)
		}
	}
	return fonts
}

// isGNOMEAvailableFor gates a command on GNOME availability. install-fonts only installs
// distribution font packages and refreshes caches, and its declared system scope
// means hosts launch it through sudo, which drops desktop session variables. It
// therefore requires GNOME to be installed rather than a running session.
func isGNOMEAvailableFor(command string) bool {
	if command == "install-fonts" {
		return sdk.CommandExists("gsettings")
	}
	return isGNOMEAvailable()
}

// isGNOMEAvailable checks if GNOME is available.
func isGNOMEAvailable() bool {
	if !sdk.CommandExists("gsettings") {
		return false
	}
	desktop := os.Getenv("XDG_CURRENT_DESKTOP")
	return strings.Contains(strings.ToLower(desktop), "gnome")
}

// setGSettingWithContext sets a GNOME setting using gsettings with context support.
func setGSettingWithContext(ctx context.Context, schema, key, value string) error {
	cmd := exec.CommandContext(ctx, "gsettings", "set", schema, key, value)
	return cmd.Run()
}

func main() {
	sdk.Serve(NewGNOMEPlugin())
}
