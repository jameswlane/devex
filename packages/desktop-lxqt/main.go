package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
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
				Usage:       "Configure the LXQt panel, session environment, X11 input and Qt mouse settings",
			},
			{
				Name:        "set-background",
				Description: "Set desktop wallpaper",
				Usage:       "Set the PCManFM-Qt LXQt wallpaper from a local image file",
			},
			{
				Name:        "configure-panel",
				Description: "Configure LXQt panel",
				Usage:       "Configure LXQt panel appearance and behavior",
			},
			{
				Name:        "configure-openbox",
				Description: "Configure Openbox window manager",
				Usage:       "Update Openbox rc.xml for an LXQt session using Openbox",
			},
			{
				Name:        "apply-theme",
				Description: "Apply an installed LXQt theme",
				Usage:       "Select an installed LXQt theme by name",
			},
			{
				Name:        "backup",
				Description: "Backup current LXQt settings",
				Usage:       "Save LXQt, Openbox and PCManFM-Qt LXQt settings to a private archive",
			},
			{
				Name:        "restore",
				Description: "Restore LXQt settings from backup",
				Usage:       "Save current settings before replacing folders from an LXQt backup",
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

const panelSettings = `[General]
panels=panel1

[panel1]
alignment=-1
animation-duration=0
desktop=0
hidable=false
hide-on-overlap=false
iconSize=22
lineCount=1
lockPanel=false
opacity=100
panelSize=32
position=Bottom
reserve-space=true
show-delay=0
visible-margin=true
width=100
width-percent=true
`

func (p *LXQtPlugin) handleBackup(_ context.Context, cc *sdk.CommandContext, items []LXQtItem, settings LXQtSettings) ([]sdk.Result, error) {
	if err := oneDirectory(cc, len(items), firstNonEmpty(settings.BackupDir, settings.Path)); err != nil {
		return nil, err
	}
	if err := p.requireLXQt(); err != nil {
		return nil, err
	}
	backupDir := backupDirectory(items, settings)
	if cc.Options.DryRun {
		return planned(firstNonEmpty(itemPath(items), "backup"), backupDir), nil
	}
	backupFile, err := folders().Backup(backupDir)
	if err != nil {
		return nil, fmt.Errorf("failed to create backup: %w", err)
	}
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
	backupFile := firstNonEmpty(settings.BackupFile, settings.Path, itemPath(items))
	if backupFile == "" {
		return nil, fmt.Errorf("please provide path to backup file")
	}
	if _, err := os.Stat(backupFile); err != nil {
		return nil, fmt.Errorf("backup file not found: %s", backupFile)
	}
	targets, err := restoreTargets(backupFile)
	if err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		return planned(backupFile, targets...), nil
	}
	confirmed, err := confirmRestore(ctx, backupFile)
	if err != nil {
		return nil, err
	}
	if !confirmed {
		fmt.Println("Restore cancelled.")
		return []sdk.Result{{Item: backupFile, Status: sdk.StatusSkipped}}, nil
	}

	changes, err := folders().Restore(backupFile)
	if err != nil {
		return nil, fmt.Errorf("failed to restore settings: %w", err)
	}
	fmt.Println("✓ Settings restored successfully!")
	fmt.Println(restart)
	return []sdk.Result{{Item: backupFile, Status: sdk.StatusInstalled, Changes: changes}}, nil
}

func confirmRestore(ctx context.Context, backupFile string) (bool, error) {
	required := errors.New("restore needs a typed confirmation. Run it in a terminal without --non-interactive")
	if sdk.IsUnattended(ctx) || os.Stdin.Name() == os.DevNull {
		return false, required
	}
	input, err := os.Stdin.Stat()
	if err != nil {
		return false, required
	}
	reader := bufio.NewReader(os.Stdin)
	// Check redirected input for EOF without blocking a terminal before the prompt.
	null, _ := os.Stat(os.DevNull)
	if input.Mode()&os.ModeCharDevice == 0 || os.SameFile(input, null) {
		if _, err = reader.Peek(1); err != nil {
			return false, required
		}
	}
	fmt.Printf("Restoring from backup: %s\n", backupFile)
	fmt.Println("This will save current settings and replace the folders in the backup.")
	fmt.Print("Continue? [y/N]: ")
	response, err := reader.ReadString('\n')
	if err != nil && (!errors.Is(err, io.EOF) || response == "") {
		return false, required
	}
	return strings.EqualFold(strings.TrimSpace(response), "y"), nil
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

const (
	panelFile   = "lxqt/panel.conf"
	sessionFile = "lxqt/session.conf"
	qtFile      = "lxqt/lxqt.conf"
	rcFile      = "openbox/rc.xml"
	desktopFile = "pcmanfm-qt/lxqt/settings.conf"
	restart     = "Log out and back in to load the saved settings."
)

func configPath(name string) string {
	dir := os.Getenv("XDG_CONFIG_HOME")
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(os.Getenv("HOME"), ".config")
	}
	return filepath.Join(dir, name)
}

func folders() settingsfile.Folders {
	return settingsfile.Folders{ConfigDir: configPath(""), Desktop: "lxqt", Names: []string{"lxqt", "openbox", filepath.Dir(desktopFile)}}
}

func backupDirectory(items []LXQtItem, settings LXQtSettings) string {
	return firstNonEmpty(settings.BackupDir, settings.Path, itemPath(items), filepath.Join(sdk.PathsForHome("").Backups(), "lxqt"))
}

func restoreTargets(archive string) ([]string, error) {
	if archive == "" {
		return nil, errors.New("please provide path to backup file")
	}
	names, err := folders().RestoreNames(archive)
	if err != nil {
		return nil, fmt.Errorf("invalid settings backup: %w", err)
	}
	if slices.Contains(names, filepath.Dir(desktopFile)) && sdk.CommandExists("pcmanfm-qt") {
		running, err := desktopRunning()
		if err != nil {
			return nil, err
		}
		if running {
			return nil, errors.New("pcmanfm-qt would overwrite the restored desktop settings. Run pcmanfm-qt --quit, restore, then log out and back in")
		}
	}
	var targets []string
	for _, name := range folders().Names {
		if _, err := os.Lstat(configPath(name)); !errors.Is(err, fs.ErrNotExist) {
			targets = append(targets, backupDirectory(nil, LXQtSettings{}))
			break
		}
	}
	for _, name := range names {
		targets = append(targets, configPath(name))
	}
	return targets, nil
}

func planned(item string, paths ...string) []sdk.Result {
	result := sdk.Result{Item: item, Status: sdk.StatusPlanned}
	for _, path := range paths {
		fmt.Printf("Would update: %s\n", path)
		result.Changes = append(result.Changes, sdk.Change{Kind: "file", Action: "write", Name: path})
	}
	return []sdk.Result{result}
}

func (p *LXQtPlugin) handleDescribe(_ context.Context, _ *sdk.CommandContext, command string, items []LXQtItem, settings LXQtSettings) (sdk.Description, error) {
	desc := sdk.Description{SchemaVersion: sdk.DescriptionSchemaVersion, Plugin: p.Info().Name, Command: command}
	var paths []string
	switch command {
	case "configure":
		paths = configurePaths()
	case "configure-panel":
		paths = []string{configPath(panelFile)}
	case "configure-openbox":
		paths = []string{configPath(rcFile)}
	case "apply-theme":
		paths = []string{configPath(qtFile)}
	case "set-background":
		paths = []string{configPath(desktopFile)}
	case "backup":
		paths = []string{backupDirectory(items, settings)}
	case "restore":
		var err error
		paths, err = restoreTargets(firstNonEmpty(settings.BackupFile, settings.Path, itemPath(items)))
		if err != nil {
			return sdk.Description{}, err
		}
	default:
		return sdk.Description{}, sdk.ErrDescribeUnsupported
	}
	for _, target := range paths {
		desc.Actions = append(desc.Actions, sdk.PlannedAction{Kind: sdk.ActionFile, Target: target, Scope: sdk.ScopeUser, Detail: "Update LXQt settings"})
	}
	return desc, nil
}

func readText(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file", path)
	}
	data, err := fs.ReadFile(os.DirFS(filepath.Dir(path)), filepath.Base(path))
	return string(data), err
}

func editFile(name string, edit func(string) string) ([]sdk.Change, error) {
	path := configPath(name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	return settingsfile.Edit(path, edit)
}

func (p *LXQtPlugin) handleConfigurePanel(_ context.Context, cc *sdk.CommandContext, _ []LXQtItem, _ LXQtSettings) ([]sdk.Result, error) {
	if err := p.requireLXQt(); err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		return planParts("configure-panel", []part{panel})
	}
	changes, err := panel.apply()
	if err != nil {
		return nil, fmt.Errorf("failed to configure panel: %w", err)
	}
	fmt.Println("Panel configuration complete!")
	if len(changes) > 0 {
		fmt.Println(restart)
	}
	return []sdk.Result{{Item: "configure-panel", Status: settingsfile.Status(changes), Changes: changes}}, nil
}

func xdgDirs(key, fallback string) []string {
	return slices.DeleteFunc(filepath.SplitList(firstNonEmpty(os.Getenv(key), fallback)), func(path string) bool { return !filepath.IsAbs(path) })
}

func installedThemes() []string {
	home := os.Getenv("XDG_DATA_HOME")
	if !filepath.IsAbs(home) {
		home = filepath.Join(os.Getenv("HOME"), ".local", "share")
	}
	dirs := append([]string{home}, xdgDirs("XDG_DATA_DIRS", "/usr/local/share:/usr/share")...)
	var names []string
	for _, dir := range dirs {
		root := filepath.Join(dir, "lxqt", "themes")
		entries, _ := os.ReadDir(root)
		for _, entry := range entries {
			if info, err := os.Stat(filepath.Join(root, entry.Name())); err == nil && info.IsDir() {
				names = append(names, entry.Name())
			}
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

func (p *LXQtPlugin) handleApplyTheme(_ context.Context, cc *sdk.CommandContext, items []LXQtItem, settings LXQtSettings) ([]sdk.Result, error) {
	if err := oneValue(cc, len(items), "theme", "theme", firstNonEmpty(settings.Theme)); err != nil {
		return nil, err
	}
	if err := p.requireLXQt(); err != nil {
		return nil, err
	}
	theme := firstNonEmpty(settings.Theme, itemTheme(items))
	if theme == "" {
		return nil, errors.New("please provide a theme name")
	}
	names := installedThemes()
	if strings.ContainsAny(theme, "/\\\r\n") || strings.Contains(theme, "..") || !slices.Contains(names, theme) {
		return nil, fmt.Errorf("unknown LXQt theme %q. Installed themes: %s", theme, firstNonEmpty(strings.Join(names, ", "), "none"))
	}
	if cc.Options.DryRun {
		return planned(theme, configPath(qtFile)), nil
	}
	changes, err := editFile(qtFile, func(old string) string { return setINIValue(old, "General", "theme", qtString(theme)) })
	if err != nil {
		return nil, fmt.Errorf("failed to apply theme: %w", err)
	}
	fmt.Printf("✓ LXQt theme set to: %s\n", theme)
	return []sdk.Result{{Item: theme, Status: settingsfile.Status(changes), Changes: changes}}, nil
}

func main() {
	sdk.Serve(NewLXQtPlugin())
}
