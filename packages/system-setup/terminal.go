package main

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/settingsfile"
	"github.com/tailscale/hujson"
)

// terminalChange is one value that DevEx set, with what was there before, so
// --restore can undo exactly that.
type terminalChange struct {
	// Section is defaults, profiles or schemes, or settings for the whole file,
	// where DevEx adds those three when they are missing.
	Section string `json:"section"`
	// GUID and Name say which profile or scheme. Source is only for a profile
	// without a GUID. All are empty for defaults and settings.
	GUID   string `json:"guid,omitempty"`
	Name   string `json:"name,omitempty"`
	Source string `json:"source,omitempty"`
	// Key leads to the value inside the item. It is empty when the whole item is new.
	Key []string `json:"key,omitempty"`
	// Old is the earlier text of the value, comments included, or nil when there
	// was none.
	Old *string `json:"old,omitempty"`
	New string  `json:"new"`
}

func (c terminalChange) String() string {
	where := []string{c.Section}
	if item := cmp.Or(c.Name, c.GUID); item != "" {
		where = append(where, item)
	}
	return strings.Join(append(where, c.Key...), " › ")
}

// terminalFileRecord lists the changes to one settings file.
type terminalFileRecord struct {
	Path string `json:"path"`
	// Backup is the copy of the whole file from before the changes.
	Backup  string           `json:"backup,omitempty"`
	Changes []terminalChange `json:"changes"`
}

type terminalRecord struct {
	windowsRecordHead
	Files []terminalFileRecord `json:"files"`
}

// terminalFile is the settings file of one installed Windows Terminal.
type terminalFile struct {
	title, path string
	old, edited []byte
	changes     []terminalChange
	// skipped says which recorded changes --restore leaves alone, and why.
	skipped []string
}

func (f terminalFile) changed() bool { return !bytes.Equal(f.old, f.edited) }

type terminalPlan struct {
	paths   sdk.Paths
	source  string
	restore string
	dryRun  bool
	files   []terminalFile
}

func (p *SystemSetupPlugin) handleTerminal(_ context.Context, cc *sdk.CommandContext, items []SystemItem, settings SystemSettings) ([]sdk.Result, error) {
	plan, err := p.planTerminal(cc, items, settings)
	if err != nil {
		return nil, err
	}
	if plan.source == "" {
		fmt.Printf("No Windows Terminal settings are configured. Add a terminal: section to %s\n", userWindowsConfigPath(plan.paths))
		return []sdk.Result{{Item: terminalCommand, Status: sdk.StatusSkipped}}, nil
	}
	if len(plan.files) == 0 {
		fmt.Println("No Windows Terminal settings file found. Install Windows Terminal and open it once, then run this command again.")
		return []sdk.Result{{Item: terminalCommand, Status: sdk.StatusSkipped}}, nil
	}
	plan.print()
	switch {
	case !slices.ContainsFunc(plan.files, terminalFile.changed):
		return plan.results(), nil
	case plan.dryRun:
		fmt.Println("\nDry run: nothing was changed")
		return plan.results(), nil
	case !settings.Apply && plan.restore == "":
		fmt.Printf("\nTo apply these changes, run: %s\n", windowsCommand(terminalCommand, "--apply", settings))
		return plan.results(), nil
	}
	return plan.apply()
}

func (p *SystemSetupPlugin) describeTerminal(cc *sdk.CommandContext, items []SystemItem, settings SystemSettings) (sdk.Description, error) {
	plan, err := p.planTerminal(cc, items, settings)
	if err != nil {
		return sdk.Description{}, err
	}
	desc := sdk.Description{
		SchemaVersion: sdk.DescriptionSchemaVersion,
		Plugin:        p.Info().Name,
		Command:       terminalCommand,
		Actions:       []sdk.PlannedAction{},
	}
	if plan.source == "" {
		desc.Notes = append(desc.Notes, fmt.Sprintf("No Windows Terminal settings are configured in %s", userWindowsConfigPath(plan.paths)))
	} else if len(plan.files) == 0 {
		desc.Notes = append(desc.Notes, "No Windows Terminal settings file found")
	}
	for _, file := range plan.files {
		if file.changed() {
			names := make([]string, 0, len(file.changes))
			for _, change := range file.changes {
				names = append(names, change.String())
			}
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind: sdk.ActionFile, Target: file.path, Scope: sdk.ScopeUser, Detail: "Change " + strings.Join(names, ", "),
			})
		}
	}
	desc.AlreadySatisfied = len(desc.Actions) == 0
	return desc, nil
}

// planTerminal works out the new content of every settings file. It fails when
// one of them can't be read, before any of them changes.
func (p *SystemSetupPlugin) planTerminal(cc *sdk.CommandContext, items []SystemItem, settings SystemSettings) (terminalPlan, error) {
	if len(items) > 0 {
		return terminalPlan{}, errors.New("terminal takes no positional arguments")
	}
	if p.platform() != "windows" {
		return terminalPlan{}, errors.New("the Windows Terminal settings are only available on Windows")
	}
	identity, err := sdk.NewPrivilegeResolver().ResolveUser(nil)
	if err != nil {
		return terminalPlan{}, fmt.Errorf("resolve user: %w", err)
	}
	plan := terminalPlan{
		paths:   sdk.PathsForHome(identity.HomeDir),
		restore: settings.Restore,
		dryRun:  settings.DryRun || (cc != nil && cc.Options.DryRun),
	}
	var edit func(*terminalFile, *hujson.Object, jsonStyle) error
	known := terminalFiles(identity.HomeDir)
	if plan.restore != "" {
		record, err := readTerminalRecord(plan.restore, known)
		if err != nil {
			return plan, err
		}
		plan.source = plan.restore
		known = slices.DeleteFunc(known, func(file terminalFile) bool { return record.changesTo(file.path) == nil })
		edit = func(file *terminalFile, root *hujson.Object, _ jsonStyle) error {
			file.undo(root, record.changesTo(file.path))
			return nil
		}
	} else {
		cfg, source, err := loadTerminal(settings.Config, plan.paths)
		if err != nil || cfg == nil {
			return plan, err
		}
		plan.source = source
		edit = func(file *terminalFile, root *hujson.Object, style jsonStyle) error {
			return (&terminalEditor{jsonStyle: style, file: file}).merge(root, *cfg)
		}
	}
	for _, file := range known {
		found, err := file.load(edit)
		if err != nil {
			return plan, fmt.Errorf("%s was not changed: %s: %w", file.title, file.path, err)
		}
		if found {
			plan.files = append(plan.files, file)
		}
	}
	return plan, nil
}

// terminalFiles lists where the Store, Preview and unpackaged versions keep
// their settings.
func terminalFiles(home string) []terminalFile {
	local := os.Getenv("LOCALAPPDATA")
	if !filepath.IsAbs(local) {
		local = filepath.Join(home, "AppData", "Local")
	}
	return []terminalFile{
		{title: "Windows Terminal", path: filepath.Join(local, "Packages", "Microsoft.WindowsTerminal_8wekyb3d8bbwe", "LocalState", "settings.json")},
		{title: "Windows Terminal Preview", path: filepath.Join(local, "Packages", "Microsoft.WindowsTerminalPreview_8wekyb3d8bbwe", "LocalState", "settings.json")},
		{title: "Windows Terminal (unpackaged)", path: filepath.Join(local, "Microsoft", "Windows Terminal", "settings.json")},
	}
}

var utf8Mark = []byte("\xef\xbb\xbf")

// load reads the file and edits its content in memory. It returns false when
// there is no file.
func (f *terminalFile) load(edit func(*terminalFile, *hujson.Object, jsonStyle) error) (bool, error) {
	content, err := fs.ReadFile(os.DirFS(filepath.Dir(f.path)), filepath.Base(f.path))
	if errors.Is(err, fs.ErrNotExist) {
		// Windows also reports a folder that is in fact a file this way.
		if info, statErr := os.Stat(filepath.Dir(f.path)); statErr == nil && !info.IsDir() {
			return false, err
		}
		return false, nil
	}
	if err != nil {
		return false, err
	}
	text, marked := bytes.CutPrefix(content, utf8Mark)
	document, err := hujson.Parse(text)
	if err != nil {
		return false, fmt.Errorf("it is not valid JSON: %w", err)
	}
	root, ok := document.Value.(*hujson.Object)
	if !ok {
		return false, errors.New("it does not hold a JSON object")
	}
	if err := edit(f, root, styleOf(text, root)); err != nil {
		return false, err
	}
	f.old, f.edited = content, content
	if len(f.changes) == 0 {
		return true, nil
	}
	edited := document.Pack()
	if check, err := hujson.Parse(edited); err != nil || !sameJSON(check, document) {
		return false, errors.New("DevEx can't change it without damaging it; change it by hand")
	}
	f.edited = edited
	if marked {
		f.edited = slices.Concat(utf8Mark, edited)
	}
	return true, nil
}

// terminalEditor merges the configuration into one file and notes each change.
type terminalEditor struct {
	jsonStyle
	file *terminalFile
	// merged holds the profiles that an entry of the configuration changed or added.
	merged []*hujson.Object
}

func (e *terminalEditor) merge(root *hujson.Object, cfg TerminalConfig) error {
	if len(cfg.Defaults) > 0 || len(cfg.Profiles) > 0 {
		profiles, err := e.object(root, "", "profiles")
		if err != nil {
			return err
		}
		if len(cfg.Defaults) > 0 {
			defaults, err := e.object(profiles, "profiles", "defaults")
			if err != nil {
				return err
			}
			if err := e.mergeObject(defaults, cfg.Defaults, terminalChange{Section: "defaults"}, e.unit+e.unit); err != nil {
				return err
			}
		}
		if len(cfg.Profiles) > 0 {
			list, err := e.array(profiles, "profiles", "list")
			if err != nil {
				return err
			}
			for _, profile := range cfg.Profiles {
				if err := e.mergeProfile(list, profile); err != nil {
					return err
				}
			}
		}
	}
	if len(cfg.Schemes) == 0 {
		return nil
	}
	schemes, err := e.array(root, "", "schemes")
	if err != nil {
		return err
	}
	for _, scheme := range cfg.Schemes {
		if err := e.mergeScheme(schemes, scheme); err != nil {
			return err
		}
	}
	return nil
}

// object returns the object at key, and adds an empty one when it is missing.
// inside is the key that holds parent, or empty for the whole file.
func (e *terminalEditor) object(parent *hujson.Object, inside, key string) (*hujson.Object, error) {
	value, err := e.container(parent, inside, key, map[string]any{})
	if err != nil {
		return nil, err
	}
	if object, ok := value.Value.(*hujson.Object); ok {
		return object, nil
	}
	return nil, fmt.Errorf("%s has an unexpected format; open the settings of Windows Terminal, save them once, and run this command again", key)
}

func (e *terminalEditor) array(parent *hujson.Object, inside, key string) (*hujson.Array, error) {
	value, err := e.container(parent, inside, key, []any{})
	if err != nil {
		return nil, err
	}
	if array, ok := value.Value.(*hujson.Array); ok {
		return array, nil
	}
	return nil, fmt.Errorf("%s is not a list", key)
}

func (e *terminalEditor) container(parent *hujson.Object, inside, key string, empty any) (*hujson.Value, error) {
	if value := jsonMember(parent, key); value != nil {
		return value, nil
	}
	change, indent := terminalChange{Section: "settings", Key: []string{key}}, ""
	if inside != "" {
		change.Key, indent = []string{inside, key}, e.unit
	}
	added, err := e.addMember(parent, key, empty, indent)
	if err != nil {
		return nil, err
	}
	change.New = rawJSON(added)
	e.file.changes = append(e.file.changes, change)
	return jsonMember(parent, key), nil
}

// mergeObject sets every wanted key and leaves the others alone. at says which
// item object belongs to.
func (e *terminalEditor) mergeObject(object *hujson.Object, wanted map[string]any, at terminalChange, indent string) error {
	for _, key := range keysInOrder(wanted) {
		change := at
		change.Key = append(slices.Clone(at.Key), key)
		current := jsonMember(object, key)
		if current == nil {
			added, err := e.addMember(object, key, wanted[key], indent)
			if err != nil {
				return err
			}
			change.New = rawJSON(added)
			e.file.changes = append(e.file.changes, change)
			continue
		}
		inner := indent + e.unit
		nested, isObject := current.Value.(*hujson.Object)
		if wantedObject, ok := wanted[key].(map[string]any); ok && isObject {
			if err := e.mergeObject(nested, wantedObject, change, inner); err != nil {
				return err
			}
			continue
		}
		value, err := e.value(wanted[key], inner)
		if err != nil {
			return err
		}
		if sameJSON(*current, value) {
			continue
		}
		if hasComment(*current) {
			return fmt.Errorf("%s has comments inside that would be lost; move them above it, or change it by hand", change)
		}
		old := rawJSON(*current)
		change.Old, change.New = &old, rawJSON(value)
		current.Value = value.Value
		e.file.changes = append(e.file.changes, change)
	}
	return nil
}

func (e *terminalEditor) mergeProfile(list *hujson.Array, wanted map[string]any) error {
	guid, name := textOf(wanted, "guid"), textOf(wanted, "name")
	source := textOf(wanted, "source")
	found := objectsWhere(list, func(profile *hujson.Object) bool {
		if guid != "" {
			return strings.EqualFold(jsonText(profile, "guid"), guid)
		}
		return jsonText(profile, "name") == name && (source == "" || jsonText(profile, "source") == source)
	})
	if guid == "" && len(found) == 0 {
		// A profile with the guid that DevEx would give was added by DevEx and
		// renamed since. Another one with that guid would break both.
		wanted = maps.Clone(wanted)
		wanted["guid"] = newProfileGUID(name, source)
		found = objectsWhere(list, func(profile *hujson.Object) bool {
			return strings.EqualFold(jsonText(profile, "guid"), textOf(wanted, "guid"))
		})
	}
	switch {
	case len(found) > 1:
		return fmt.Errorf("it has %d profiles called %s; add the guid of the one you mean", len(found), cmp.Or(name, guid))
	case len(found) == 1:
		if slices.Contains(e.merged, found[0]) {
			return fmt.Errorf("two entries of the configuration are about its profile %s; make them one", cmp.Or(name, guid))
		}
		e.merged = append(e.merged, found[0])
		at := terminalChange{Section: "profiles", GUID: jsonText(found[0], "guid"), Name: jsonText(found[0], "name")}
		if at.GUID == "" {
			at.Source = jsonText(found[0], "source")
		}
		return e.mergeObject(found[0], wanted, at, strings.Repeat(e.unit, 3))
	case name == "":
		return fmt.Errorf("it has no profile with the guid %s; add a name to create one", guid)
	}
	if err := e.add(list, wanted, terminalChange{Section: "profiles", GUID: textOf(wanted, "guid"), Name: name}, e.unit+e.unit); err != nil {
		return err
	}
	added, _ := list.Elements[len(list.Elements)-1].Value.(*hujson.Object)
	e.merged = append(e.merged, added)
	return nil
}

func objectsWhere(list *hujson.Array, matches func(*hujson.Object) bool) []*hujson.Object {
	var found []*hujson.Object
	for _, element := range list.Elements {
		if object, ok := element.Value.(*hujson.Object); ok && matches(object) {
			found = append(found, object)
		}
	}
	return found
}

func (e *terminalEditor) mergeScheme(schemes *hujson.Array, wanted map[string]any) error {
	at := terminalChange{Section: "schemes", Name: textOf(wanted, "name")}
	found := at.find(schemes)
	if len(found) > 1 {
		return fmt.Errorf("it has %d color schemes called %s; remove the extra ones first", len(found), at.Name)
	}
	if len(found) == 1 {
		scheme, _ := schemes.Elements[found[0]].Value.(*hujson.Object)
		return e.mergeObject(scheme, withAliases(scheme, wanted), at, e.unit+e.unit)
	}
	for _, color := range terminalSchemeColors {
		if _, ok := wanted[color]; !ok {
			return fmt.Errorf("the new color scheme %s has no %s; a new scheme needs %s", at.Name, color, strings.Join(terminalSchemeColors, ", "))
		}
	}
	return e.add(schemes, wanted, at, e.unit)
}

func (e *terminalEditor) add(list *hujson.Array, wanted map[string]any, change terminalChange, indent string) error {
	added, err := e.addElement(list, wanted, indent)
	if err != nil {
		return err
	}
	change.New = rawJSON(added)
	e.file.changes = append(e.file.changes, change)
	return nil
}

// withAliases also sets magenta in a scheme that has it. Windows Terminal reads
// it as another name for purple, and it can win from purple.
func withAliases(scheme *hujson.Object, wanted map[string]any) map[string]any {
	wanted = maps.Clone(wanted)
	for name, alias := range map[string]string{"purple": "magenta", "brightPurple": "brightMagenta"} {
		color, ok := wanted[name]
		if !ok || jsonMember(scheme, alias) == nil {
			continue
		}
		wanted[alias] = color
		if jsonMember(scheme, name) == nil {
			delete(wanted, name)
		}
	}
	return wanted
}

// find returns the indexes of the items that c can be about.
func (c terminalChange) find(list *hujson.Array) []int {
	var found []int
	for i, element := range list.Elements {
		item, ok := element.Value.(*hujson.Object)
		if !ok {
			continue
		}
		same := jsonText(item, "name") == c.Name && jsonText(item, "source") == c.Source
		if c.GUID != "" {
			same = strings.EqualFold(jsonText(item, "guid"), c.GUID)
		}
		if same {
			found = append(found, i)
		}
	}
	return found
}

func (p terminalPlan) print() {
	if p.restore != "" {
		fmt.Printf("Restoring Windows Terminal settings from: %s\n", p.source)
	} else {
		fmt.Printf("Windows Terminal configuration: %s\n", p.source)
	}
	for _, file := range p.files {
		fmt.Printf("\n%s: %s\n", file.title, file.path)
		for _, change := range file.changes {
			fmt.Printf("  • %s: %s\n", change, change.describe())
		}
		for _, skipped := range file.skipped {
			fmt.Printf("  ⚠ %s\n", skipped)
		}
		if !file.changed() {
			fmt.Println("  ✓ Nothing to change")
		}
	}
}

func (c terminalChange) describe() string {
	old, next := "(not set)", c.shown(c.New)
	if c.Old != nil {
		old = c.shown(*c.Old)
	}
	if len(c.Key) == 0 && c.Old == nil {
		return "add " + next
	}
	if c.New == "" {
		next = "(removed)"
	}
	return old + " → " + next
}

// shown returns the value on one line. The values of environment variables are
// hidden, because they can be passwords or tokens.
func (c terminalChange) shown(raw string) string {
	value, err := hujson.Parse([]byte(raw))
	if err != nil {
		return raw
	}
	value.Minimize()
	if slices.Contains(c.Key, "environment") {
		hideValues(&value)
	} else if item, ok := value.Value.(*hujson.Object); ok {
		if environment := jsonMember(item, "environment"); environment != nil {
			hideValues(environment)
		}
	}
	return value.String()
}

func hideValues(value *hujson.Value) {
	if object, ok := value.Value.(*hujson.Object); ok {
		for i := range object.Members {
			hideValues(&object.Members[i].Value)
		}
		return
	}
	value.Value = hujson.String("(hidden)")
}

func (p terminalPlan) results() []sdk.Result {
	results := make([]sdk.Result, 0, len(p.files))
	for _, file := range p.files {
		result := sdk.Result{Item: file.title, Status: sdk.StatusAlreadyInstalled}
		if file.changed() {
			result.Status = sdk.StatusPlanned
		} else if len(file.skipped) > 0 {
			result.Status, result.Error = sdk.StatusSkipped, strings.Join(file.skipped, "; ")
		}
		results = append(results, result)
	}
	return results
}

func (p terminalPlan) apply() ([]sdk.Result, error) {
	record := terminalRecord{windowsRecordHead: windowsRecordHead{Version: 1, Command: terminalCommand}}
	for _, file := range p.files {
		if file.changed() {
			record.Files = append(record.Files, terminalFileRecord{Path: file.path, Changes: file.changes})
		}
	}
	// Write the record first, so no change is made that can't be undone.
	recordPath := ""
	if p.restore == "" {
		var err error
		if recordPath, err = newWindowsRecord(p.paths, terminalCommand, record); err != nil {
			return nil, err
		}
	}
	fmt.Println()
	record.Files = nil
	results := make([]sdk.Result, 0, len(p.files))
	for _, file := range p.files {
		if !file.changed() {
			fmt.Printf("✓ %s already matches\n", file.title)
			results = append(results, terminalPlan{files: []terminalFile{file}}.results()...)
			continue
		}
		changes, err := file.save()
		if err != nil {
			fmt.Printf("✗ %s was not changed: %v\n", file.title, err)
			results = append(results, sdk.Result{Item: file.title, Status: sdk.StatusFailed, Error: err.Error()})
			continue
		}
		if len(changes) == 0 {
			fmt.Printf("✓ %s uses the same file, which is already updated\n", file.title)
			results = append(results, sdk.Result{Item: file.title, Status: sdk.StatusAlreadyInstalled})
			continue
		}
		saved, _ := changes[0].Detail["backup"].(string)
		record.Files = append(record.Files, terminalFileRecord{Path: file.path, Backup: saved, Changes: file.changes})
		fmt.Printf("✓ %s updated\n", file.title)
		results = append(results, sdk.Result{Item: file.title, Status: sdk.StatusInstalled, Changes: changes})
	}
	return results, finishWindowsRecord(recordPath, terminalCommand, record, len(record.Files) == 0, false)
}

// save writes the new content, after a copy of the old content was saved next
// to it. It changes nothing when that copy can't be written or the file is no
// longer what DevEx read. No changes mean that the file already has the new
// content, because two versions can share one file through a link.
func (f terminalFile) save() ([]sdk.Change, error) {
	current := true
	changes, err := settingsfile.Edit(f.path, func(old string) string {
		if current = old == string(f.old) || old == string(f.edited); !current {
			return old
		}
		return string(f.edited)
	})
	if err != nil {
		return nil, err
	}
	if !current {
		return nil, errors.New("another program changed the file at the same time; run the command again")
	}
	return changes, nil
}

func (r terminalRecord) changesTo(path string) []terminalChange {
	for _, file := range r.Files {
		if strings.EqualFold(file.Path, path) {
			return file.Changes
		}
	}
	return nil
}

// readTerminalRecord refuses a record about any file that is not one of the
// known settings files.
func readTerminalRecord(path string, known []terminalFile) (terminalRecord, error) {
	var record terminalRecord
	if err := readWindowsRecord(path, terminalCommand, &record, &record.windowsRecordHead); err != nil {
		return record, err
	}
	for _, file := range record.Files {
		if !slices.ContainsFunc(known, func(k terminalFile) bool { return strings.EqualFold(k.path, file.Path) }) {
			return record, fmt.Errorf("%s is about %s, which is not a settings file of Windows Terminal for this user", path, file.Path)
		}
		for _, change := range file.Changes {
			if !change.valid() {
				return record, fmt.Errorf("%s is not a DevEx terminal record: bad change %s", path, change)
			}
		}
	}
	return record, nil
}

func (c terminalChange) valid() bool {
	if _, err := hujson.Parse([]byte(c.New)); err != nil {
		return false
	}
	if c.Old != nil {
		if _, err := hujson.Parse([]byte(*c.Old)); err != nil {
			return false
		}
	}
	switch c.Section {
	case "settings":
		return slices.Contains([]string{"profiles {}", "profiles defaults {}", "profiles list []", "schemes []"}, strings.Join(append(slices.Clone(c.Key), c.New), " "))
	case "defaults":
		return len(c.Key) > 0
	case "profiles", "schemes":
		return c.GUID != "" || c.Name != ""
	}
	return false
}

// undo takes back the recorded changes that are still in the file. A value that
// was changed again since then is left alone.
func (f *terminalFile) undo(root *hujson.Object, changes []terminalChange) {
	for _, change := range slices.Backward(changes) {
		done, problem := change.undo(root)
		switch {
		case problem != "":
			f.skipped = append(f.skipped, fmt.Sprintf("%s: %s", change, problem))
		case done:
			undone := change
			undone.New, undone.Old = "", &change.New
			if change.Old != nil {
				undone.New = *change.Old
			}
			f.changes = append(f.changes, undone)
		}
	}
}

const (
	changedSince = "it was changed since DevEx set it, so it stays"
	editedSince  = "it was changed since DevEx added it, so it stays"
)

// undo reports whether it changed something, or why it left the value alone.
func (c terminalChange) undo(root *hujson.Object) (done bool, problem string) {
	place, problem := c.place(root)
	if place.item == nil {
		return false, problem // the item is gone, and the value with it
	}
	if len(c.Key) == 0 {
		if !c.untouched(place.item) {
			return false, editedSince
		}
		removeElement(place.list, place.index)
		return true, ""
	}
	parent := place.item
	for _, key := range c.Key[:len(c.Key)-1] {
		value := jsonMember(parent, key)
		if value == nil {
			return false, ""
		}
		next, ok := value.Value.(*hujson.Object)
		if !ok {
			return false, changedSince
		}
		parent = next
	}
	i := memberIndex(parent, c.Key[len(c.Key)-1])
	switch {
	case i >= 0:
		return c.undoMember(parent, i)
	case c.Old != nil:
		return false, "it was removed since DevEx set it, so it stays removed"
	}
	return false, ""
}

func (c terminalChange) undoMember(parent *hujson.Object, i int) (done bool, problem string) {
	current := &parent.Members[i].Value
	if c.Old != nil && sameJSON(*current, parsed(*c.Old)) {
		return false, ""
	}
	if !sameJSON(*current, parsed(c.New)) || hasComment(*current) {
		if c.Section == "settings" {
			return false, "" // it holds other settings by now
		}
		return false, changedSince
	}
	if c.Old == nil {
		if commentAtColon(parent.Members[i]) {
			return false, "it has a comment now, so it stays"
		}
		removeMember(parent, i)
	} else {
		current.Value = parsed(*c.Old).Value
	}
	return true, ""
}

// parsed is for text that valid already parsed.
func parsed(raw string) hujson.Value {
	value, _ := hujson.Parse([]byte(raw))
	return value
}

// terminalPlace is an object in the file, and where it is when it is in a list.
type terminalPlace struct {
	item  *hujson.Object
	list  *hujson.Array
	index int
}

// place returns the object that c is about, or why it can't tell which one.
func (c terminalChange) place(root *hujson.Object) (terminalPlace, string) {
	path := map[string][]string{"defaults": {"profiles", "defaults"}, "profiles": {"profiles", "list"}, "schemes": {"schemes"}}[c.Section]
	value := hujson.Value{Value: root}
	for _, key := range path {
		parent, ok := value.Value.(*hujson.Object)
		if !ok {
			return terminalPlace{}, ""
		}
		member := jsonMember(parent, key)
		if member == nil {
			return terminalPlace{}, ""
		}
		value = *member
	}
	if c.Section == "settings" || c.Section == "defaults" {
		item, _ := value.Value.(*hujson.Object)
		return terminalPlace{item: item}, ""
	}
	list, ok := value.Value.(*hujson.Array)
	if !ok {
		return terminalPlace{}, ""
	}
	found := c.find(list)
	switch len(found) {
	case 0:
		return terminalPlace{}, ""
	case 1:
		item, _ := list.Elements[found[0]].Value.(*hujson.Object)
		return terminalPlace{item: item, list: list, index: found[0]}, ""
	}
	return terminalPlace{}, fmt.Sprintf("there are %d with this name now, so all stay", len(found))
}

// untouched reports whether an added item is still what DevEx made of it.
func (c terminalChange) untouched(item *hujson.Object) bool {
	value := hujson.Value{Value: item}
	return sameJSON(value, parsed(c.New)) && !hasComment(value)
}
