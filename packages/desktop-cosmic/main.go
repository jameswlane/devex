package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/settingsfile"
)

var version = "dev" // Set by goreleaser

const (
	compPanelList    = "com.system76.CosmicPanel"
	compPanel        = "com.system76.CosmicPanel.Panel"
	compCompositor   = "com.system76.CosmicComp"
	compThemeMode    = "com.system76.CosmicTheme.Mode"
	compBackground   = "com.system76.CosmicBackground"
	compBgDark       = "com.system76.CosmicBackground.Dark"
	compBgLight      = "com.system76.CosmicBackground.Light"
	defaultPanelList = `["Panel", "Dock"]`
)

type cosmicSetting struct {
	key   string
	value string
}

var panelSettings = []cosmicSetting{
	{key: "output", value: "All"},
	{key: "layer", value: "Top"},
	{key: "anchor", value: "Top"},
	{key: "expand_to_edges", value: "true"},
	{key: "size", value: "XS"},
	{key: "margin", value: "0"},
}

var (
	devexCenterApplets    = []string{"com.system76.CosmicAppletTime"}
	devexLeftWingApplets  = []string{"com.system76.CosmicPanelLauncherButton", "com.system76.CosmicPanelWorkspacesButton"}
	devexRightWingApplets = []string{
		"com.system76.CosmicAppletStatusArea",
		"com.system76.CosmicAppletNetwork",
		"com.system76.CosmicAppletBattery",
		"com.system76.CosmicAppletAudio",
	}
)

var compSettings = []cosmicSetting{
	{key: "active_hint", value: "true"},
	{key: "focus_follows_cursor", value: "false"},
	{key: "cursor_follows_focus", value: "false"},
}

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
				Usage:       "Apply DevEx COSMIC panel and compositor settings",
			},
			{
				Name:        "set-background",
				Description: "Set desktop wallpaper",
				Usage:       "Set COSMIC desktop wallpaper from a local file path",
				Flags: map[string]string{
					"wallpaper": "Path to a local wallpaper image file",
				},
			},
			{
				Name:        "configure-panel",
				Description: "Configure COSMIC panel",
				Usage:       "Configure COSMIC top panel layout and applets",
			},
			{
				Name:        "configure-comp",
				Description: "Configure COSMIC compositor",
				Usage:       "Configure COSMIC compositor focus and active hint settings",
			},
			{
				Name:        "apply-theme",
				Description: "Apply COSMIC theme mode",
				Usage:       "Switch COSMIC between light and dark mode (light, dark, cosmic-light, or cosmic-dark)",
				Flags: map[string]string{
					"theme": "Theme mode: light, dark, cosmic-light, or cosmic-dark",
				},
			},
			{
				Name:        "backup",
				Description: "Backup current COSMIC settings",
				Usage:       "Create a tar.gz backup of your COSMIC configuration directory",
				Flags: map[string]string{
					"backup-dir": "Directory where the backup archive is written",
				},
			},
			{
				Name:        "restore",
				Description: "Restore COSMIC settings from backup",
				Usage:       "Restore COSMIC configuration from a backup archive after saving current settings",
				Flags: map[string]string{
					"backup-file": "Path to a cosmic-settings tar.gz archive",
				},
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

func xdgConfigHome() string {
	if dir := os.Getenv("XDG_CONFIG_HOME"); filepath.IsAbs(dir) {
		return filepath.Clean(dir)
	}
	home := os.Getenv("HOME")
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	return filepath.Join(home, ".config")
}

func cosmicConfigDir() string {
	return filepath.Join(xdgConfigHome(), "cosmic")
}

func cosmicDataDirs() []string {
	var dirs []string
	if dataHome := os.Getenv("XDG_DATA_HOME"); filepath.IsAbs(dataHome) {
		dirs = append(dirs, filepath.Clean(dataHome))
	} else if home := os.Getenv("HOME"); home != "" {
		dirs = append(dirs, filepath.Join(home, ".local", "share"))
	}
	raw := os.Getenv("XDG_DATA_DIRS")
	if raw == "" {
		raw = "/usr/local/share:/usr/share"
	}
	for _, entry := range filepath.SplitList(raw) {
		if filepath.IsAbs(entry) {
			dirs = append(dirs, filepath.Clean(entry))
		}
	}
	return dirs
}

type effectiveCosmicKey struct {
	path     string
	content  string
	fromUser bool
	found    bool
}

func readRegularFile(path string) (string, bool, error) {
	if _, err := os.Lstat(path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("cannot inspect %s: %w", path, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", false, fmt.Errorf("cannot read %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return "", false, fmt.Errorf("%s is not a regular file", path)
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", false, fmt.Errorf("cannot read %s: %w", path, err)
	}
	root, err := os.OpenRoot(filepath.Dir(resolved))
	if err != nil {
		return "", false, fmt.Errorf("cannot read %s: %w", path, err)
	}
	defer func() { _ = root.Close() }()
	base := filepath.Base(resolved)
	rinfo, err := root.Stat(base)
	if err != nil {
		return "", false, fmt.Errorf("cannot read %s: %w", path, err)
	}
	if !rinfo.Mode().IsRegular() {
		return "", false, fmt.Errorf("%s is not a regular file", path)
	}
	data, err := root.ReadFile(base)
	if err != nil {
		return "", false, fmt.Errorf("cannot read %s: %w", path, err)
	}
	return string(data), true, nil
}

func packagedComponentDir(component string) (string, bool, error) {
	for _, dir := range cosmicDataDirs() {
		candidate := filepath.Join(dir, "cosmic", component, "v1")
		if _, err := os.Lstat(candidate); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return "", false, fmt.Errorf("cannot inspect %s: %w", candidate, err)
		}
		info, err := os.Stat(candidate)
		if err != nil {
			return "", false, fmt.Errorf("cannot inspect %s: %w", candidate, err)
		}
		if info.IsDir() {
			return candidate, true, nil
		}
		return "", false, fmt.Errorf("%s is not a directory", candidate)
	}
	return "", false, nil
}

func readEffectiveCosmicKey(configDir, component, key string) (effectiveCosmicKey, error) {
	userPath := filepath.Join(configDir, component, "v1", key)
	content, exists, err := readRegularFile(userPath)
	if err != nil {
		return effectiveCosmicKey{}, err
	}
	if exists {
		return effectiveCosmicKey{path: userPath, content: content, fromUser: true, found: true}, nil
	}
	sysDir, ok, err := packagedComponentDir(component)
	if err != nil || !ok {
		return effectiveCosmicKey{}, err
	}
	sysPath := filepath.Join(sysDir, key)
	content, exists, err = readRegularFile(sysPath)
	if err != nil || !exists {
		return effectiveCosmicKey{}, err
	}
	return effectiveCosmicKey{path: sysPath, content: content, fromUser: false, found: true}, nil
}

func cosmicFolders() settingsfile.Folders {
	return settingsfile.Folders{
		ConfigDir: xdgConfigHome(),
		Desktop:   "cosmic",
		Names:     []string{"cosmic"},
	}
}

func missingApplets(want []string, present map[string]bool) []string {
	var missing []string
	for _, id := range want {
		if !present[id] {
			missing = append(missing, id)
		}
	}
	return missing
}

func addPresentApplets(present map[string]bool, items []ronStringItem) {
	for _, item := range items {
		present[item.value] = true
	}
}

func planPanelEntries(configDir string) (string, bool, error) {
	key, err := readEffectiveCosmicKey(configDir, compPanelList, "entries")
	if err != nil {
		return "", false, err
	}
	if !key.found {
		return defaultPanelList + "\n", true, nil
	}
	edited, ok := ensureRONStringItem(key.content, "Panel")
	if !ok {
		return "", false, fmt.Errorf("cannot parse COSMIC panel list in %s", key.path)
	}
	if edited == key.content {
		return "", false, nil
	}
	return edited, true, nil
}

// buildAppletUpdates adds the applets that no slot has yet. A slot without a file
// is empty in COSMIC, so it needs one only when an applet goes there.
func buildAppletUpdates(center, left, right []ronStringItem, present map[string]bool) []cosmicSetting {
	var updates []cosmicSetting
	if missingCenter := missingApplets(devexCenterApplets, present); len(missingCenter) > 0 {
		merged := append(rawRONItems(center), quoteRONStrings(missingCenter)...)
		updates = append(updates, cosmicSetting{
			key:   "plugins_center",
			value: "Some(" + formatRONRawList(merged) + ")",
		})
	}

	missingLeft := missingApplets(devexLeftWingApplets, present)
	missingRight := missingApplets(devexRightWingApplets, present)
	if len(missingLeft) == 0 && len(missingRight) == 0 {
		return updates
	}
	mergedLeft := append(quoteRONStrings(missingLeft), rawRONItems(left)...)
	mergedRight := append(rawRONItems(right), quoteRONStrings(missingRight)...)
	return append(updates, cosmicSetting{
		key:   "plugins_wings",
		value: fmt.Sprintf("Some((%s, %s))", formatRONRawList(mergedLeft), formatRONRawList(mergedRight)),
	})
}

func planPanelAppletSettings(configDir string) ([]cosmicSetting, error) {
	centerKey, err := readEffectiveCosmicKey(configDir, compPanel, "plugins_center")
	if err != nil {
		return nil, err
	}
	wingsKey, err := readEffectiveCosmicKey(configDir, compPanel, "plugins_wings")
	if err != nil {
		return nil, err
	}

	var center, left, right []ronStringItem
	if centerKey.found {
		var ok bool
		center, ok = parseRONOptionList(centerKey.content)
		if !ok {
			return nil, fmt.Errorf("cannot parse COSMIC panel applet list in %s", centerKey.path)
		}
	}
	if wingsKey.found {
		var ok bool
		left, right, ok = parseRONOptionWings(wingsKey.content)
		if !ok {
			return nil, fmt.Errorf("cannot parse COSMIC panel applet list in %s", wingsKey.path)
		}
	}

	present := make(map[string]bool, len(center)+len(left)+len(right))
	addPresentApplets(present, center)
	addPresentApplets(present, left)
	addPresentApplets(present, right)
	return buildAppletUpdates(center, left, right, present), nil
}

func panelFilePaths(configDir string) ([]string, error) {
	_, writeEntries, err := planPanelEntries(configDir)
	if err != nil {
		return nil, err
	}
	appletUpdates, err := planPanelAppletSettings(configDir)
	if err != nil {
		return nil, err
	}
	paths := make([]string, 0, 1+len(panelSettings)+len(appletUpdates))
	if writeEntries {
		paths = append(paths, filepath.Join(configDir, compPanelList, "v1", "entries"))
	}
	panelDir := filepath.Join(configDir, compPanel, "v1")
	for _, s := range panelSettings {
		paths = append(paths, filepath.Join(panelDir, s.key))
	}
	for _, s := range appletUpdates {
		paths = append(paths, filepath.Join(panelDir, s.key))
	}
	return paths, nil
}

func compFilePaths(configDir string) []string {
	compDir := filepath.Join(configDir, compCompositor, "v1")
	paths := make([]string, 0, len(compSettings))
	for _, s := range compSettings {
		paths = append(paths, filepath.Join(compDir, s.key))
	}
	return paths
}

func themeFilePaths(configDir string) []string {
	modeDir := filepath.Join(configDir, compThemeMode, "v1")
	return []string{
		filepath.Join(modeDir, "auto_switch"),
		filepath.Join(modeDir, "is_dark"),
	}
}

type bgTarget struct {
	component string
	dir       string
	packaged  string // The system's "all" entry when the user has none.
	clearList bool
}

func backgroundTargetDirs(configDir string) ([]bgTarget, error) {
	targets := []bgTarget{{
		component: compBackground,
		dir:       filepath.Join(configDir, compBackground, "v1"),
	}}
	for _, comp := range []string{compBgDark, compBgLight} {
		compPath := filepath.Join(configDir, comp)
		if _, err := os.Lstat(compPath); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return nil, fmt.Errorf("cannot inspect %s: %w", compPath, err)
		}
		info, err := os.Stat(compPath)
		if err != nil {
			return nil, fmt.Errorf("cannot inspect %s: %w", compPath, err)
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("%s is not a directory", compPath)
		}
		targets = append(targets, bgTarget{
			component: comp,
			dir:       filepath.Join(compPath, "v1"),
		})
	}
	return targets, nil
}

func needsClearBackgrounds(configDir, component string) (bool, error) {
	key, err := readEffectiveCosmicKey(configDir, component, "backgrounds")
	if err != nil {
		return false, err
	}
	if !key.found {
		return false, nil
	}
	items, ok := parseRONStringList(key.content)
	return !ok || len(items) > 0, nil
}

// packagedBackgroundAll returns the packaged entry a new user file starts from.
// It fails if the user's own entry has an invalid or missing required cosmic-bg
// field, or valid RON that DevEx can't edit.
func packagedBackgroundAll(configDir, component string) (string, error) {
	key, err := readEffectiveCosmicKey(configDir, component, "all")
	if err != nil {
		return "", err
	}
	if hasUnsupportedRON(key.content) {
		if !key.fromUser {
			return "", nil
		}
		return "", fmt.Errorf("%s has a comment in a comment, or a raw string with more than two hashes, which DevEx cannot edit", key.path)
	}
	field, reason, bad := invalidBackgroundEntryField(key.content)
	switch {
	case key.fromUser && bad:
		return "", fmt.Errorf("%s %s field in %s: cosmic-bg cannot read this entry", reason, field, key.path)
	case key.fromUser || bad:
		return "", nil
	}
	return key.content, nil
}

func planBackgroundTargets(configDir string) ([]bgTarget, error) {
	targets, err := backgroundTargetDirs(configDir)
	if err != nil {
		return nil, err
	}
	for i := range targets {
		targets[i].packaged, err = packagedBackgroundAll(configDir, targets[i].component)
		if err != nil {
			return nil, err
		}
		clearList, err := needsClearBackgrounds(configDir, targets[i].component)
		if err != nil {
			return nil, err
		}
		targets[i].clearList = clearList
	}
	return targets, nil
}

func backgroundTargetPaths(targets []bgTarget) []string {
	var paths []string
	for _, target := range targets {
		paths = append(paths, filepath.Join(target.dir, "all"))
		if target.clearList {
			paths = append(paths, filepath.Join(target.dir, "backgrounds"))
		}
		paths = append(paths, filepath.Join(target.dir, "same-on-all"))
	}
	return paths
}

func backgroundFilePaths(configDir string) ([]string, error) {
	targets, err := planBackgroundTargets(configDir)
	if err != nil {
		return nil, err
	}
	return backgroundTargetPaths(targets), nil
}

func appendPlannedFiles(desc *sdk.Description, paths []string, detail string) {
	for _, p := range paths {
		desc.Actions = append(desc.Actions, sdk.PlannedAction{
			Kind:   sdk.ActionFile,
			Target: p,
			Scope:  sdk.ScopeUser,
			Detail: detail,
		})
	}
}

func printPlannedFiles(paths []string) {
	for _, p := range paths {
		fmt.Printf("Would write %s\n", p)
	}
}

func finishChanges(item string, changes []sdk.Change, err error) ([]sdk.Result, error) {
	if err != nil {
		return []sdk.Result{{
			Item:    item,
			Status:  sdk.StatusFailed,
			Error:   err.Error(),
			Changes: changes,
		}}, nil
	}
	return []sdk.Result{{
		Item:    item,
		Status:  settingsfile.Status(changes),
		Changes: changes,
	}}, nil
}

func readFileHeader(path string, maxBytes int) ([]byte, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(filepath.Dir(resolved))
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	file, err := root.Open(filepath.Base(resolved))
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	buf := make([]byte, maxBytes)
	n, err := io.ReadFull(file, buf)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, err
	}
	return buf[:n], nil
}

func isAVIFHeader(b []byte) bool {
	if len(b) < 12 || string(b[4:8]) != "ftyp" {
		return false
	}
	boxSize := binary.BigEndian.Uint32(b[0:4])
	limit := len(b)
	if boxSize > 0 {
		if boxSize < 12 {
			return false
		}
		if int(boxSize) < limit {
			limit = int(boxSize)
		}
	}
	for off := 8; off+4 <= limit; off += 4 {
		if off == 12 {
			continue
		}
		brand := string(b[off : off+4])
		if brand == "avif" || brand == "avis" {
			return true
		}
	}
	return false
}

func isSupportedWallpaperImage(b []byte) bool {
	return bytes.HasPrefix(b, []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}) ||
		bytes.HasPrefix(b, []byte{0xff, 0xd8, 0xff}) ||
		(len(b) >= 12 && string(b[:4]) == "RIFF" && string(b[8:12]) == "WEBP") ||
		bytes.HasPrefix(b, []byte{0xff, 0x0a}) ||
		bytes.HasPrefix(b, []byte{0x00, 0x00, 0x00, 0x0c, 'J', 'X', 'L', ' ', '\r', '\n', 0x87, '\n'}) ||
		bytes.HasPrefix(b, []byte("#?RADIANCE")) ||
		bytes.HasPrefix(b, []byte("#?RGBE")) ||
		isAVIFHeader(b)
}

func isInPackagedBackgroundsDir(realDir string) bool {
	raw := os.Getenv("XDG_DATA_DIRS")
	if raw == "" {
		raw = "/usr/local/share:/usr/share"
	}
	for _, entry := range filepath.SplitList(raw) {
		if !filepath.IsAbs(entry) {
			continue
		}
		bgRoot := filepath.Join(filepath.Clean(entry), "backgrounds")
		if resolved, err := filepath.EvalSymlinks(bgRoot); err == nil {
			bgRoot = resolved
		}
		rel, err := filepath.Rel(bgRoot, realDir)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func appendUnvisitedDir(subdirs []string, child string, visited map[string]bool) []string {
	if realDir, err := filepath.EvalSymlinks(child); err == nil && !visited[realDir] {
		visited[realDir] = true
		return append(subdirs, child)
	}
	return subdirs
}

func checkDirForWallpaper(dir string, recursive bool, visited map[string]bool) (bool, []string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false, nil, err
	}
	var subdirs []string
	for _, entry := range entries {
		child := filepath.Join(dir, entry.Name())
		info, err := os.Stat(child)
		if err != nil {
			continue
		}
		if recursive && info.IsDir() {
			subdirs = appendUnvisitedDir(subdirs, child, visited)
			continue
		}
		if !info.Mode().IsRegular() {
			continue
		}
		hdr, err := readFileHeader(child, 64)
		if err == nil && isSupportedWallpaperImage(hdr) {
			return true, nil, nil
		}
	}
	return false, subdirs, nil
}

func validateWallpaperDir(path string) error {
	rootReal, err := filepath.EvalSymlinks(path)
	if err != nil {
		return fmt.Errorf("cannot read wallpaper directory %s: %w", path, err)
	}
	recursive := isInPackagedBackgroundsDir(rootReal)
	visited := map[string]bool{rootReal: true}
	queue := []string{path}
	for len(queue) > 0 {
		dir := queue[0]
		queue = queue[1:]
		found, subdirs, err := checkDirForWallpaper(dir, recursive, visited)
		if err != nil {
			if dir == path {
				return fmt.Errorf("cannot read wallpaper directory %s: %w", path, err)
			}
			continue
		}
		if found {
			return nil
		}
		queue = append(queue, subdirs...)
	}
	if !recursive {
		return fmt.Errorf("wallpaper directory %s contains no supported COSMIC images directly in it (PNG, JPEG, WebP, JXL, AVIF, or HDR); choose a folder that has images directly in it", path)
	}
	return fmt.Errorf("wallpaper directory %s contains no supported COSMIC images (PNG, JPEG, WebP, JXL, AVIF, or HDR)", path)
}

func validateWallpaperPath(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("wallpaper file not found: %s", path)
	}
	if info.IsDir() {
		return validateWallpaperDir(path)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("wallpaper path is not a regular file or directory: %s", path)
	}
	header, err := readFileHeader(path, 64)
	if err != nil {
		return fmt.Errorf("cannot read wallpaper file %s: %w", path, err)
	}
	if !isSupportedWallpaperImage(header) {
		return fmt.Errorf("wallpaper file %s is not a supported COSMIC image (PNG, JPEG, WebP, JXL, AVIF, or HDR)", path)
	}
	return nil
}

func (p *CosmicPlugin) handleDescribe(_ context.Context, _ *sdk.CommandContext, targetCommand string, _ []CosmicItem, _ CosmicSettings) (sdk.Description, error) {
	desc := sdk.Description{
		SchemaVersion: sdk.DescriptionSchemaVersion,
		Plugin:        p.Info().Name,
		Command:       targetCommand,
		Actions:       []sdk.PlannedAction{},
	}
	configDir := cosmicConfigDir()
	switch targetCommand {
	case "configure":
		panelPaths, err := panelFilePaths(configDir)
		if err != nil {
			return sdk.Description{}, err
		}
		appendPlannedFiles(&desc, panelPaths, "Write COSMIC panel setting")
		appendPlannedFiles(&desc, compFilePaths(configDir), "Write COSMIC compositor setting")
		return desc, nil
	case "configure-panel":
		panelPaths, err := panelFilePaths(configDir)
		if err != nil {
			return sdk.Description{}, err
		}
		appendPlannedFiles(&desc, panelPaths, "Write COSMIC panel setting")
		return desc, nil
	case "configure-comp":
		appendPlannedFiles(&desc, compFilePaths(configDir), "Write COSMIC compositor setting")
		return desc, nil
	case "set-background":
		bgPaths, err := backgroundFilePaths(configDir)
		if err != nil {
			return sdk.Description{}, err
		}
		appendPlannedFiles(&desc, bgPaths, "Write COSMIC background setting")
		return desc, nil
	case "apply-theme":
		appendPlannedFiles(&desc, themeFilePaths(configDir), "Write COSMIC theme mode setting")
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

func requireProgram(name string) error {
	if !sdk.CommandExists(name) {
		return fmt.Errorf("%s is not installed", name)
	}
	return nil
}

// isCosmicAvailable checks if COSMIC is available.
func isCosmicAvailable() bool {
	if !sdk.CommandExists("cosmic-settings") &&
		!sdk.CommandExists("cosmic-panel") &&
		!sdk.CommandExists("cosmic-comp") &&
		!sdk.CommandExists("cosmic-bg") {
		return false
	}
	desktop := os.Getenv("XDG_CURRENT_DESKTOP")
	sessionType := os.Getenv("XDG_SESSION_DESKTOP")
	compositor := os.Getenv("XDG_SESSION_TYPE")

	return strings.Contains(strings.ToLower(desktop), "cosmic") ||
		strings.Contains(strings.ToLower(sessionType), "cosmic") ||
		(compositor == "wayland" && sdk.CommandExists("cosmic-comp"))
}

func writeCosmicSetting(dir, key, value string) ([]sdk.Change, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, err
	}
	return settingsfile.Edit(filepath.Join(dir, key), func(old string) string {
		if strings.TrimSpace(old) == value {
			return old
		}
		return value + "\n"
	})
}

func writeCosmicSettings(dir string, list []cosmicSetting) ([]sdk.Change, error) {
	var changes []sdk.Change
	for _, s := range list {
		c, err := writeCosmicSetting(dir, s.key, s.value)
		changes = append(changes, c...)
		if err != nil {
			return changes, err
		}
	}
	return changes, nil
}

func (p *CosmicPlugin) handleConfigure(_ context.Context, cc *sdk.CommandContext, _ []CosmicItem, _ CosmicSettings) ([]sdk.Result, error) {
	if err := p.requireCosmic(); err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		var batch settingsBatch
		_ = batch.record("panel", requireProgram("cosmic-panel"))
		_ = batch.record("compositor", requireProgram("cosmic-comp"))
		if err := batch.err("cosmic configuration"); err != nil {
			return nil, err
		}
		configDir := cosmicConfigDir()
		panelPaths, err := panelFilePaths(configDir)
		if err != nil {
			return nil, err
		}
		printPlannedFiles(panelPaths)
		printPlannedFiles(compFilePaths(configDir))
		return []sdk.Result{{Item: "configure", Status: sdk.StatusPlanned}}, nil
	}
	fmt.Println("Configuring COSMIC desktop environment...")

	var batch settingsBatch
	var changes []sdk.Change

	panelChanges, err := p.configureCosmicPanel()
	changes = append(changes, panelChanges...)
	if batch.record("panel", err) != nil {
		fmt.Printf("Warning: Failed to configure panel: %v\n", err)
	} else {
		fmt.Println("✓ Configured COSMIC panel")
	}

	compChanges, err := p.configureCosmicCompositor()
	changes = append(changes, compChanges...)
	if batch.record("compositor", err) != nil {
		fmt.Printf("Warning: Failed to configure compositor: %v\n", err)
	} else {
		fmt.Println("✓ Configured COSMIC compositor")
	}

	if err := batch.err("cosmic configuration"); err != nil {
		return finishChanges("configure", changes, err)
	}

	fmt.Println("COSMIC configuration complete!")
	return finishChanges("configure", changes, nil)
}

// configureCosmicPanel writes the COSMIC panel entry and settings files.
func (p *CosmicPlugin) configureCosmicPanel() ([]sdk.Change, error) {
	if err := requireProgram("cosmic-panel"); err != nil {
		return nil, err
	}
	configDir := cosmicConfigDir()
	entriesVal, writeEntries, err := planPanelEntries(configDir)
	if err != nil {
		return nil, err
	}
	appletUpdates, err := planPanelAppletSettings(configDir)
	if err != nil {
		return nil, err
	}

	var changes []sdk.Change
	if writeEntries {
		entriesDir := filepath.Join(configDir, compPanelList, "v1")
		if err := os.MkdirAll(entriesDir, 0o750); err != nil {
			return nil, err
		}
		entryChanges, err := settingsfile.Edit(filepath.Join(entriesDir, "entries"), func(string) string {
			return entriesVal
		})
		changes = append(changes, entryChanges...)
		if err != nil {
			return changes, err
		}
	}

	panelDir := filepath.Join(configDir, compPanel, "v1")
	allSettings := append(append([]cosmicSetting{}, panelSettings...), appletUpdates...)
	settingChanges, err := writeCosmicSettings(panelDir, allSettings)
	changes = append(changes, settingChanges...)
	return changes, err
}

// configureCosmicCompositor writes the COSMIC compositor settings files.
func (p *CosmicPlugin) configureCosmicCompositor() ([]sdk.Change, error) {
	if err := requireProgram("cosmic-comp"); err != nil {
		return nil, err
	}
	compDir := filepath.Join(cosmicConfigDir(), compCompositor, "v1")
	return writeCosmicSettings(compDir, compSettings)
}

func defaultBackgroundEntry(sourceVal string) string {
	return fmt.Sprintf(`(
    output: "all",
    source: %s,
    filter_by_theme: false,
    rotation_frequency: 3600,
    filter_method: Lanczos,
    scaling_mode: Zoom,
    sampling_method: Alphanumeric,
)
`, sourceVal)
}

func writeBackgroundDir(target bgTarget, sourceVal string) ([]sdk.Change, error) {
	if err := os.MkdirAll(target.dir, 0o750); err != nil {
		return nil, err
	}
	var changes []sdk.Change
	var unknown []string
	allPath := filepath.Join(target.dir, "all")
	allChanges, err := settingsfile.Edit(allPath, func(old string) string {
		if old == "" {
			old = target.packaged
		}
		edited, extra, ok := setBackgroundSource(old, sourceVal)
		if !ok {
			return defaultBackgroundEntry(sourceVal)
		}
		unknown = extra
		return edited
	})
	changes = append(changes, allChanges...)
	if err != nil {
		return changes, err
	}
	if len(unknown) > 0 {
		fmt.Printf("Warning: kept %s in %s. COSMIC 1.12 and earlier ignore an entry with a field they don't know; if the wallpaper doesn't change, remove it.\n", strings.Join(unknown, ", "), allPath)
	}

	if target.clearList {
		listChanges, err := settingsfile.Edit(filepath.Join(target.dir, "backgrounds"), func(old string) string {
			if strings.TrimSpace(old) == "[]" {
				return old
			}
			return "[]\n"
		})
		changes = append(changes, listChanges...)
		if err != nil {
			return changes, err
		}
	}

	sameChanges, err := writeCosmicSetting(target.dir, "same-on-all", "true")
	changes = append(changes, sameChanges...)
	return changes, err
}

func (p *CosmicPlugin) handleSetBackground(_ context.Context, cc *sdk.CommandContext, items []CosmicItem, settings CosmicSettings) ([]sdk.Result, error) {
	if err := oneValue(cc, len(items), "image", "wallpaper", firstNonEmpty(settings.Wallpaper, settings.Path)); err != nil {
		return nil, err
	}
	if err := p.requireCosmic(); err != nil {
		return nil, err
	}
	if err := requireProgram("cosmic-bg"); err != nil {
		return nil, err
	}
	wallpaperPath := firstNonEmpty(settings.Wallpaper, settings.Path, itemPath(items))
	if wallpaperPath == "" {
		return nil, fmt.Errorf("please provide a path to the wallpaper image")
	}
	if err := validateWallpaperPath(wallpaperPath); err != nil {
		return nil, err
	}
	configDir := cosmicConfigDir()
	targets, err := planBackgroundTargets(configDir)
	if err != nil {
		return nil, fmt.Errorf("failed to set wallpaper: %w", err)
	}
	if cc.Options.DryRun {
		printPlannedFiles(backgroundTargetPaths(targets))
		return []sdk.Result{{Item: wallpaperPath, Status: sdk.StatusPlanned}}, nil
	}

	absPath, err := filepath.Abs(wallpaperPath)
	if err != nil {
		return nil, fmt.Errorf("failed to get absolute path: %w", err)
	}

	sourceVal := `Path("` + escapeRONString(absPath) + `")`
	var changes []sdk.Change
	for _, target := range targets {
		c, err := writeBackgroundDir(target, sourceVal)
		changes = append(changes, c...)
		if err != nil {
			return finishChanges(wallpaperPath, changes, fmt.Errorf("failed to set wallpaper: %w", err))
		}
	}

	fmt.Printf("✓ Wallpaper set to: %s\n", wallpaperPath)
	return finishChanges(wallpaperPath, changes, nil)
}

func (p *CosmicPlugin) handleConfigurePanel(_ context.Context, cc *sdk.CommandContext, _ []CosmicItem, _ CosmicSettings) ([]sdk.Result, error) {
	if err := p.requireCosmic(); err != nil {
		return nil, err
	}
	if err := requireProgram("cosmic-panel"); err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		panelPaths, err := panelFilePaths(cosmicConfigDir())
		if err != nil {
			return nil, fmt.Errorf("failed to configure panel: %w", err)
		}
		printPlannedFiles(panelPaths)
		return []sdk.Result{{Item: "configure-panel", Status: sdk.StatusPlanned}}, nil
	}
	fmt.Println("Configuring COSMIC panel...")

	changes, err := p.configureCosmicPanel()
	if err != nil {
		return finishChanges("configure-panel", changes, fmt.Errorf("failed to configure panel: %w", err))
	}

	fmt.Println("Panel configuration complete!")
	return finishChanges("configure-panel", changes, nil)
}

func (p *CosmicPlugin) handleConfigureComp(_ context.Context, cc *sdk.CommandContext, _ []CosmicItem, _ CosmicSettings) ([]sdk.Result, error) {
	if err := p.requireCosmic(); err != nil {
		return nil, err
	}
	if err := requireProgram("cosmic-comp"); err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		printPlannedFiles(compFilePaths(cosmicConfigDir()))
		return []sdk.Result{{Item: "configure-comp", Status: sdk.StatusPlanned}}, nil
	}
	fmt.Println("Configuring COSMIC compositor...")

	changes, err := p.configureCosmicCompositor()
	if err != nil {
		return finishChanges("configure-comp", changes, fmt.Errorf("failed to configure compositor: %w", err))
	}

	fmt.Println("Compositor configuration complete!")
	return finishChanges("configure-comp", changes, nil)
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
	var isDarkValue string
	switch strings.ToLower(strings.TrimSpace(rawTheme)) {
	case "dark", "cosmic-dark":
		isDarkValue = "true"
	case "light", "cosmic-light":
		isDarkValue = "false"
	default:
		return nil, fmt.Errorf("unsupported theme %q; use light, dark, cosmic-light, or cosmic-dark", rawTheme)
	}
	configDir := cosmicConfigDir()
	if cc.Options.DryRun {
		printPlannedFiles(themeFilePaths(configDir))
		return []sdk.Result{{Item: rawTheme, Status: sdk.StatusPlanned}}, nil
	}
	fmt.Printf("Applying theme: %s\n", rawTheme)

	modeDir := filepath.Join(configDir, compThemeMode, "v1")
	changes, err := writeCosmicSettings(modeDir, []cosmicSetting{
		{key: "auto_switch", value: "false"},
		{key: "is_dark", value: isDarkValue},
	})
	if err != nil {
		return finishChanges(rawTheme, changes, fmt.Errorf("failed to apply theme: %w", err))
	}

	fmt.Printf("✓ Theme '%s' applied successfully!\n", rawTheme)
	return finishChanges(rawTheme, changes, nil)
}

func (p *CosmicPlugin) handleBackup(_ context.Context, cc *sdk.CommandContext, items []CosmicItem, settings CosmicSettings) ([]sdk.Result, error) {
	if err := oneDirectory(cc, len(items), firstNonEmpty(settings.BackupDir, settings.Path)); err != nil {
		return nil, err
	}
	if err := p.requireCosmic(); err != nil {
		return nil, err
	}
	backupDir := firstNonEmpty(settings.BackupDir, settings.Path, itemPath(items))
	displayDir := backupDir
	if displayDir == "" {
		displayDir = filepath.Join(sdk.PathsForHome("").Backups(), "cosmic")
	}
	if cc.Options.DryRun {
		fmt.Printf("Would back up %s into %s\n", cosmicConfigDir(), displayDir)
		return cc.ItemResults("backup", sdk.Result{Status: sdk.StatusPlanned}), nil
	}

	backupFile, err := cosmicFolders().Backup(backupDir)
	if err != nil {
		return nil, fmt.Errorf("failed to create backup: %w", err)
	}

	fmt.Printf("✓ Backup created successfully: %s\n", backupFile)
	return cc.ItemResults("backup", sdk.Result{
		Status:  sdk.StatusInstalled,
		Changes: []sdk.Change{{Kind: "file", Action: "create", Name: backupFile}},
	}), nil
}

const errRestoreNeedsConfirmation = "restore requires typed confirmation; run it in an interactive terminal without --non-interactive"

func checkBackupFile(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("backup file not found: %s", path)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("backup path is not a regular file: %s", path)
	}
	if _, err := readFileHeader(path, 1); err != nil {
		return fmt.Errorf("cannot read backup file %s: %w", path, err)
	}
	return nil
}

func confirmRestore(ctx context.Context, backupFile string) (bool, error) {
	if sdk.IsUnattended(ctx) {
		return false, errors.New(errRestoreNeedsConfirmation)
	}
	fmt.Printf("Restoring from backup: %s\n", backupFile)
	fmt.Println("WARNING: This will overwrite your current COSMIC settings!")
	fmt.Print("Continue? [y/N]: ")

	response, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil {
		if errors.Is(err, io.EOF) && response == "" {
			return false, errors.New(errRestoreNeedsConfirmation)
		}
		if !errors.Is(err, io.EOF) {
			return false, fmt.Errorf("failed to read user input: %w", err)
		}
	}
	return strings.ToLower(strings.TrimSpace(response)) == "y", nil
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
	if err := checkBackupFile(backupFile); err != nil {
		return nil, err
	}
	folders := cosmicFolders()
	if _, err := folders.RestoreNames(backupFile); err != nil {
		return nil, fmt.Errorf("failed to restore settings: invalid settings backup: %w", err)
	}
	if cc.Options.DryRun {
		fmt.Printf("Would restore %s into %s\n", backupFile, cosmicConfigDir())
		return []sdk.Result{{Item: backupFile, Status: sdk.StatusPlanned}}, nil
	}
	confirmed, err := confirmRestore(ctx, backupFile)
	if err != nil {
		return nil, err
	}
	if !confirmed {
		fmt.Println("Restore cancelled.")
		return []sdk.Result{{Item: backupFile, Status: sdk.StatusSkipped}}, nil
	}

	changes, err := folders.Restore(backupFile)
	if err != nil {
		return nil, fmt.Errorf("failed to restore settings: %w", err)
	}

	fmt.Println("✓ Settings restored successfully!")
	fmt.Println("Log out and back in for all restored settings and future live changes to take effect.")
	return []sdk.Result{{
		Item:    backupFile,
		Status:  sdk.StatusInstalled,
		Changes: changes,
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
