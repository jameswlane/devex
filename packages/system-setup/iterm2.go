package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"unicode"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/settingsfile"
	"go.yaml.in/yaml/v4"
	"howett.net/plist"
)

const iterm2Domain = "com.googlecode.iterm2"

// iterm2File is the one file DevEx owns in iTerm2's dynamic profiles folder.
const iterm2File = "devex.json"

// iterm2GUIDPrefix marks the profiles that DevEx wrote. iTerm2 accepts any
// unique text as a Guid.
const iterm2GUIDPrefix = "devex-"

// Keys of an iTerm2 profile, as in the files iTerm2 saves.
const (
	iterm2Name           = "Name"
	iterm2GUID           = "Guid"
	iterm2ParentName     = "Dynamic Profile Parent Name"
	iterm2SeparateColors = "Use Separate Colors for Light and Dark Mode"
)

// iterm2Dropped lists the keys of a saved profile that say where and how that
// profile was stored. They don't apply to the copy that DevEx writes.
var iterm2Dropped = []string{
	"Default Bookmark", "Is Dynamic Profile", "Dynamic Profile Filename", "Rewritable",
	iterm2ParentName, "Dynamic Profile Parent GUID",
}

// iterm2ColorKeys are the colors iTerm2 takes from a color scheme. Each can also
// have a " (Light)" and a " (Dark)" variant.
var iterm2ColorKeys = func() []string {
	names := []string{
		"Foreground", "Background", "Bold", "Link", "Match Background", "Selection", "Selected Text",
		"Cursor", "Cursor Text", "Tab", "Underline", "Cursor Guide", "Badge",
		"Ansi 0", "Ansi 1", "Ansi 2", "Ansi 3", "Ansi 4", "Ansi 5", "Ansi 6", "Ansi 7",
		"Ansi 8", "Ansi 9", "Ansi 10", "Ansi 11", "Ansi 12", "Ansi 13", "Ansi 14", "Ansi 15",
	}
	keys := make([]string, 0, 3*len(names))
	for _, name := range names {
		keys = append(keys, name+" Color", name+" Color (Light)", name+" Color (Dark)")
	}
	return keys
}()

// Iterm2Profile is one entry under `iterm2: profiles:` in
// system/macos/config.yaml. Settings that neither File nor Colors has come from
// the iTerm2 profile named Parent, or from iTerm2's default profile.
type Iterm2Profile struct {
	Name   string `yaml:"name"`
	File   string `yaml:"file"`
	Colors string `yaml:"colors"`
	Parent string `yaml:"parent"`
}

// iterm2Plan compares the profiles in DevEx's file with the wanted ones.
type iterm2Plan struct {
	source   string // what the wanted profiles come from
	target   string
	current  []any
	wanted   []any
	warnings []string
}

func (plan iterm2Plan) changed() bool {
	return !reflect.DeepEqual(plan.current, plan.wanted)
}

func (p *SystemSetupPlugin) handleIterm2(ctx context.Context, cc *sdk.CommandContext, items []SystemItem, settings SystemSettings) ([]sdk.Result, error) {
	paths, err := p.iterm2Paths(items)
	if err != nil {
		return nil, err
	}
	plan, err := p.planIterm2(ctx, paths, settings)
	if err != nil {
		return nil, err
	}
	if plan == nil {
		fmt.Printf("No iTerm2 configuration found. Add an iterm2: section to %s\n", userMacOSConfigPath(paths))
		return []sdk.Result{{Item: "iterm2", Status: sdk.StatusSkipped}}, nil
	}
	plan.print()
	if !plan.changed() {
		fmt.Println("\n✓ iTerm2 profiles already match")
		return []sdk.Result{{Item: "iterm2", Status: sdk.StatusAlreadyInstalled}}, nil
	}
	backups := filepath.Join(paths.Backups(), "system")
	dryRun := settings.DryRun || (cc != nil && cc.Options.DryRun)
	if dryRun || (!settings.Apply && settings.Restore == "") {
		fmt.Printf("\nApplying this saves the current DevEx profiles in %s first\n", backups)
		if dryRun {
			fmt.Println("Dry run: the iTerm2 profiles were not changed")
		} else {
			hint := "devex plugin run system-setup iterm2 --apply"
			if settings.Config != "" {
				hint += " --config " + shellQuote(settings.Config)
			}
			fmt.Printf("To apply these changes, run: %s\n", hint)
		}
		return []sdk.Result{{Item: "iterm2", Status: sdk.StatusPlanned}}, nil
	}

	backup, err := writeIterm2Backup(backups, plan.current)
	if err != nil {
		return nil, err
	}
	fmt.Printf("\nSaved the previous DevEx profiles to %s\n", backup)
	action := "update"
	if len(plan.wanted) == 0 {
		action = "delete"
		err = os.Remove(plan.target)
	} else {
		err = writeIterm2File(plan.target, plan.wanted)
	}
	if err != nil {
		return nil, fmt.Errorf("write the iTerm2 profiles: %w", err)
	}
	fmt.Printf("✓ iTerm2 profiles updated; a running iTerm2 reads them right away. Go back with: devex plugin run system-setup iterm2 --restore %s\n", shellQuote(backup))
	return []sdk.Result{{
		Item:   "iterm2",
		Status: sdk.StatusInstalled,
		Changes: []sdk.Change{
			{Kind: "file", Action: "create", Name: backup},
			{Kind: "file", Action: action, Name: plan.target, Detail: map[string]any{"backup": backup}},
		},
	}}, nil
}

func (p *SystemSetupPlugin) describeIterm2(ctx context.Context, items []SystemItem, settings SystemSettings) (sdk.Description, error) {
	paths, err := p.iterm2Paths(items)
	if err != nil {
		return sdk.Description{}, err
	}
	desc := sdk.Description{
		SchemaVersion: sdk.DescriptionSchemaVersion,
		Plugin:        p.Info().Name,
		Command:       "iterm2",
		Actions:       []sdk.PlannedAction{},
	}
	plan, err := p.planIterm2(ctx, paths, settings)
	switch {
	case err != nil:
		return sdk.Description{}, err
	case plan == nil:
		desc.AlreadySatisfied = true
		desc.Notes = append(desc.Notes, fmt.Sprintf("No iTerm2 configuration found in %s", userMacOSConfigPath(paths)))
	case !plan.changed():
		desc.AlreadySatisfied = true
		desc.Notes = append(desc.Notes, plan.warnings...)
	default:
		desc.Notes = append(desc.Notes, plan.warnings...)
		desc.Actions = append(desc.Actions, sdk.PlannedAction{
			Kind:   sdk.ActionFile,
			Target: plan.target,
			Scope:  sdk.ScopeUser,
			Detail: fmt.Sprintf("Write the iTerm2 profiles from %s", plan.source),
		})
	}
	return desc, nil
}

func (p *SystemSetupPlugin) iterm2Paths(items []SystemItem) (sdk.Paths, error) {
	if len(items) > 0 {
		return sdk.Paths{}, fmt.Errorf("iterm2 takes no positional arguments")
	}
	if p.platform() != "darwin" {
		return sdk.Paths{}, fmt.Errorf("iTerm2 profiles are only available on macOS")
	}
	identity, err := sdk.NewPrivilegeResolver().ResolveUser(nil)
	if err != nil {
		return sdk.Paths{}, fmt.Errorf("resolve user: %w", err)
	}
	return sdk.PathsForHome(identity.HomeDir), nil
}

// planIterm2 reads the configuration, or the backup to restore, and compares it
// with DevEx's file. It changes nothing. A nil plan means none is configured.
func (p *SystemSetupPlugin) planIterm2(ctx context.Context, paths sdk.Paths, settings SystemSettings) (*iterm2Plan, error) {
	plan := &iterm2Plan{source: settings.Restore}
	var profiles []Iterm2Profile
	var err error
	if settings.Restore != "" {
		if plan.wanted, err = readIterm2File(settings.Restore); err != nil {
			return nil, fmt.Errorf("read the iTerm2 backup: %w", err)
		}
	} else {
		if profiles, plan.source, err = loadIterm2Config(settings.Config, paths); err != nil || plan.source == "" {
			return nil, err
		}
		if plan.wanted, err = buildIterm2Profiles(profiles, paths.Home); err != nil {
			return nil, fmt.Errorf("invalid iterm2 configuration in %s: %w", plan.source, err)
		}
	}

	folder, own, err := p.iterm2Settings(ctx, paths.Home)
	if err != nil {
		return nil, err
	}
	plan.target = filepath.Join(folder, iterm2File)
	info, err := os.Lstat(plan.target)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		plan.current = []any{}
	case err != nil:
		return nil, err
	case !info.Mode().IsRegular():
		return nil, fmt.Errorf("%s is not a regular file; move it away, then retry", plan.target)
	default:
		if plan.current, err = readIterm2File(plan.target); err != nil {
			return nil, fmt.Errorf("%w; move it out of the folder, then retry", err)
		}
	}
	others, warnings, err := otherDynamicProfiles(folder)
	if err != nil {
		return nil, err
	}
	plan.warnings = warnings
	known := slices.Concat(own, others)
	for _, profile := range plan.wanted {
		if other := iterm2Find(known, profileText(profile, iterm2GUID)); other != nil {
			return nil, fmt.Errorf("iTerm2 would ignore the profile %q, because another profile, %q, has the same Guid %s; delete that one in iTerm2, then retry", profileText(profile, iterm2Name), profileText(other, iterm2Name), profileText(profile, iterm2GUID))
		}
	}
	names := []string{}
	for _, profile := range slices.Concat(known, plan.wanted) {
		names = append(names, profileText(profile, iterm2Name))
	}
	if len(own) == 0 {
		names = append(names, "Default") // the profile iTerm2 starts with
	}
	for _, profile := range plan.wanted {
		if parent := profileText(profile, iterm2ParentName); parent != "" && !slices.Contains(names, parent) {
			plan.warnings = append(plan.warnings, fmt.Sprintf("iTerm2 has no profile named %q, the parent of %q; it shows an error and uses its default profile instead", parent, profileText(profile, iterm2Name)))
		}
	}
	return plan, nil
}

// loadIterm2Config returns the configured profiles and the file they come from,
// which is empty when there is no iterm2: section.
func loadIterm2Config(explicit string, paths sdk.Paths) ([]Iterm2Profile, string, error) {
	node, source, err := loadMacOSSection(explicit, paths, "iterm2", []string{"profiles"})
	if err != nil || node == nil {
		return nil, "", err
	}
	var section struct {
		Profiles *[]yaml.Node `yaml:"profiles"`
	}
	if err := node.Decode(&section); err != nil {
		return nil, "", fmt.Errorf("parse iterm2 section in %s: %w", source, err)
	}
	// An empty list removes DevEx's profiles, so it has to be written out.
	if section.Profiles == nil {
		return nil, "", fmt.Errorf("parse iterm2 section in %s: it needs a profiles: list; use [] for none", source)
	}
	profiles := make([]Iterm2Profile, len(*section.Profiles))
	for i := range *section.Profiles {
		entry := &(*section.Profiles)[i]
		err := checkSectionKeys(entry, []string{"name", "file", "colors", "parent"}, 0)
		if err == nil {
			err = entry.Decode(&profiles[i])
		}
		if err != nil {
			return nil, "", fmt.Errorf("parse iterm2 section in %s: %w", source, err)
		}
	}
	return profiles, source, nil
}

// buildIterm2Profiles returns the profiles as iTerm2 reads them from a file.
func buildIterm2Profiles(profiles []Iterm2Profile, home string) ([]any, error) {
	built := make([]any, 0, len(profiles))
	seen := map[string]bool{}
	for _, profile := range profiles {
		if strings.TrimSpace(profile.Name) == "" || strings.ContainsFunc(profile.Name, unicode.IsControl) {
			return nil, fmt.Errorf("profile name %q must have text and no control characters", profile.Name)
		}
		if seen[profile.Name] {
			return nil, fmt.Errorf("profile %q is listed twice", profile.Name)
		}
		seen[profile.Name] = true
		if profile.Parent == profile.Name {
			return nil, fmt.Errorf("profile %q can't be its own parent", profile.Name)
		}
		settings := map[string]any{}
		if profile.File != "" {
			if err := readInto(profile.File, home, &settings, readIterm2Profile); err != nil {
				return nil, fmt.Errorf("profile %q: file: %w", profile.Name, err)
			}
		}
		if profile.Colors != "" {
			colors := map[string]any{}
			if err := readInto(profile.Colors, home, &colors, readIterm2Colors); err != nil {
				return nil, fmt.Errorf("profile %q: colors: %w", profile.Name, err)
			}
			for _, key := range iterm2ColorKeys {
				delete(settings, key)
			}
			maps.Copy(settings, colors)
		}
		settings[iterm2Name] = profile.Name
		settings[iterm2GUID] = iterm2ProfileGUID(profile.Name)
		if profile.Parent != "" {
			settings[iterm2ParentName] = profile.Parent
		}
		built = append(built, settings)
	}
	// Read the numbers the way readIterm2File does, so the two compare equal.
	data, err := json.Marshal(built)
	if err != nil {
		return nil, err
	}
	normalized := []any{}
	return normalized, json.Unmarshal(data, &normalized)
}

// iterm2ProfileGUID stays the same for a name, because iTerm2 remembers its
// default profile and window arrangements by Guid.
func iterm2ProfileGUID(name string) string {
	sum := sha256.Sum256([]byte(name))
	return iterm2GUIDPrefix + hex.EncodeToString(sum[:16])
}

func readInto(path, home string, into *map[string]any, parse func([]byte) (map[string]any, error)) error {
	expanded := path
	if strings.HasPrefix(path, "~/") {
		expanded = filepath.Join(home, path[2:])
	}
	if !filepath.IsAbs(expanded) {
		return fmt.Errorf("%q must be an absolute path or start with ~/", path)
	}
	data, err := readUserFile(expanded)
	if err != nil {
		return err
	}
	if *into, err = parse(data); err != nil {
		return fmt.Errorf("%s %w", expanded, err)
	}
	return nil
}

// readUserFile reads a file through its own folder, and names the whole path
// when that fails.
func readUserFile(path string) ([]byte, error) {
	data, err := fs.ReadFile(os.DirFS(filepath.Dir(path)), filepath.Base(path))
	var failed *fs.PathError
	if errors.As(err, &failed) {
		return nil, &fs.PathError{Op: failed.Op, Path: path, Err: failed.Err}
	}
	return data, err
}

// readIterm2Profile reads a profile that iTerm2 saved with Save Profile as JSON.
func readIterm2Profile(data []byte) (map[string]any, error) {
	var profile map[string]any
	if err := json.Unmarshal(data, &profile); err != nil {
		return nil, fmt.Errorf("is not JSON: %w", err)
	}
	if _, several := profile["Profiles"]; several {
		return nil, errors.New("holds a list of profiles; save one with Save Profile as JSON in iTerm2")
	}
	if profileText(profile, iterm2Name) == "" {
		return nil, errors.New("is not an iTerm2 profile: it has no Name")
	}
	for _, key := range iterm2Dropped {
		delete(profile, key)
	}
	return profile, nil
}

// readIterm2Colors reads an .itermcolors file, a property list of colors.
// Like iTerm2, it ignores the keys it doesn't know.
func readIterm2Colors(data []byte) (map[string]any, error) {
	var scheme map[string]any
	if _, err := plist.Unmarshal(data, &scheme); err != nil {
		return nil, fmt.Errorf("is not an iTerm2 color scheme: %w", err)
	}
	colors := map[string]any{}
	for _, key := range iterm2ColorKeys {
		value, ok := scheme[key]
		if !ok {
			continue
		}
		components, _ := value.(map[string]any)
		color := map[string]any{}
		for _, name := range []string{"Red Component", "Green Component", "Blue Component", "Alpha Component"} {
			number, ok := plistNumber(components[name])
			if ok {
				color[name] = number
			} else if name != "Alpha Component" || components[name] != nil {
				return nil, fmt.Errorf("is not an iTerm2 color scheme: %s has no valid %s", key, name)
			}
		}
		if space, ok := components["Color Space"].(string); ok {
			color["Color Space"] = space
		}
		colors[key] = color
	}
	if len(colors) == 0 {
		return nil, errors.New("is not an iTerm2 color scheme: it has no colors")
	}
	// Set this either way: iTerm2 ignores the plain colors when it is on.
	_, colors[iterm2SeparateColors] = scheme["Foreground Color (Light)"]
	return colors, nil
}

func plistNumber(value any) (float64, bool) {
	switch number := value.(type) {
	case float64:
		return number, !math.IsNaN(number) && !math.IsInf(number, 0)
	case uint64:
		return float64(number), true
	case int64:
		return float64(number), true
	}
	return 0, false
}

// iterm2Settings reads iTerm2's settings, without changing them: the dynamic
// profiles folder, and the profiles that iTerm2 itself stores.
func (p *SystemSetupPlugin) iterm2Settings(ctx context.Context, home string) (string, []any, error) {
	raw, err := p.dockOutput(ctx, "defaults", "export", iterm2Domain, "-")
	if err != nil {
		return "", nil, fmt.Errorf("read the iTerm2 settings with defaults export: %w", err)
	}
	var domain map[string]any
	if _, err := plist.Unmarshal(raw, &domain); err != nil {
		return "", nil, fmt.Errorf("parse the iTerm2 settings: %w", err)
	}
	folder := filepath.Join(home, "Library", "Application Support", "iTerm2", "DynamicProfiles")
	if custom, _ := domain["DynamicProfilesPath"].(string); custom != "" {
		folder = custom
		if custom == "~" || strings.HasPrefix(custom, "~/") {
			folder = filepath.Join(home, custom[1:])
		}
		if !filepath.IsAbs(folder) {
			return "", nil, fmt.Errorf("iTerm2's advanced setting for the dynamic profiles folder is %q, which is not an absolute path", custom)
		}
	}
	stored, _ := domain["New Bookmarks"].([]any)
	own := slices.DeleteFunc(slices.Clone(stored), func(entry any) bool {
		profile, _ := entry.(map[string]any)
		tags, _ := profile["Tags"].([]any)
		// iTerm2 can also store its copies of dynamic profiles. Older versions
		// mark those only with a tag.
		return profile["Is Dynamic Profile"] != nil || profile["Dynamic Profile Filename"] != nil || slices.Contains(tags, any("Dynamic"))
	})
	return folder, own, nil
}

// otherDynamicProfiles reads the profiles in the folder's other files. iTerm2
// also looks in subfolders, and skips names that start with . or end with ~.
func otherDynamicProfiles(folder string) ([]any, []string, error) {
	var profiles []any
	var warnings []string
	// The folder itself can be a link.
	if resolved, err := filepath.EvalSymlinks(folder); err == nil {
		folder = resolved
	}
	err := filepath.WalkDir(folder, func(path string, entry fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil || path == folder {
			return err
		}
		relative, err := filepath.Rel(folder, path)
		if err != nil || relative == iterm2File {
			return err
		}
		if strings.HasPrefix(relative, ".") {
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if entry.IsDir() || strings.HasSuffix(relative, "~") {
			return nil
		}
		found, err := readDynamicProfiles(path)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("iTerm2 can't load its dynamic profiles file %s, and may then load none: %v", path, err))
		}
		profiles = append(profiles, found...)
		return nil
	})
	if err != nil {
		return nil, nil, fmt.Errorf("read iTerm2's dynamic profiles: %w", err)
	}
	return profiles, warnings, nil
}

// readDynamicProfiles reads any dynamic profiles file: a property list or JSON.
func readDynamicProfiles(path string) ([]any, error) {
	data, err := readUserFile(path)
	if err != nil {
		return nil, err
	}
	var document map[string]any
	if jsonErr := json.Unmarshal(data, &document); jsonErr != nil {
		if _, err := plist.Unmarshal(data, &document); err != nil {
			return nil, fmt.Errorf("it is neither JSON (%w) nor a property list", jsonErr)
		}
	}
	profiles, ok := document["Profiles"].([]any)
	if !ok {
		return nil, errors.New("it has no Profiles list")
	}
	return profiles, nil
}

// readIterm2File reads a file of profiles that DevEx wrote, and refuses others.
func readIterm2File(path string) ([]any, error) {
	profiles, err := readDynamicProfiles(path)
	if err != nil {
		return nil, fmt.Errorf("%s is not a DevEx profiles file: %w", path, err)
	}
	for _, profile := range profiles {
		if !strings.HasPrefix(profileText(profile, iterm2GUID), iterm2GUIDPrefix) || profileText(profile, iterm2Name) == "" {
			return nil, fmt.Errorf("%s has a profile that DevEx did not write (%q)", path, profileText(profile, iterm2Name))
		}
	}
	return profiles, nil
}

func profileText(profile any, key string) string {
	settings, _ := profile.(map[string]any)
	text, _ := settings[key].(string)
	return text
}

func iterm2Find(profiles []any, guid string) any {
	for _, profile := range profiles {
		if profileText(profile, iterm2GUID) == guid {
			return profile
		}
	}
	return nil
}

func (plan iterm2Plan) print() {
	fmt.Printf("iTerm2 profiles from: %s\nProfiles file: %s\n\nProfiles:\n", plan.source, plan.target)
	same := len(plan.current) == len(plan.wanted)
	for _, profile := range plan.wanted {
		old := iterm2Find(plan.current, profileText(profile, iterm2GUID))
		name := profileText(profile, iterm2Name)
		if old == nil {
			same = false
			fmt.Printf("  + %s (new)\n", name)
		} else if keys := changedKeys(old, profile); len(keys) > 0 {
			same = false
			fmt.Printf("  ~ %s (changes: %s)\n", name, strings.Join(keys, ", "))
		} else {
			fmt.Printf("  ✓ %s\n", name)
		}
	}
	for _, profile := range plan.current {
		if iterm2Find(plan.wanted, profileText(profile, iterm2GUID)) == nil {
			fmt.Printf("  - %s (removed)\n", profileText(profile, iterm2Name))
		}
	}
	if same && plan.changed() {
		fmt.Println("  The order changes")
	}
	if len(plan.current)+len(plan.wanted) == 0 {
		fmt.Println("  (none)")
	}
	for _, warning := range plan.warnings {
		fmt.Printf("  ⚠ %s\n", warning)
	}
}

func changedKeys(before, after any) []string {
	old, _ := before.(map[string]any)
	wanted, _ := after.(map[string]any)
	var keys []string
	for key := range maps.Keys(old) {
		if _, kept := wanted[key]; !kept {
			keys = append(keys, key)
		}
	}
	for key, value := range wanted {
		if !reflect.DeepEqual(old[key], value) {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	return keys
}

// writeIterm2Backup saves profiles as a file that --restore reads. An empty list
// stands for no file. The backup must not be in iTerm2's folder, where iTerm2
// would load it as well.
func writeIterm2Backup(dir string, profiles []any) (string, error) {
	if err := settingsfile.MakePrivateDir(dir); err != nil {
		return "", fmt.Errorf("create backup directory: %w", err)
	}
	path, err := settingsfile.NewBackup(dir, "iterm2-", ".json")
	if err != nil {
		return "", fmt.Errorf("create the iTerm2 backup: %w", err)
	}
	if err := writeIterm2File(path, profiles); err != nil {
		_ = os.Remove(path)
		return "", fmt.Errorf("write the iTerm2 backup: %w", err)
	}
	return path, nil
}

// writeIterm2File replaces path in one step, so a running iTerm2 never reads
// half a file. iTerm2 skips the temporary file because its name starts with a dot.
func writeIterm2File(path string, profiles []any) error {
	data, err := json.MarshalIndent(map[string]any{"Profiles": profiles}, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".devex-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(file.Name()) }()
	_, err = file.Write(append(data, '\n'))
	if err := errors.Join(err, file.Sync(), file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}
