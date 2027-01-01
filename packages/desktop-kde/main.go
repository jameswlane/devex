package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var version = "dev" // Set by goreleaser

// KDEItem is a typed per-item payload accepted by desktop-kde commands.
type KDEItem struct {
	ID       string   `json:"id,omitempty"`
	Packages []string `json:"packages,omitempty"`
	Path     string   `json:"path,omitempty"`
	Theme    string   `json:"theme,omitempty"`
	Font     string   `json:"font,omitempty"`
	Widget   string   `json:"widget,omitempty"`
}

// KDESettings holds provider-wide settings for desktop-kde commands.
type KDESettings struct {
	ExpectedPlan string   `json:"expected_plan,omitempty"`
	Theme        string   `json:"theme,omitempty"`
	Wallpaper    string   `json:"wallpaper,omitempty"`
	Widget       string   `json:"widget,omitempty"`
	Path         string   `json:"path,omitempty"`
	BackupDir    string   `json:"backup_dir,omitempty"`
	BackupFile   string   `json:"backup_file,omitempty"`
	Fonts        []string `json:"fonts,omitempty"`
}

// KDEPlugin implements KDE Plasma desktop environment configuration over protocol v2.
type KDEPlugin struct {
	*sdk.BasePlugin
	provider *sdk.Provider[KDEItem, KDESettings]
	desktop  *DesktopManager
	widgets  *WidgetManager
	fonts    *FontManager
	themes   *ThemeManager
	backup   *BackupManager
}

// NewKDEPlugin creates a new KDE plugin wired for protocol v2.
func NewKDEPlugin() *KDEPlugin {
	info := sdk.PluginInfo{
		APIVersion:  sdk.APIVersion,
		Name:        "desktop-kde",
		Version:     version,
		Description: "KDE Plasma desktop environment configuration for DevEx",
		Author:      "DevEx Team",
		Repository:  "https://github.com/jameswlane/devex",
		Tags:        []string{"desktop", "kde", "plasma", "linux", "qt"},
		Provides:    []string{"kde"},
		Roles:       []string{"desktop"},
		Requires:    []string{},
		Schemas:     []string{},
		Commands: []sdk.PluginCommand{
			{Name: "describe", Description: "Preview exact configure or install-fonts commands as JSON"},
			{
				Name:        "configure",
				Description: "Configure KDE Plasma desktop settings",
				Usage:       "Apply DevEx KDE Plasma desktop configuration including themes, panels, and settings",
				Flags: map[string]string{
					"expected-plan": "SHA-256 hash of a previously previewed plan",
				},
			},
			{
				Name:        "set-background",
				Description: "Set desktop wallpaper",
				Usage:       "Set KDE Plasma desktop wallpaper from a file path or URL",
			},
			{
				Name:        "configure-panel",
				Description: "Configure KDE Plasma panel",
				Usage:       "Configure KDE Plasma panel appearance and behavior",
			},
			{
				Name:        "install-widgets",
				Description: "Install KDE Plasma widgets",
				Usage:       "Install and configure KDE Plasma desktop widgets",
			},
			{
				Name:        "list-widgets",
				Description: "List installed widgets",
				Usage:       "List all installed KDE Plasma widgets",
			},
			{
				Name:        "remove-widget",
				Description: "Remove a widget",
				Usage:       "Remove a specific KDE Plasma widget",
			},
			{
				Name:        "configure-widget",
				Description: "Configure widget settings",
				Usage:       "Get help on configuring KDE Plasma widgets",
			},
			{
				Name:        "apply-theme",
				Description: "Apply KDE themes",
				Usage:       "Apply Qt, KDE, and Plasma themes",
			},
			{
				Name:        "install-fonts",
				Description: "Install and configure fonts",
				Usage:       "Install development fonts and configure KDE font settings",
				Privilege:   &systemScope,
			},
			{
				Name:        "configure-fonts",
				Description: "Configure font settings",
				Usage:       "Set system and monospace fonts for KDE Plasma",
			},
			{
				Name:        "list-themes",
				Description: "List available themes",
				Usage:       "List installed Plasma, Qt, and color schemes",
			},
			{
				Name:        "restart-plasma",
				Description: "Restart Plasma Shell",
				Usage:       "Restart KDE Plasma Shell to apply changes",
			},
			{
				Name:        "backup",
				Description: "Backup current KDE settings",
				Usage:       "Create a backup of current KDE configuration",
			},
			{
				Name:        "restore",
				Description: "Restore KDE settings from backup",
				Usage:       "Restore KDE configuration from a previous backup",
			},
			{
				Name:        "list-backups",
				Description: "List available backups",
				Usage:       "List all available KDE configuration backups",
			},
		},
	}

	plugin := &KDEPlugin{
		BasePlugin: sdk.NewBasePlugin(info),
		desktop:    NewDesktopManager(),
		widgets:    NewWidgetManager(),
		fonts:      NewFontManager(),
		themes:     NewThemeManager(),
		backup:     NewBackupManager(),
	}
	plugin.initProvider(info)
	return plugin
}

func (p *KDEPlugin) initProvider(info sdk.PluginInfo) {
	prov := sdk.NewProvider[KDEItem, KDESettings](info)
	prov.Handle("configure", noArguments(p.handleConfigure))
	prov.Handle("set-background", p.handleSetBackground)
	prov.Handle("configure-panel", noArguments(p.handleConfigurePanel))
	prov.Handle("install-widgets", noArguments(p.handleInstallWidgets))
	prov.Handle("list-widgets", noArguments(p.handleListWidgets))
	prov.Handle("remove-widget", p.handleRemoveWidget)
	prov.Handle("configure-widget", noArguments(p.handleConfigureWidget))
	prov.Handle("apply-theme", p.handleApplyTheme)
	prov.Handle("install-fonts", p.handleInstallFonts)
	prov.Handle("configure-fonts", p.handleConfigureFonts)
	prov.Handle("list-themes", noArguments(p.handleListThemes))
	prov.Handle("restart-plasma", noArguments(p.handleRestartPlasma))
	prov.Handle("backup", p.handleBackup)
	prov.Handle("restore", p.handleRestore)
	prov.Handle("list-backups", p.handleListBackups)
	prov.HandleDescribe(describeNoArguments(p.handleDescribe, "configure"))
	p.provider = prov
}

// Info returns the plugin's protocol v2 manifest.
func (p *KDEPlugin) Info() sdk.PluginInfo {
	if p.provider != nil {
		return p.provider.Info()
	}
	return p.BasePlugin.Info()
}

// ExecuteRequest dispatches a protocol v2 request. A describe request without a
// target_command returns the raw [][]string native command plan consumed by
// setup desktop consent and plan-hash verification.
func (p *KDEPlugin) ExecuteRequest(ctx context.Context, req sdk.Request, emitter *sdk.EventEmitter) ([]sdk.Result, error) {
	if p.provider == nil {
		p.initProvider(p.BasePlugin.Info())
	}
	if req.Command == sdk.CommandDescribe && planDescribe(req) {
		if req.APIVersion != sdk.APIVersion {
			return nil, fmt.Errorf("plugin %s requires request api_version %d, got %d", p.Info().Name, sdk.APIVersion, req.APIVersion)
		}
		return p.handlePlanDescribe(req)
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
	case "install-fonts":
		return !req.Options.DryRun
	}
	return false
}

func (p *KDEPlugin) handlePlanDescribe(req sdk.Request) ([]sdk.Result, error) {
	var settings KDESettings
	if len(req.Settings) > 0 && string(req.Settings) != "null" {
		if err := json.Unmarshal(req.Settings, &settings); err != nil {
			return nil, fmt.Errorf("decode describe settings: %w", err)
		}
	}
	items := make([]KDEItem, 0, len(req.Items))
	for i, raw := range req.Items {
		var item KDEItem
		if len(raw) > 0 && string(raw) != "null" {
			if err := json.Unmarshal(raw, &item); err != nil {
				return nil, fmt.Errorf("decode describe item %d: %w", i, err)
			}
		}
		items = append(items, item)
	}
	// devex plugin run names the plan as a target: describe install-fonts hack.
	if target := strings.TrimSpace(req.TargetCommand); target != "" {
		items = append([]KDEItem{{ID: target}}, items...)
	}

	if len(items) == 0 {
		data, err := p.desktop.Describe()
		if err != nil {
			return nil, err
		}
		return []sdk.Result{{Item: "configure", Status: sdk.StatusPlanned, Data: data}}, nil
	}

	switch items[0].ID {
	case "install-fonts":
		fonts := collectFontArgs(items[1:], settings)
		data, err := p.fonts.Describe(fonts)
		if err != nil {
			return nil, err
		}
		return []sdk.Result{{Item: "install-fonts", Status: sdk.StatusPlanned, Data: data}}, nil
	default:
		return nil, fmt.Errorf("usage: describe [install-fonts [font...]]")
	}
}

func (p *KDEPlugin) handleDescribe(_ context.Context, _ *sdk.CommandContext, targetCommand string, items []KDEItem, settings KDESettings) (sdk.Description, error) {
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
				Detail: "Apply KDE Plasma desktop setting",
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
	default:
		return sdk.Description{}, sdk.ErrDescribeUnsupported
	}
}

func (p *KDEPlugin) requireKDE(command string) error {
	if !isKDEAvailableFor(command) {
		return fmt.Errorf("KDE Plasma desktop environment is not available on this system")
	}
	return nil
}

func (p *KDEPlugin) handleConfigure(ctx context.Context, cc *sdk.CommandContext, _ []KDEItem, settings KDESettings) ([]sdk.Result, error) {
	if err := p.requireKDE("configure"); err != nil {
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

func (p *KDEPlugin) handleSetBackground(ctx context.Context, cc *sdk.CommandContext, items []KDEItem, settings KDESettings) ([]sdk.Result, error) {
	if err := oneValue(cc, len(items), "image", "wallpaper", firstNonEmpty(settings.Wallpaper, settings.Path)); err != nil {
		return nil, err
	}
	if err := p.requireKDE("set-background"); err != nil {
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
		Changes: []sdk.Change{{Kind: "kconfig", Action: "set", Name: "wallpaper", Detail: map[string]any{"path": wallpaper}}},
	}}, nil
}

func (p *KDEPlugin) handleConfigurePanel(ctx context.Context, cc *sdk.CommandContext, _ []KDEItem, _ KDESettings) ([]sdk.Result, error) {
	if err := p.requireKDE("configure-panel"); err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: "configure-panel", Status: sdk.StatusPlanned}}, nil
	}
	changes, err := p.desktop.ConfigurePanel(ctx)
	if err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "configure-panel", Status: sdk.StatusInstalled, Changes: changes}}, nil
}

func (p *KDEPlugin) handleInstallWidgets(ctx context.Context, cc *sdk.CommandContext, _ []KDEItem, _ KDESettings) ([]sdk.Result, error) {
	if err := p.requireKDE("install-widgets"); err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: "install-widgets", Status: sdk.StatusPlanned}}, nil
	}
	if err := p.widgets.InstallWidgets(ctx); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "install-widgets", Status: sdk.StatusInstalled}}, nil
}

func (p *KDEPlugin) handleListWidgets(ctx context.Context, _ *sdk.CommandContext, _ []KDEItem, _ KDESettings) ([]sdk.Result, error) {
	if err := p.requireKDE("list-widgets"); err != nil {
		return nil, err
	}
	if err := p.widgets.ListWidgets(ctx); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "list-widgets", Status: sdk.StatusInstalled}}, nil
}

func (p *KDEPlugin) handleRemoveWidget(ctx context.Context, cc *sdk.CommandContext, items []KDEItem, settings KDESettings) ([]sdk.Result, error) {
	if err := oneValue(cc, len(items), "widget", "widget", firstNonEmpty(settings.Widget)); err != nil {
		return nil, err
	}
	if err := p.requireKDE("remove-widget"); err != nil {
		return nil, err
	}
	widget := firstNonEmpty(settings.Widget, itemWidget(items))
	if widget == "" {
		return nil, fmt.Errorf("please provide a widget name to remove")
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: widget, Status: sdk.StatusPlanned}}, nil
	}
	if err := p.widgets.RemoveWidget(ctx, widget); err != nil {
		return nil, err
	}
	return []sdk.Result{{
		Item:    widget,
		Status:  sdk.StatusRemoved,
		Changes: []sdk.Change{{Kind: "widget", Action: "remove", Name: widget}},
	}}, nil
}

func (p *KDEPlugin) handleConfigureWidget(ctx context.Context, _ *sdk.CommandContext, _ []KDEItem, _ KDESettings) ([]sdk.Result, error) {
	if err := p.requireKDE("configure-widget"); err != nil {
		return nil, err
	}
	if err := p.widgets.ConfigureWidget(ctx); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "configure-widget", Status: sdk.StatusInstalled}}, nil
}

func (p *KDEPlugin) handleApplyTheme(ctx context.Context, cc *sdk.CommandContext, items []KDEItem, settings KDESettings) ([]sdk.Result, error) {
	if err := oneValue(cc, len(items), "theme", "theme", firstNonEmpty(settings.Theme)); err != nil {
		return nil, err
	}
	if err := p.requireKDE("apply-theme"); err != nil {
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
		Changes: []sdk.Change{{Kind: "kconfig", Action: "set", Name: "theme", Detail: map[string]any{"theme": theme}}},
	}}, nil
}

func (p *KDEPlugin) handleInstallFonts(ctx context.Context, cc *sdk.CommandContext, items []KDEItem, settings KDESettings) ([]sdk.Result, error) {
	if err := p.requireKDE("install-fonts"); err != nil {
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
		Changes: []sdk.Change{{Kind: "package", Action: "install", Name: "kde-fonts"}},
	}), nil
}

func (p *KDEPlugin) handleConfigureFonts(ctx context.Context, cc *sdk.CommandContext, items []KDEItem, settings KDESettings) ([]sdk.Result, error) {
	if err := oneValue(cc, len(items), "font", "fonts", firstNonEmpty(settings.Fonts...)); err != nil {
		return nil, err
	}
	fonts := collectFontArgs(items, settings)
	if len(fonts) > 1 {
		return nil, fmt.Errorf("%s takes one font, as an argument or with --fonts", cc.Request.Command)
	}
	if err := p.requireKDE("configure-fonts"); err != nil {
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

func (p *KDEPlugin) handleListThemes(ctx context.Context, _ *sdk.CommandContext, _ []KDEItem, _ KDESettings) ([]sdk.Result, error) {
	if err := p.requireKDE("list-themes"); err != nil {
		return nil, err
	}
	if err := p.themes.ListThemes(ctx); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "list-themes", Status: sdk.StatusInstalled}}, nil
}

func (p *KDEPlugin) handleRestartPlasma(ctx context.Context, cc *sdk.CommandContext, _ []KDEItem, _ KDESettings) ([]sdk.Result, error) {
	if err := p.requireKDE("restart-plasma"); err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: "restart-plasma", Status: sdk.StatusPlanned}}, nil
	}
	if err := p.desktop.RestartPlasma(ctx); err != nil {
		return nil, err
	}
	return []sdk.Result{{
		Item:    "restart-plasma",
		Status:  sdk.StatusInstalled,
		Changes: []sdk.Change{{Kind: "service", Action: "restart", Name: "plasmashell"}},
	}}, nil
}

func (p *KDEPlugin) handleBackup(ctx context.Context, cc *sdk.CommandContext, items []KDEItem, settings KDESettings) ([]sdk.Result, error) {
	if err := oneDirectory(cc, len(items), firstNonEmpty(settings.BackupDir, settings.Path)); err != nil {
		return nil, err
	}
	if err := p.requireKDE("backup"); err != nil {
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

func (p *KDEPlugin) handleRestore(ctx context.Context, cc *sdk.CommandContext, items []KDEItem, settings KDESettings) ([]sdk.Result, error) {
	if err := oneValue(cc, len(items), "backup file", "backup-file", firstNonEmpty(settings.BackupFile, settings.Path)); err != nil {
		return nil, err
	}
	if err := p.requireKDE("restore"); err != nil {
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
		if _, err := readBackupMembers(backupFile); err != nil {
			return nil, fmt.Errorf("failed to read backup: %w", err)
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
		Changes: []sdk.Change{{Kind: "kconfig", Action: "restore", Name: backupFile}},
	}}, nil
}

func (p *KDEPlugin) handleListBackups(ctx context.Context, cc *sdk.CommandContext, items []KDEItem, settings KDESettings) ([]sdk.Result, error) {
	if err := oneDirectory(cc, len(items), firstNonEmpty(settings.BackupDir, settings.Path)); err != nil {
		return nil, err
	}
	if err := p.requireKDE("list-backups"); err != nil {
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

func itemValue(items []KDEItem) string {
	if len(items) == 0 {
		return ""
	}
	return firstNonEmpty(items[0].Path, items[0].ID)
}

func itemTheme(items []KDEItem) string {
	if len(items) == 0 {
		return ""
	}
	return firstNonEmpty(items[0].Theme, items[0].ID)
}

func itemWidget(items []KDEItem) string {
	if len(items) == 0 {
		return ""
	}
	return firstNonEmpty(items[0].Widget, items[0].ID)
}

func collectFontArgs(items []KDEItem, settings KDESettings) []string {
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

// isKDEAvailableFor gates a command on KDE availability. install-fonts only installs
// distribution font packages and refreshes caches, and its declared system scope
// means hosts launch it through sudo, which drops desktop session variables. It
// therefore requires KDE to be installed rather than a running session.
func isKDEAvailableFor(command string) bool {
	if command == "install-fonts" {
		return sdk.CommandExists("kwriteconfig5")
	}
	return isKDEAvailable()
}

// isKDEAvailable checks if KDE is available.
func isKDEAvailable() bool {
	if !sdk.CommandExists("kwriteconfig5") {
		return false
	}
	desktop := os.Getenv("XDG_CURRENT_DESKTOP")
	session := os.Getenv("DESKTOP_SESSION")

	return strings.Contains(strings.ToLower(desktop), "kde") ||
		strings.Contains(strings.ToLower(session), "kde") ||
		strings.Contains(strings.ToLower(session), "plasma")
}

func main() {
	sdk.Serve(NewKDEPlugin())
}
