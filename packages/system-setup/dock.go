package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"time"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/settingsfile"
	"go.yaml.in/yaml/v4"
	"howett.net/plist"
)

const dockDomain = "com.apple.dock"

// DockConfig is the `dock:` section of system/macos/config.yaml.
//
// Apps and Folders are ordered. Without Replace, the listed items come first
// in the given order, followed by the Dock's other items in their current
// order minus anything listed under Remove. With Replace, the Dock holds
// exactly the listed items and Remove is not needed.
type DockConfig struct {
	Replace bool     `yaml:"replace"`
	Apps    []string `yaml:"apps"`
	Folders []string `yaml:"folders"`
	Remove  []string `yaml:"remove"`
}

type dockOptions struct {
	apply      bool
	dryRun     bool
	configPath string
	restore    string
}

// dockChange is the computed result for one Dock section.
type dockChange struct {
	before  []string
	after   []string
	missing []string
}

// dockPlan is the computed result for the whole Dock.
type dockPlan struct {
	apps, others           []any
	appChange, otherChange dockChange
	changed                bool
}

func (p *SystemSetupPlugin) handleDock(ctx context.Context, cc *sdk.CommandContext, items []SystemItem, settings SystemSettings) ([]sdk.Result, error) {
	opts, err := resolveDockOptions(cc, items, settings)
	if err != nil {
		return nil, err
	}
	if p.platform() != "darwin" {
		return nil, fmt.Errorf("dock management is only available on macOS")
	}
	identity, err := sdk.NewPrivilegeResolver().ResolveUser(nil)
	if err != nil {
		return nil, fmt.Errorf("resolve user: %w", err)
	}
	paths := sdk.PathsForHome(identity.HomeDir)

	if opts.restore != "" {
		if err := p.restoreDock(ctx, paths, opts.restore, opts.dryRun); err != nil {
			return nil, err
		}
		status := sdk.StatusInstalled
		var changes []sdk.Change
		if opts.dryRun {
			status = sdk.StatusPlanned
		} else {
			changes = []sdk.Change{{Kind: "file", Action: "restore", Name: dockDomain, Detail: map[string]any{"backup": opts.restore}}}
		}
		return []sdk.Result{{Item: "dock", Status: status, Changes: changes}}, nil
	}

	cfg, source, err := loadDockConfig(opts.configPath, paths)
	if err != nil {
		return nil, err
	}
	if cfg == nil {
		fmt.Printf("No Dock configuration found. Add a dock: section to %s\n", userMacOSConfigPath(paths))
		return []sdk.Result{{Item: "dock", Status: sdk.StatusSkipped}}, nil
	}
	if err := cfg.normalize(identity.HomeDir, p.samePath); err != nil {
		return nil, fmt.Errorf("invalid dock configuration in %s: %w", source, err)
	}

	raw, err := p.dockOutput(ctx, "defaults", "export", dockDomain, "-")
	if err != nil {
		return nil, fmt.Errorf("read Dock preferences with defaults export: %w", err)
	}
	var domain map[string]any
	if _, err := plist.Unmarshal(raw, &domain); err != nil {
		return nil, fmt.Errorf("parse Dock preferences: %w", err)
	}
	// Without persistent-apps the backup could not be restored with --restore.
	if _, ok := domain["persistent-apps"].([]any); !ok {
		return nil, fmt.Errorf("the Dock has not saved its items yet (no persistent-apps in %s); open the Dock once, then retry", dockDomain)
	}

	plan, err := p.planDock(domain, cfg)
	if err != nil {
		return nil, err
	}

	fmt.Printf("Dock configuration: %s\n", source)
	printDockChange("Applications", plan.appChange)
	printDockChange("Folders", plan.otherChange)

	pending := restartPending(paths, "Dock")
	if pending {
		fmt.Println("\n⚠ The Dock did not restart after an earlier change, so it may still show its old items")
	}
	if !plan.changed && !pending {
		fmt.Println("\n✓ Dock already matches the configuration")
		return []sdk.Result{{Item: "dock", Status: sdk.StatusAlreadyInstalled}}, nil
	}
	if opts.dryRun {
		fmt.Println("\nDry run: the Dock was not changed")
		return []sdk.Result{{Item: "dock", Status: sdk.StatusPlanned}}, nil
	}
	if !opts.apply {
		hint := "devex plugin run system-setup dock --apply"
		if opts.configPath != "" {
			hint += " --config " + shellQuote(opts.configPath)
		}
		fmt.Printf("\nTo apply these changes, run: %s\n", hint)
		return []sdk.Result{{Item: "dock", Status: sdk.StatusPlanned}}, nil
	}

	backup, err := writeDockBackup(paths, raw)
	if err != nil {
		return nil, err
	}
	fmt.Printf("\nBacked up current Dock to %s\n", backup)

	domain["persistent-apps"] = plan.apps
	domain["persistent-others"] = plan.others
	encoded, err := plist.MarshalIndent(domain, plist.XMLFormat, "\t")
	if err != nil {
		return nil, fmt.Errorf("encode Dock preferences: %w", err)
	}
	if err := p.importDock(ctx, paths, encoded); err != nil {
		return nil, err
	}
	fmt.Printf("✓ Dock updated. Restore with: devex plugin run system-setup dock --restore %s\n", backup)
	return []sdk.Result{{
		Item:   "dock",
		Status: sdk.StatusInstalled,
		Changes: []sdk.Change{
			{Kind: "file", Action: "create", Name: backup},
			{Kind: "preference", Action: "update", Name: dockDomain, Detail: map[string]any{"backup": backup}},
		},
	}}, nil
}

func resolveDockOptions(cc *sdk.CommandContext, items []SystemItem, settings SystemSettings) (dockOptions, error) {
	if len(items) > 0 {
		return dockOptions{}, fmt.Errorf("dock takes no positional arguments")
	}
	return dockOptions{
		apply:      settings.Apply,
		dryRun:     settings.DryRun || (cc != nil && cc.Options.DryRun),
		configPath: settings.Config,
		restore:    settings.Restore,
	}, nil
}

func (p *SystemSetupPlugin) describeDock(ctx context.Context, cc *sdk.CommandContext, items []SystemItem, settings SystemSettings) (sdk.Description, error) {
	opts, err := resolveDockOptions(cc, items, settings)
	if err != nil {
		return sdk.Description{}, err
	}
	if p.platform() != "darwin" {
		return sdk.Description{}, fmt.Errorf("dock management is only available on macOS")
	}
	identity, err := sdk.NewPrivilegeResolver().ResolveUser(nil)
	if err != nil {
		return sdk.Description{}, fmt.Errorf("resolve user: %w", err)
	}
	paths := sdk.PathsForHome(identity.HomeDir)
	desc := sdk.Description{
		SchemaVersion: sdk.DescriptionSchemaVersion,
		Plugin:        p.Info().Name,
		Command:       "dock",
		Actions:       []sdk.PlannedAction{},
	}
	if opts.restore != "" {
		desc.Actions = append(desc.Actions, sdk.PlannedAction{
			Kind:   sdk.ActionFile,
			Target: dockDomain,
			Scope:  sdk.ScopeUser,
			Detail: fmt.Sprintf("Restore macOS Dock from %s", opts.restore),
		})
		return desc, nil
	}
	cfg, source, err := loadDockConfig(opts.configPath, paths)
	if err != nil {
		return sdk.Description{}, err
	}
	if cfg == nil {
		desc.AlreadySatisfied = true
		desc.Notes = append(desc.Notes, fmt.Sprintf("No Dock configuration found in %s", userMacOSConfigPath(paths)))
		return desc, nil
	}
	if err := cfg.normalize(identity.HomeDir, p.samePath); err != nil {
		return sdk.Description{}, fmt.Errorf("invalid dock configuration in %s: %w", source, err)
	}
	raw, err := p.dockOutput(ctx, "defaults", "export", dockDomain, "-")
	if err != nil {
		return sdk.Description{}, fmt.Errorf("read Dock preferences with defaults export: %w", err)
	}
	var domain map[string]any
	if _, err := plist.Unmarshal(raw, &domain); err != nil {
		return sdk.Description{}, fmt.Errorf("parse Dock preferences: %w", err)
	}
	if _, ok := domain["persistent-apps"].([]any); !ok {
		return sdk.Description{}, fmt.Errorf("the Dock has not saved its items yet (no persistent-apps in %s); open the Dock once, then retry", dockDomain)
	}
	plan, err := p.planDock(domain, cfg)
	if err != nil {
		return sdk.Description{}, err
	}
	if !plan.changed && !restartPending(paths, "Dock") {
		desc.AlreadySatisfied = true
		return desc, nil
	}
	desc.Actions = append(desc.Actions, sdk.PlannedAction{
		Kind:   sdk.ActionFile,
		Target: dockDomain,
		Scope:  sdk.ScopeUser,
		Detail: fmt.Sprintf("Update macOS Dock items from %s", source),
	})
	return desc, nil
}

func userMacOSConfigPath(paths sdk.Paths) string {
	return filepath.Join(paths.Config, "config", "system", "macos", "config.yaml")
}

// loadDockConfig returns the first non-null dock: section from the explicit
// file, else the user override, else the shipped defaults. A nil config means
// none is set.
func loadDockConfig(explicit string, paths sdk.Paths) (*DockConfig, string, error) {
	node, path, err := loadMacOSSection(explicit, paths, "dock", []string{"replace", "apps", "folders", "remove"})
	if err != nil || node == nil {
		return nil, "", err
	}
	var cfg DockConfig
	if err := node.Decode(&cfg); err != nil {
		return nil, "", fmt.Errorf("parse dock section in %s: %w", path, err)
	}
	return &cfg, path, nil
}

func loadMacOSSection(explicit string, paths sdk.Paths, key string, allowed []string) (*yaml.Node, string, error) {
	return loadSystemSection(explicit, paths, "macos", key, allowed)
}

// loadSystemSection returns the first non-null section named key from the
// explicit file, else the user override for platform, else the shipped
// defaults, after checking its keys against allowed. A nil node means none is
// set.
func loadSystemSection(explicit string, paths sdk.Paths, platform, key string, allowed []string) (*yaml.Node, string, error) {
	candidates := []string{
		filepath.Join(paths.Config, "config", "system", platform, "config.yaml"),
		filepath.Join(paths.Defaults(), "system", platform, "config.yaml"),
	}
	if explicit != "" {
		candidates = []string{explicit}
	}
	for _, path := range candidates {
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) && explicit == "" {
			continue
		}
		if err != nil {
			return nil, "", fmt.Errorf("read %s: %w", path, err)
		}
		var file map[string]yaml.Node
		if err := yaml.Unmarshal(data, &file); err != nil {
			return nil, "", fmt.Errorf("parse %s: %w", path, err)
		}
		node, ok := file[key]
		if !ok || node.Kind == 0 || node.Tag == "!!null" {
			continue
		}
		// Reject unknown keys: a typo such as app: with replace: true would
		// otherwise empty the Dock.
		if err := checkSectionKeys(&node, allowed, 0); err != nil {
			return nil, "", fmt.Errorf("parse %s section in %s: %w", key, path, err)
		}
		return &node, path, nil
	}
	return nil, "", nil
}

func checkSectionKeys(node *yaml.Node, allowed []string, depth int) error {
	if depth > 16 {
		return fmt.Errorf("line %d: YAML merges nest too deeply", node.Line)
	}
	for node.Kind == yaml.AliasNode && node.Alias != nil {
		node = node.Alias
	}
	if node.Kind != yaml.MappingNode {
		return nil // Decode reports the type error
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		key := node.Content[i]
		// Only a plain << is a merge; a quoted "<<" is an ordinary key.
		if key.Kind == yaml.ScalarNode && key.Tag == "!!merge" && key.Value == "<<" {
			merged := node.Content[i+1]
			for merged.Kind == yaml.AliasNode && merged.Alias != nil {
				merged = merged.Alias
			}
			sources := []*yaml.Node{merged}
			if merged.Kind == yaml.SequenceNode {
				sources = merged.Content
			}
			for _, source := range sources {
				if err := checkSectionKeys(source, allowed, depth+1); err != nil {
					return err
				}
			}
			continue
		}
		if !slices.Contains(allowed, key.Value) {
			return fmt.Errorf("line %d: unknown key %q; use %s", key.Line, key.Value, joinOr(allowed))
		}
	}
	return nil
}

// joinOr renders a, b, c or d.
func joinOr(items []string) string {
	if len(items) < 2 {
		return strings.Join(items, "")
	}
	return strings.Join(items[:len(items)-1], ", ") + " or " + items[len(items)-1]
}

// normalize expands ~, cleans paths and rejects ambiguous configurations.
// same compares file identity, so two spellings of one app also conflict.
func (c *DockConfig) normalize(home string, same func(a, b string) bool) error {
	type entry struct{ path, section string }
	var seen []entry
	clean := func(list []string, section string) ([]string, error) {
		out := make([]string, 0, len(list))
		for _, item := range list {
			path := item // used as written: a name may end in a space
			if path == "~" || strings.HasPrefix(path, "~/") {
				path = filepath.Join(home, strings.TrimPrefix(path, "~"))
			}
			if !filepath.IsAbs(path) {
				return nil, fmt.Errorf("%s entry %q must be an absolute path or start with ~/", section, item)
			}
			path = filepath.Clean(path)
			for _, previous := range seen {
				if same(previous.path, path) {
					if previous.section == section {
						return nil, fmt.Errorf("%s is listed twice in %s", path, section)
					}
					return nil, fmt.Errorf("%s is listed in both %s and %s", path, previous.section, section)
				}
			}
			seen = append(seen, entry{path, section})
			out = append(out, path)
		}
		return out, nil
	}
	var err error
	if c.Apps, err = clean(c.Apps, "apps"); err != nil {
		return err
	}
	if c.Folders, err = clean(c.Folders, "folders"); err != nil {
		return err
	}
	if c.Remove, err = clean(c.Remove, "remove"); err != nil {
		return err
	}
	return nil
}

func dockItems(value any) []any {
	items, _ := value.([]any)
	if items == nil {
		return []any{}
	}
	return items
}

// dockItemPath returns the filesystem path a Dock tile points to, or "" for
// tiles without one (spacers, recent-items stacks).
func dockItemPath(item any) string {
	tile, _ := item.(map[string]any)
	data, _ := tile["tile-data"].(map[string]any)
	file, _ := data["file-data"].(map[string]any)
	raw, _ := file["_CFURLString"].(string)
	if raw == "" {
		return ""
	}
	if strings.HasPrefix(raw, "file://") {
		parsed, err := url.Parse(raw)
		if err != nil {
			return ""
		}
		raw = parsed.Path
	}
	if raw == "" {
		return ""
	}
	return filepath.Clean(raw)
}

func dockItemLabel(item any) string {
	if path := dockItemPath(item); path != "" {
		return path
	}
	tile, _ := item.(map[string]any)
	if kind, _ := tile["tile-type"].(string); kind != "" {
		return "(" + kind + ")"
	}
	return "(unknown item)"
}

// planDock computes both Dock sections. It fails when a configured path can't be
// checked: only a path that does not exist may be left out.
func (p *SystemSetupPlugin) planDock(domain map[string]any, cfg *DockConfig) (dockPlan, error) {
	currentApps, currentOthers := dockItems(domain["persistent-apps"]), dockItems(domain["persistent-others"])
	if !cfg.Replace {
		// A remove entry can name an item by another path than the Dock stores.
		// Only a working check can tell, unless the paths are equal.
		stored := map[string]bool{}
		for _, item := range slices.Concat(currentApps, currentOthers) {
			stored[dockItemPath(item)] = true
		}
		for _, path := range cfg.Remove {
			if stored[path] {
				continue
			}
			if _, err := p.exists(path); err != nil {
				return dockPlan{}, fmt.Errorf("check Dock item: %w", err)
			}
		}
	}
	var plan dockPlan
	var err error
	if plan.apps, plan.appChange, err = planDockSection(currentApps, cfg.Apps, cfg.Remove, cfg.Replace, false, p.exists, p.samePath); err != nil {
		return dockPlan{}, err
	}
	if plan.others, plan.otherChange, err = planDockSection(currentOthers, cfg.Folders, cfg.Remove, cfg.Replace, true, p.exists, p.samePath); err != nil {
		return dockPlan{}, err
	}
	plan.changed = !reflect.DeepEqual(plan.apps, currentApps) || !reflect.DeepEqual(plan.others, currentOthers)
	return plan, nil
}

// planDockSection orders one Dock section. Existing tiles are reused so
// unchanged items keep the data the Dock stored for them.
// same reports whether two paths name one file, so /Applications/Safari.app
// matches the Cryptex path the Dock stores for it.
func planDockSection(current []any, wanted, remove []string, replace, folder bool, exists func(string) (bool, error), same func(a, b string) bool) ([]any, dockChange, error) {
	change := dockChange{}
	for _, item := range current {
		change.before = append(change.before, dockItemLabel(item))
	}
	find := func(path string) any {
		for _, item := range current {
			if itemPath := dockItemPath(item); itemPath != "" && same(itemPath, path) {
				return item
			}
		}
		return nil
	}
	listed := func(itemPath string) bool {
		for _, path := range append(append([]string{}, wanted...), remove...) {
			if same(itemPath, path) {
				return true
			}
		}
		return false
	}

	result := []any{}
	for _, path := range wanted {
		found, err := exists(path)
		if err != nil {
			return nil, dockChange{}, fmt.Errorf("check Dock item: %w", err)
		}
		if !found {
			change.missing = append(change.missing, path)
			continue
		}
		if item := find(path); item != nil {
			result = append(result, item)
			continue
		}
		result = append(result, newDockTile(path, folder))
	}
	if !replace {
		for _, item := range current {
			if path := dockItemPath(item); path != "" && listed(path) {
				continue
			}
			result = append(result, item)
		}
	}
	for _, item := range result {
		change.after = append(change.after, dockItemLabel(item))
	}
	return result, change, nil
}

func newDockTile(path string, folder bool) map[string]any {
	location := (&url.URL{Scheme: "file", Path: path + "/"}).String()
	data := map[string]any{
		"file-data":  map[string]any{"_CFURLString": location, "_CFURLStringType": 15},
		"file-label": strings.TrimSuffix(filepath.Base(path), ".app"),
		"file-type":  41,
	}
	if !folder {
		return map[string]any{"tile-data": data, "tile-type": "file-tile"}
	}
	data["file-type"] = 2
	data["arrangement"] = 1        // sort by name
	data["displayas"] = 0          // stack
	data["showas"] = 0             // automatic view
	data["preferreditemsize"] = -1 // default size
	return map[string]any{"tile-data": data, "tile-type": "directory-tile"}
}

func printDockChange(section string, change dockChange) {
	fmt.Printf("\n%s:\n", section)
	fmt.Printf("  Current: %s\n", listOrNone(change.before))
	fmt.Printf("  Planned: %s\n", listOrNone(change.after))
	for _, path := range change.missing {
		fmt.Printf("  ⚠ Skipping %s: it does not exist\n", path)
	}
}

func listOrNone(items []string) string {
	if len(items) == 0 {
		return "(none)"
	}
	return strings.Join(items, ", ")
}

func writeDockBackup(paths sdk.Paths, raw []byte) (string, error) {
	dir := filepath.Join(paths.Backups(), "system")
	if err := settingsfile.MakePrivateDir(dir); err != nil {
		return "", fmt.Errorf("create backup directory: %w", err)
	}
	name := fmt.Sprintf("com.apple.dock-%s.plist", time.Now().Format("20060102-150405.000000000"))
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		return "", fmt.Errorf("write Dock backup: %w", err)
	}
	return path, nil
}

// importDock replaces the Dock domain through defaults import and restarts the
// Dock so it reads the new preferences.
func (p *SystemSetupPlugin) importDock(ctx context.Context, paths sdk.Paths, encoded []byte) error {
	want, err := dockLayout(encoded)
	if err != nil {
		return err
	}
	if err := markRestart(paths, "Dock"); err != nil {
		return err
	}
	// A restarting Dock can save its old items over the import, so check
	// what it kept and import again if needed.
	user := sdk.OperationPrivilege{Scope: sdk.ScopeUser}
	// Import from stdin: under sudo, defaults runs as the invoking user and
	// could not read a temporary file that root created.
	request := sdk.ExecutionRequest{Privilege: user, Name: "defaults", Args: []string{"import", dockDomain, "-"}}
	for attempt := 0; attempt < dockImportAttempts; attempt++ {
		if err := sdk.RunOperation(ctx, request, sdk.OperationIO{Stdin: bytes.NewReader(encoded), Stdout: os.Stdout, Stderr: os.Stderr}); err != nil {
			return fmt.Errorf("write Dock preferences with defaults import: %w", err)
		}
		// The check below reads the saved preferences, which match even when the
		// running Dock still shows its old items.
		if err := restartUserApp(ctx, "Dock"); err != nil {
			return fmt.Errorf("restart the Dock (run the command again to retry): %w", err)
		}
		if p.dockKept(ctx, want) {
			return clearRestart(paths, "Dock")
		}
	}
	return fmt.Errorf("the Dock did not keep the new items after %d attempts; run the command again", dockImportAttempts)
}

const dockImportAttempts = 3

// dockLayout lists the items of a Dock plist in order: the file path of each
// tile (or its label when it has none), with "|" between apps and others.
func dockLayout(data []byte) ([]string, error) {
	var domain map[string]any
	if _, err := plist.Unmarshal(data, &domain); err != nil {
		return nil, fmt.Errorf("parse Dock preferences: %w", err)
	}
	apps := dockItems(domain["persistent-apps"])
	others := dockItems(domain["persistent-others"])
	layout := make([]string, 0, len(apps)+len(others)+1)
	for _, item := range apps {
		layout = append(layout, dockItemLabel(item))
	}
	layout = append(layout, "|")
	for _, item := range others {
		layout = append(layout, dockItemLabel(item))
	}
	return layout, nil
}

// sameLayout compares layouts by file identity, since the Dock may store an
// added app under another path (such as Safari's Cryptex path).
func (p *SystemSetupPlugin) sameLayout(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] && (!filepath.IsAbs(a[i]) || !filepath.IsAbs(b[i]) || !p.samePath(a[i], b[i])) {
			return false
		}
	}
	return true
}

// dockKept waits up to about five seconds for the exported Dock to match want
// on three checks in a row, so a Dock that saves its old items shortly after
// restarting is caught.
func (p *SystemSetupPlugin) dockKept(ctx context.Context, want []string) bool {
	settle := p.dockSettle
	if settle == 0 {
		settle = 500 * time.Millisecond
	}
	matches := 0
	for check := 0; check < 10; check++ {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(settle):
		}
		raw, err := p.dockOutput(ctx, "defaults", "export", dockDomain, "-")
		if err != nil {
			matches = 0
			continue
		}
		if got, err := dockLayout(raw); err == nil && p.sameLayout(got, want) {
			if matches++; matches == 3 {
				return true
			}
			continue
		}
		matches = 0
	}
	return false
}

func (p *SystemSetupPlugin) restoreDock(ctx context.Context, paths sdk.Paths, path string, dryRun bool) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read Dock backup: %w", err)
	}
	var domain map[string]any
	if _, err := plist.Unmarshal(data, &domain); err != nil {
		return fmt.Errorf("%s is not a Dock preferences plist: %w", path, err)
	}
	if _, ok := domain["persistent-apps"].([]any); !ok {
		return fmt.Errorf("%s is not a Dock preferences plist: it has no persistent-apps list", path)
	}
	if dryRun {
		fmt.Printf("Dry run: would restore the Dock from %s\n", path)
		return nil
	}
	if err := p.importDock(ctx, paths, data); err != nil {
		return err
	}
	fmt.Printf("✓ Dock restored from %s\n", path)
	return nil
}

func (p *SystemSetupPlugin) platform() string {
	if p.goos != "" {
		return p.goos
	}
	return runtime.GOOS
}

func (p *SystemSetupPlugin) samePath(a, b string) bool {
	if a == b {
		return true
	}
	if p.sameFile != nil {
		return p.sameFile(a, b)
	}
	left, err := os.Stat(a)
	if err != nil {
		return false
	}
	right, err := os.Stat(b)
	return err == nil && os.SameFile(left, right)
}

// exists reports whether path exists. Any failure other than a missing path is
// returned, because the path may well exist.
func (p *SystemSetupPlugin) exists(path string) (bool, error) {
	if p.pathExists != nil {
		return p.pathExists(path)
	}
	_, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// dockOutput runs a read-only command and returns stdout only, so warnings on
// stderr cannot corrupt the exported plist.
func (p *SystemSetupPlugin) dockOutput(ctx context.Context, name string, args ...string) ([]byte, error) {
	if p.commandOutput != nil {
		return p.commandOutput(ctx, name, args...)
	}
	// Read in the same user scope as the import, so under sudo DevEx reads
	// the invoking user's Dock rather than root's.
	var stdout, stderr bytes.Buffer
	err := sdk.RunOperation(ctx, sdk.ExecutionRequest{Privilege: sdk.OperationPrivilege{Scope: sdk.ScopeUser}, Name: name, Args: args}, sdk.OperationIO{Stdout: &stdout, Stderr: &stderr})
	if err != nil && stderr.Len() > 0 {
		return nil, fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), err
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}
