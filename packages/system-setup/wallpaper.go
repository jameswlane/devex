package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/settingsfile"
)

// wallpaperScript reads and sets the wallpaper with NSWorkspace, Apple's public
// interface for it. macOS itself then stores the choice, and asks for no
// permission. The argument is a wallpaperRequest, and the output a
// wallpaperState. An image can't be checked by setting it: macOS accepts any file.
const wallpaperScript = `ObjC.import('AppKit');
const workspace = $.NSWorkspace.sharedWorkspace;
const scalingKey = $.NSWorkspaceDesktopImageScalingKey;
const clipKey = $.NSWorkspaceDesktopImageAllowClippingKey;
function screens() {
  const all = $.NSScreen.screens;
  return Array.from({ length: all.count }, (_, i) => all.objectAtIndex(i));
}
function displayOf(screen) {
  return Number(ObjC.unwrap(screen.deviceDescription.objectForKey('NSScreenNumber')));
}
function optionsOf(screen) {
  const options = workspace.desktopImageOptionsForScreen(screen);
  return options.isNil() ? $.NSMutableDictionary.alloc.init : options.mutableCopy;
}
function read(screen) {
  const url = workspace.desktopImageURLForScreen(screen);
  const options = optionsOf(screen);
  const scaling = options.objectForKey(scalingKey);
  const clip = options.objectForKey(clipKey);
  return {
    display: displayOf(screen),
    name: ObjC.unwrap(screen.localizedName),
    image: url.isNil() ? '' : ObjC.unwrap(url.path),
    scaling: scaling.isNil() ? 3 : Number(ObjC.unwrap(scaling)),
    clip: clip.isNil() ? true : Boolean(ObjC.unwrap(clip)),
  };
}
function set(change) {
  const screen = screens().find((each) => displayOf(each) === change.display);
  if (!screen) return false;
  const options = optionsOf(screen);
  options.setObjectForKey($.NSNumber.numberWithInt(change.scaling), scalingKey);
  options.setObjectForKey($.NSNumber.numberWithBool(change.clip), clipKey);
  return Boolean(workspace.setDesktopImageURLForScreenOptionsError($.NSURL.fileURLWithPath(change.image), screen, options, null));
}
function run(argv) {
  const request = JSON.parse(argv[0]);
  let unreadable = false;
  if (request.check) {
    const image = $.NSImage.alloc.initWithContentsOfFile(request.check);
    unreadable = image.isNil() || !image.isValid;
  }
  const refused = (request.set || []).filter((change) => !set(change)).map((change) => change.name);
  return JSON.stringify({ unreadable, refused, displays: screens().map(read) });
}
`

var wallpaperCommand = sdk.PluginCommand{
	Name:        "wallpaper",
	Description: "Set the macOS wallpaper and screen saver",
	Usage:       "wallpaper [--apply] [--dry-run] [--config FILE] [--restore RECORD]",
	Flags: map[string]string{
		"apply":   "Apply the wallpaper: section of system/macos/config.yaml",
		"dry-run": "Show the planned changes without making them",
		"config":  "Read the wallpaper: section from this YAML file",
		"restore": "Put back the settings recorded in this file",
	},
}

type wallpaperRequest struct {
	Check string           `json:"check,omitempty"` // a file that has to be an image
	Set   []desktopPicture `json:"set,omitempty"`
}

type wallpaperState struct {
	Unreadable bool             `json:"unreadable"`
	Refused    []string         `json:"refused"`
	Displays   []desktopPicture `json:"displays"`
}

// WallpaperConfig is the `wallpaper:` section of system/macos/config.yaml.
// Without Scaling, each display keeps the scaling it has.
type WallpaperConfig struct {
	Image       string `yaml:"image"`
	Scaling     string `yaml:"scaling"`
	ScreenSaver string `yaml:"screensaver"`
}

// desktopPicture is the picture of one display. Scaling is an NSImageScaling.
type desktopPicture struct {
	Display uint32 `json:"display"`
	Name    string `json:"name"`
	Image   string `json:"image"`
	Scaling int    `json:"scaling"`
	Clip    bool   `json:"clip"`
}

type wallpaperScaling struct {
	name    string
	scaling int
	clip    bool
}

var wallpaperScalings = []wallpaperScaling{
	{"fill", 3, true},
	{"fit", 3, false},
	{"stretch", 1, true},
	{"center", 2, true},
}

// scalingName also names the pairs that System Settings doesn't write: clipping
// only matters when the image keeps its shape and fills the screen.
func (d desktopPicture) scalingName() string {
	for _, known := range wallpaperScalings {
		if d.Scaling == known.scaling && (d.Clip == known.clip || d.Scaling != 3) {
			return known.name
		}
	}
	return fmt.Sprintf("scaling %d", d.Scaling)
}

func (d desktopPicture) String() string {
	if d.Image == "" {
		return "(no picture reported)"
	}
	return fmt.Sprintf("%s (%s)", d.Image, d.scalingName())
}

// wallpaperRecord holds what one apply replaced.
type wallpaperRecord struct {
	Version     int              `json:"version"`
	Displays    []desktopPicture `json:"displays,omitempty"`
	ScreenSaver string           `json:"screensaver,omitempty"`
}

// wallpaperPlan lists the displays to change, as they are and as wanted.
type wallpaperPlan struct {
	source   string
	current  []desktopPicture
	before   []desktopPicture
	after    []desktopPicture
	saver    screenSaverChange
	warnings []string
}

func (plan wallpaperPlan) changed() bool { return len(plan.after) > 0 || plan.saver.changed() }

func (p *SystemSetupPlugin) handleWallpaper(ctx context.Context, cc *sdk.CommandContext, items []SystemItem, settings SystemSettings) ([]sdk.Result, error) {
	paths, home, err := p.wallpaperPaths(items)
	if err != nil {
		return nil, err
	}
	plan, err := p.planWallpaper(ctx, paths, home, settings)
	if err != nil {
		return nil, err
	}
	if plan == nil {
		fmt.Printf("No wallpaper configuration found. Add a wallpaper: section to %s\n", userMacOSConfigPath(paths))
		return []sdk.Result{{Item: "wallpaper", Status: sdk.StatusSkipped}}, nil
	}
	plan.print()
	if !plan.changed() {
		if settings.Restore != "" && len(plan.warnings) > 0 {
			fmt.Println("\nNothing else to restore")
			return []sdk.Result{{Item: "wallpaper", Status: sdk.StatusSkipped, Error: strings.Join(plan.warnings, "; ")}}, nil
		}
		fmt.Println("\n✓ The wallpaper configuration already matches")
		return []sdk.Result{{Item: "wallpaper", Status: sdk.StatusAlreadyInstalled}}, nil
	}
	backups := filepath.Join(paths.Backups(), "system")
	dryRun := settings.DryRun || (cc != nil && cc.Options.DryRun)
	if dryRun || (!settings.Apply && settings.Restore == "") {
		fmt.Printf("\nApplying this saves the current settings in %s first\n", backups)
		printNextStep(dryRun, "wallpaper", settings.Config, "Dry run: the wallpaper was not changed")
		return []sdk.Result{{Item: "wallpaper", Status: sdk.StatusPlanned}}, nil
	}

	record := wallpaperRecord{Version: 1, Displays: plan.before}
	if plan.saver.changed() {
		record.ScreenSaver = plan.saver.before
	}
	backup, err := writeWallpaperRecord(backups, record)
	if err != nil {
		return nil, err
	}
	fmt.Printf("\nSaved the previous settings to %s\n", backup)
	if len(plan.after) > 0 {
		err = p.setWallpaper(ctx, plan.after)
	}
	if err == nil && plan.saver.changed() {
		err = p.setScreenSaver(ctx, plan.saver.after)
	}
	if err != nil {
		return nil, fmt.Errorf("%w (the previous settings are in %s)", err, backup)
	}
	fmt.Printf("✓ Updated. Go back with: devex plugin run system-setup wallpaper --restore %s\n", shellQuote(backup))
	changes := []sdk.Change{{Kind: "file", Action: "create", Name: backup}}
	for _, picture := range plan.after {
		changes = append(changes, sdk.Change{Kind: "wallpaper", Action: "update", Name: picture.Name, Detail: map[string]any{"image": picture.Image, "backup": backup}})
	}
	if plan.saver.changed() {
		changes = append(changes, sdk.Change{Kind: "screensaver", Action: "update", Name: plan.saver.after, Detail: map[string]any{"backup": backup}})
	}
	return []sdk.Result{{Item: "wallpaper", Status: sdk.StatusInstalled, Changes: changes}}, nil
}

func (p *SystemSetupPlugin) describeWallpaper(ctx context.Context, items []SystemItem, settings SystemSettings) (sdk.Description, error) {
	paths, home, err := p.wallpaperPaths(items)
	if err != nil {
		return sdk.Description{}, err
	}
	plan, err := p.planWallpaper(ctx, paths, home, settings)
	if err != nil {
		return sdk.Description{}, err
	}
	desc := p.newDescription("wallpaper")
	if plan == nil {
		desc.AlreadySatisfied = true
		desc.Notes = append(desc.Notes, fmt.Sprintf("No wallpaper configuration found in %s", userMacOSConfigPath(paths)))
		return desc, nil
	}
	desc.AlreadySatisfied = !plan.changed()
	desc.Notes = append(desc.Notes, plan.warnings...)
	for _, picture := range plan.after {
		desc.Actions = append(desc.Actions, sdk.PlannedAction{
			Kind:   sdk.ActionShell,
			Target: picture.Name,
			Scope:  sdk.ScopeUser,
			Detail: fmt.Sprintf("Set the wallpaper of %s to %s", picture.Name, picture),
		})
	}
	if plan.saver.changed() {
		desc.Actions = append(desc.Actions, sdk.PlannedAction{
			Kind:   sdk.ActionShell,
			Target: plan.saver.after,
			Scope:  sdk.ScopeUser,
			Detail: "Set the screen saver to " + plan.saver.after,
		})
	}
	return desc, nil
}

func (p *SystemSetupPlugin) wallpaperPaths(items []SystemItem) (sdk.Paths, string, error) {
	if len(items) > 0 {
		return sdk.Paths{}, "", fmt.Errorf("wallpaper takes no positional arguments")
	}
	if p.platform() != "darwin" {
		return sdk.Paths{}, "", fmt.Errorf("wallpaper configuration is only available on macOS")
	}
	identity, err := sdk.NewPrivilegeResolver().ResolveUser(nil)
	if err != nil {
		return sdk.Paths{}, "", fmt.Errorf("resolve user: %w", err)
	}
	return sdk.PathsForHome(identity.HomeDir), identity.HomeDir, nil
}

// planWallpaper compares the displays with the configuration, or with the
// record to restore. It changes nothing. A nil plan means none is configured.
func (p *SystemSetupPlugin) planWallpaper(ctx context.Context, paths sdk.Paths, home string, settings SystemSettings) (*wallpaperPlan, error) {
	if settings.Restore != "" {
		return p.planWallpaperRestore(ctx, settings.Restore)
	}
	node, source, err := loadMacOSSection(settings.Config, paths, "wallpaper", []string{"image", "scaling", "screensaver"})
	if err != nil || node == nil {
		return nil, err
	}
	var cfg WallpaperConfig
	if err := node.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("parse wallpaper section in %s: %w", source, err)
	}
	plan := &wallpaperPlan{source: source}
	if cfg.Image != "" || cfg.Scaling != "" || cfg.ScreenSaver == "" {
		if err := p.planPicture(ctx, plan, cfg, home); err != nil {
			return nil, fmt.Errorf("wallpaper configuration in %s: %w", source, err)
		}
	}
	if cfg.ScreenSaver != "" {
		if plan.saver, err = p.planScreenSaver(ctx, cfg.ScreenSaver); err != nil {
			return nil, fmt.Errorf("wallpaper configuration in %s: %w", source, err)
		}
		if plan.saver.changed() && plan.saver.before == "" {
			plan.warnings = append(plan.warnings, "macOS doesn't say which screen saver is in use, so --restore can't put it back")
		}
	}
	return plan, nil
}

func (p *SystemSetupPlugin) planPicture(ctx context.Context, plan *wallpaperPlan, cfg WallpaperConfig, home string) error {
	image, err := wallpaperImage(cfg.Image, home)
	if err != nil {
		return err
	}
	var scaling *wallpaperScaling
	if cfg.Scaling != "" {
		names := make([]string, 0, len(wallpaperScalings))
		for i, known := range wallpaperScalings {
			names = append(names, known.name)
			if known.name == cfg.Scaling {
				scaling = &wallpaperScalings[i]
			}
		}
		if scaling == nil {
			return fmt.Errorf("unknown scaling %q; use %s", cfg.Scaling, joinOr(names))
		}
	}
	state, err := p.runWallpaper(ctx, wallpaperRequest{Check: image})
	if err != nil {
		return err
	}
	if state.Unreadable {
		return fmt.Errorf("macOS can't read %s as an image", image)
	}
	plan.current = state.Displays
	for _, before := range state.Displays {
		after := before
		if !p.samePath(before.Image, image) {
			after.Image = image
		}
		if scaling != nil && before.scalingName() != scaling.name {
			after.Scaling, after.Clip = scaling.scaling, scaling.clip
		}
		if after == before {
			continue
		}
		plan.before = append(plan.before, before)
		plan.after = append(plan.after, after)
		if found, err := p.exists(before.Image); before.Image == "" || err != nil || !found {
			plan.warnings = append(plan.warnings, fmt.Sprintf("macOS reports no picture that DevEx can save for %s, so --restore can't put this wallpaper back", before.Name))
		}
	}
	return nil
}

func (p *SystemSetupPlugin) planWallpaperRestore(ctx context.Context, path string) (*wallpaperPlan, error) {
	data, err := readUserFile(path)
	if err != nil {
		return nil, fmt.Errorf("read the wallpaper record: %w", err)
	}
	var record wallpaperRecord
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&record); err != nil || record.Version != 1 {
		return nil, fmt.Errorf("%s is not a DevEx wallpaper record", path)
	}
	if len(record.Displays) == 0 && record.ScreenSaver == "" {
		return nil, fmt.Errorf("%s has nothing to restore", path)
	}
	plan := &wallpaperPlan{source: path}
	if record.ScreenSaver != "" {
		plan.saver, err = p.planScreenSaver(ctx, record.ScreenSaver)
		if errors.Is(err, errNoScreenSaver) {
			plan.warnings = append(plan.warnings, "skipping the screen saver: "+err.Error())
		} else if err != nil {
			return nil, err
		}
	}
	if len(record.Displays) == 0 {
		return plan, nil
	}
	state, err := p.runWallpaper(ctx, wallpaperRequest{})
	if err != nil {
		return nil, err
	}
	plan.current = state.Displays
	for _, saved := range record.Displays {
		before := findDisplay(state.Displays, record.Displays, saved)
		if before == nil {
			plan.warnings = append(plan.warnings, fmt.Sprintf("skipping %s: it is not connected, or several displays have this name", saved.Name))
			continue
		}
		if found, err := p.exists(saved.Image); saved.Image == "" || err != nil || !found {
			plan.warnings = append(plan.warnings, fmt.Sprintf("skipping %s: its previous picture can't be found: %s", saved.Name, saved))
			continue
		}
		after := saved
		after.Display = before.Display
		if p.samePath(before.Image, after.Image) && before.scalingName() == after.scalingName() {
			continue
		}
		plan.before = append(plan.before, *before)
		plan.after = append(plan.after, after)
	}
	return plan, nil
}

// findDisplay finds a saved display again. macOS can change the number when it
// starts. Then the name has to be the only one of its kind, now and in the record.
func findDisplay(displays, record []desktopPicture, saved desktopPicture) *desktopPicture {
	sameName := func(d desktopPicture) bool { return d.Name == saved.Name }
	i := slices.IndexFunc(displays, func(d desktopPicture) bool { return sameName(d) && d.Display == saved.Display })
	if i < 0 && countFunc(displays, sameName) == 1 && countFunc(record, sameName) == 1 {
		i = slices.IndexFunc(displays, sameName)
	}
	if i < 0 {
		return nil
	}
	return &displays[i]
}

func countFunc(displays []desktopPicture, match func(desktopPicture) bool) int {
	count := 0
	for _, display := range displays {
		if match(display) {
			count++
		}
	}
	return count
}

func wallpaperImage(image, home string) (string, error) {
	path := image
	if strings.HasPrefix(path, "~/") {
		path = filepath.Join(home, path[2:])
	}
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("image %q must be an absolute path or start with ~/", image)
	}
	path = filepath.Clean(path)
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("image %s is not a file", path)
	}
	return path, nil
}

// setWallpaper sets the pictures, and then waits until macOS reports them: it
// can report success for a change that it did not make.
func (p *SystemSetupPlugin) setWallpaper(ctx context.Context, pictures []desktopPicture) error {
	state, err := p.runWallpaper(ctx, wallpaperRequest{Set: pictures})
	if err != nil {
		return err
	}
	if len(state.Refused) > 0 {
		return fmt.Errorf("macOS refused the wallpaper for %s", strings.Join(state.Refused, ", "))
	}
	for attempt := 1; ; attempt++ {
		if err := p.settleWallpaper(ctx); err != nil {
			return err
		}
		if state, err = p.runWallpaper(ctx, wallpaperRequest{}); err != nil {
			return err
		}
		var wrong []string
		for _, want := range pictures {
			i := slices.IndexFunc(state.Displays, func(d desktopPicture) bool { return d.Display == want.Display })
			if i < 0 || !p.samePath(state.Displays[i].Image, want.Image) || state.Displays[i].scalingName() != want.scalingName() {
				wrong = append(wrong, want.Name)
			}
		}
		if len(wrong) == 0 {
			return nil
		}
		if attempt == wallpaperAttempts {
			return fmt.Errorf("macOS did not keep the wallpaper for %s", strings.Join(wrong, ", "))
		}
	}
}

const wallpaperAttempts = 5

func (p *SystemSetupPlugin) runWallpaper(ctx context.Context, request wallpaperRequest) (wallpaperState, error) {
	var state wallpaperState
	argument, err := json.Marshal(request)
	if err != nil {
		return state, err
	}
	out, err := p.dockOutput(ctx, "/usr/bin/osascript", "-l", "JavaScript", "-e", wallpaperScript, string(argument))
	if err != nil {
		return state, fmt.Errorf("ask macOS for the wallpaper: %w", err)
	}
	if err := json.Unmarshal(out, &state); err != nil {
		return state, fmt.Errorf("ask macOS for the wallpaper: unexpected answer %q: %w", out, err)
	}
	if len(state.Displays) == 0 {
		return state, errors.New("macOS reports no display; log in on the Mac's own screen, then run this there")
	}
	return state, nil
}

func (plan wallpaperPlan) print() {
	fmt.Printf("Wallpaper configuration from: %s\n\n", plan.source)
	for _, picture := range plan.current {
		i := slices.IndexFunc(plan.after, func(d desktopPicture) bool { return d.Display == picture.Display })
		if i < 0 {
			fmt.Printf("  %s: %s\n", picture.Name, picture)
			continue
		}
		fmt.Printf("  %s: %s → %s\n", picture.Name, picture, plan.after[i])
	}
	if plan.saver.changed() {
		fmt.Printf("  Screen saver: %s → %s\n", cmp.Or(plan.saver.before, "(unknown)"), plan.saver.after)
	} else if plan.saver.after != "" {
		fmt.Printf("  Screen saver: %s\n", plan.saver.after)
	}
	for _, warning := range plan.warnings {
		fmt.Printf("  ⚠ %s\n", warning)
	}
	if len(plan.after) > 0 {
		fmt.Println("  This is the picture of the Space you are in; other Spaces can keep theirs.")
		fmt.Println("  macOS doesn't say whether a wallpaper is an aerial, an album or a color. --restore puts back only the pictures shown here.")
	}
}

func writeWallpaperRecord(dir string, record wallpaperRecord) (string, error) {
	if err := settingsfile.MakePrivateDir(dir); err != nil {
		return "", fmt.Errorf("create backup directory: %w", err)
	}
	data, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return "", fmt.Errorf("encode the wallpaper record: %w", err)
	}
	path, err := settingsfile.NewBackup(dir, "wallpaper-", ".json")
	if err != nil {
		return "", fmt.Errorf("create the wallpaper record: %w", err)
	}
	if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
		_ = os.Remove(path)
		return "", fmt.Errorf("write the wallpaper record: %w", err)
	}
	return path, nil
}
