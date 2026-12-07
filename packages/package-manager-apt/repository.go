package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

const settingsSourceOwner = "_settings"

// APTPin configures an APT preferences pin in /etc/apt/preferences.d/<name>.
type APTPin struct {
	Package  string `json:"package,omitempty" devex:"description=Package pattern to pin (defaults to *)"`
	Origin   string `json:"origin,omitempty" devex:"description=Repository origin hostname to pin"`
	Release  string `json:"release,omitempty" devex:"description=APT release pin specification"`
	Priority int    `json:"priority" devex:"required,description=APT pin priority"`
}

// APTSource declares a third-party APT repository written in deb822 format.
type APTSource struct {
	Name           string   `json:"name" devex:"required,description=Base file name for source and keyring files"`
	URI            string   `json:"uri" devex:"required,source=repository,description=APT repository URI"`
	Suites         []string `json:"suites" devex:"required,description=Distribution suites for this repository"`
	Components     []string `json:"components,omitempty" devex:"description=Repository components such as main"`
	Arch           []string `json:"arch,omitempty" devex:"description=Target dpkg architectures (defaults to host dpkg architecture)"`
	KeyURL         string   `json:"key_url" devex:"required,source=key,description=HTTPS URL of the repository signing key"`
	KeyFingerprint string   `json:"key_fingerprint" devex:"required,description=40-character hexadecimal primary GPG key fingerprint"`
	Pin            *APTPin  `json:"pin,omitempty" devex:"description=Optional APT preferences pin"`
}

func (a *APTInstaller) aptEtcRoot() string {
	if strings.TrimSpace(a.aptEtcDir) != "" {
		return filepath.Clean(a.aptEtcDir)
	}
	return "/etc/apt"
}

func (a *APTInstaller) sourcesDir() string {
	return filepath.Join(a.aptEtcRoot(), "sources.list.d")
}

func (a *APTInstaller) sourcesListPath() string {
	return filepath.Join(a.aptEtcRoot(), "sources.list")
}

func (a *APTInstaller) keyringsDir() string {
	return filepath.Join(a.aptEtcRoot(), "keyrings")
}

func (a *APTInstaller) preferencesDir() string {
	return filepath.Join(a.aptEtcRoot(), "preferences.d")
}

func (a *APTInstaller) sourceFilePath(name string) string {
	return filepath.Join(a.sourcesDir(), name+".sources")
}

func (a *APTInstaller) keyringFilePath(name string) string {
	return filepath.Join(a.keyringsDir(), name+".gpg")
}

func (a *APTInstaller) pinFilePath(name string) string {
	return filepath.Join(a.preferencesDir(), name)
}

func dpkgArch(arch string) string {
	switch strings.ToLower(strings.TrimSpace(arch)) {
	case "", "amd64", "x86_64":
		if strings.TrimSpace(arch) == "" {
			return dpkgArch(runtime.GOARCH)
		}
		return "amd64"
	case "arm64", "aarch64":
		return "arm64"
	case "arm", "armhf":
		return "armhf"
	case "386", "i386", "x86":
		return "i386"
	default:
		return strings.ToLower(strings.TrimSpace(arch))
	}
}

func defaultHostArch(cc *sdk.CommandContext) string {
	if cc != nil && strings.TrimSpace(cc.Environment.Arch) != "" {
		return dpkgArch(cc.Environment.Arch)
	}
	return dpkgArch(runtime.GOARCH)
}

func renderDeb822Source(src APTSource, keyPath, defaultArch string) string {
	archs := src.Arch
	if len(archs) == 0 {
		archs = []string{defaultArch}
	}
	var b strings.Builder
	b.WriteString("Types: deb\n")
	fmt.Fprintf(&b, "URIs: %s\n", src.URI)
	fmt.Fprintf(&b, "Suites: %s\n", strings.Join(src.Suites, " "))
	if len(src.Components) > 0 {
		fmt.Fprintf(&b, "Components: %s\n", strings.Join(src.Components, " "))
	}
	fmt.Fprintf(&b, "Architectures: %s\n", strings.Join(archs, " "))
	fmt.Fprintf(&b, "Signed-By: %s\n", keyPath)
	return b.String()
}

func renderAPTPin(pin APTPin) string {
	pkg := strings.TrimSpace(pin.Package)
	if pkg == "" {
		pkg = "*"
	}
	var pinLine string
	if origin := strings.TrimSpace(pin.Origin); origin != "" {
		pinLine = "origin " + origin
	} else {
		pinLine = "release " + strings.TrimSpace(pin.Release)
	}
	return fmt.Sprintf("Package: %s\nPin: %s\nPin-Priority: %d\n", pkg, pinLine, pin.Priority)
}

func normalizeRepoURI(raw string) string {
	trimmed := strings.TrimSpace(raw)
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return strings.TrimRight(strings.ToLower(trimmed), "/")
	}
	parsed.Scheme = strings.ToLower(parsed.Scheme)
	parsed.Host = strings.ToLower(parsed.Host)
	parsed.Path = strings.TrimRight(parsed.Path, "/")
	return parsed.String()
}

// extractURIsFromListContent extracts active repository URIs from one-line .list syntax.
func extractURIsFromListContent(content string) []string {
	var uris []string
	for _, rawLine := range strings.Split(content, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if hashIdx := strings.Index(line, "#"); hashIdx >= 0 {
			line = strings.TrimSpace(line[:hashIdx])
		}
		if !strings.HasPrefix(line, "deb ") && !strings.HasPrefix(line, "deb\t") &&
			!strings.HasPrefix(line, "deb-src ") && !strings.HasPrefix(line, "deb-src\t") {
			continue
		}
		// Strip the leading type token ("deb" or "deb-src").
		rest := strings.TrimSpace(line[strings.IndexAny(line, " \t"):])
		// Skip optional bracketed options: [arch=amd64 signed-by=...].
		if strings.HasPrefix(rest, "[") {
			end := strings.Index(rest, "]")
			if end < 0 {
				continue
			}
			rest = strings.TrimSpace(rest[end+1:])
		}
		fields := strings.Fields(rest)
		if len(fields) > 0 {
			uris = append(uris, fields[0])
		}
	}
	return uris
}

// extractURIsFromDeb822Content extracts active repository URIs from deb822 .sources syntax.
func extractURIsFromDeb822Content(content string) []string {
	var uris []string
	stanzas := splitDeb822Stanzas(content)
	for _, stanza := range stanzas {
		if strings.EqualFold(strings.TrimSpace(stanza["enabled"]), "no") {
			continue
		}
		uris = append(uris, strings.Fields(stanza["uris"])...)
	}
	return uris
}

func splitDeb822Stanzas(content string) []map[string]string {
	var stanzas []map[string]string
	current := make(map[string]string)
	lastKey := ""
	flush := func() {
		if len(current) > 0 {
			stanzas = append(stanzas, current)
			current = make(map[string]string)
		}
		lastKey = ""
	}
	for _, rawLine := range strings.Split(content, "\n") {
		line := strings.TrimRight(rawLine, "\r")
		if strings.TrimSpace(line) == "" {
			flush()
			continue
		}
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		if (strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t")) && lastKey != "" {
			current[lastKey] = current[lastKey] + " " + strings.TrimSpace(line)
			continue
		}
		key, val, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		lastKey = strings.ToLower(strings.TrimSpace(key))
		if existing := current[lastKey]; existing != "" {
			current[lastKey] = existing + " " + strings.TrimSpace(val)
		} else {
			current[lastKey] = strings.TrimSpace(val)
		}
	}
	flush()
	return stanzas
}

// findPreExistingSourceForURI scans /etc/apt/sources.list and /etc/apt/sources.list.d/*.{list,sources}
// for an active entry with the same normalized URI in a file not owned by DevEx.
func (a *APTInstaller) findPreExistingSourceForURI(targetURI string, st *ownershipState) (string, bool) {
	want := normalizeRepoURI(targetURI)
	checkFile := func(path string, deb822 bool) bool {
		if st.isOwned(path) {
			return false
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return false
		}
		var uris []string
		if deb822 {
			uris = extractURIsFromDeb822Content(string(data))
		} else {
			uris = extractURIsFromListContent(string(data))
		}
		for _, u := range uris {
			if normalizeRepoURI(u) == want {
				return true
			}
		}
		return false
	}

	if listPath := a.sourcesListPath(); checkFile(listPath, false) {
		return listPath, true
	}
	entries, err := os.ReadDir(a.sourcesDir())
	if err != nil {
		return "", false
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		fullPath := filepath.Join(a.sourcesDir(), name)
		switch {
		case strings.HasSuffix(name, ".list"):
			if checkFile(fullPath, false) {
				return fullPath, true
			}
		case strings.HasSuffix(name, ".sources"):
			if checkFile(fullPath, true) {
				return fullPath, true
			}
		}
	}
	return "", false
}

// anyRemainingSourceReferencesKey reports whether sources.list or any remaining
// .list or .sources file in sources.list.d references keyPath. An unreadable
// file conservatively counts as a reference so the keyring is kept.
func (a *APTInstaller) anyRemainingSourceReferencesKey(keyPath string) bool {
	cleanedKey := filepath.Clean(keyPath)
	references := func(path string) bool {
		content, err := os.ReadFile(path)
		if err != nil {
			return !errors.Is(err, os.ErrNotExist)
		}
		return strings.Contains(string(content), cleanedKey)
	}
	if references(a.sourcesListPath()) {
		return true
	}
	entries, err := os.ReadDir(a.sourcesDir())
	if err != nil {
		return !errors.Is(err, os.ErrNotExist)
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasSuffix(name, ".list") && !strings.HasSuffix(name, ".sources") {
			continue
		}
		if references(filepath.Join(a.sourcesDir(), name)) {
			return true
		}
	}
	return false
}

func (a *APTInstaller) installSystemFile(ctx context.Context, destPath string, data []byte) error {
	if err := a.validateFilePath(destPath); err != nil {
		return fmt.Errorf("invalid destination file path %s: %w", destPath, err)
	}
	tmp, err := os.CreateTemp("", "devex-apt-*.tmp")
	if err != nil {
		return fmt.Errorf("create temporary file for %s: %w", destPath, err)
	}
	tmpPath := tmp.Name()
	defer func() {
		if removeErr := os.Remove(tmpPath); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			a.getLogger().Warning("Failed to remove temporary file %s: %v", tmpPath, removeErr)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temporary file for %s: %w", destPath, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temporary file for %s: %w", destPath, err)
	}
	if err := sdk.ExecCommandWithContext(ctx, NeedsElevation(destPath), "install", "-D", "-m", "0644", tmpPath, destPath); err != nil {
		return fmt.Errorf("install file %s: %w", destPath, err)
	}
	return nil
}

func (a *APTInstaller) removeSystemFile(ctx context.Context, destPath string) error {
	if err := a.validateFilePath(destPath); err != nil {
		return fmt.Errorf("invalid file path %s: %w", destPath, err)
	}
	if err := sdk.ExecCommandWithContext(ctx, NeedsElevation(destPath), "rm", "-f", "--", destPath); err != nil {
		return fmt.Errorf("remove file %s: %w", destPath, err)
	}
	return nil
}

// applySource installs a single APTSource (keyring, deb822 .sources, optional pin)
// idempotently while respecting pre-existing user files (#705) and recording ownership.
func (a *APTInstaller) applySource(ctx context.Context, cc *sdk.CommandContext, owner string, src APTSource, st *ownershipState) (changes []sdk.Change, modified bool, stateDirty bool, err error) {
	sourcePath := a.sourceFilePath(src.Name)
	keyPath := a.keyringFilePath(src.Name)

	// #705: if an unowned file already configures this URI, write nothing.
	if existingPath, found := a.findPreExistingSourceForURI(src.URI, st); found {
		a.getLogger().Printf("Skipping APT source %s: URI %s already configured in %s\n", src.Name, src.URI, existingPath)
		return []sdk.Change{{
			Kind:   "apt-source",
			Action: "skipped",
			Name:   sourcePath,
			Detail: map[string]any{"reason": "pre-existing", "existing_path": existingPath},
		}}, false, false, nil
	}

	// #705: if target .sources already exists and DevEx does not own it, leave it alone.
	if _, statErr := os.Lstat(sourcePath); statErr == nil && !st.isOwned(sourcePath) {
		a.getLogger().Printf("Skipping APT source %s: %s already exists and is not managed by DevEx\n", src.Name, sourcePath)
		return []sdk.Change{{
			Kind:   "apt-source",
			Action: "skipped",
			Name:   sourcePath,
			Detail: map[string]any{"reason": "pre-existing"},
		}}, false, false, nil
	}

	// 1. Keyring.
	keyStatErr := func() error {
		_, e := os.Lstat(keyPath)
		return e
	}()
	keyExists := keyStatErr == nil
	keyAbsent := errors.Is(keyStatErr, os.ErrNotExist)
	keyOwned := st.isOwned(keyPath)

	switch {
	case keyExists && !keyOwned:
		// Pre-existing keyring not owned by DevEx: leave it alone and never record ownership.
		a.getLogger().Printf("Leaving pre-existing APT keyring %s unchanged\n", keyPath)
		changes = append(changes, sdk.Change{
			Kind:   "apt-keyring",
			Action: "skipped",
			Name:   keyPath,
			Detail: map[string]any{"reason": "pre-existing"},
		})
	case keyExists && keyOwned && keyringMatchesFingerprint(keyPath, src.KeyFingerprint):
		// Already present, DevEx-owned, and matches the pinned key.
		if st.record(keyPath, owner, "") {
			stateDirty = true
		}
	default:
		rawKey, dlErr := a.downloadAptKey(ctx, src.KeyURL)
		if dlErr != nil {
			return changes, modified, stateDirty, dlErr
		}
		pinnedBytes, pinErr := pinnedAptKey(rawKey, src.KeyFingerprint)
		if pinErr != nil {
			return changes, modified, stateDirty, fmt.Errorf("%s: %w", src.KeyURL, pinErr)
		}
		if installErr := a.installSystemFile(ctx, keyPath, pinnedBytes); installErr != nil {
			return changes, modified, stateDirty, installErr
		}
		digest := sha256Hex(pinnedBytes)
		action := "created"
		if !keyAbsent && keyOwned {
			action = "updated"
		}
		if keyAbsent || keyOwned {
			if st.record(keyPath, owner, digest) {
				stateDirty = true
			}
		}
		changes = append(changes, sdk.Change{Kind: "apt-keyring", Action: action, Name: keyPath})
		modified = true
	}

	// 2. Deb822 .sources file.
	renderedSource := renderDeb822Source(src, keyPath, defaultHostArch(cc))
	sourceBytes := []byte(renderedSource)
	sourceOwned := st.isOwned(sourcePath)
	if sourceOwned {
		existing, readErr := os.ReadFile(sourcePath)
		if readErr == nil && string(existing) == renderedSource {
			if st.record(sourcePath, owner, sha256Hex(sourceBytes)) {
				stateDirty = true
			}
		} else {
			if installErr := a.installSystemFile(ctx, sourcePath, sourceBytes); installErr != nil {
				return changes, modified, stateDirty, installErr
			}
			if st.record(sourcePath, owner, sha256Hex(sourceBytes)) {
				stateDirty = true
			}
			changes = append(changes, sdk.Change{Kind: "apt-source", Action: "updated", Name: sourcePath})
			modified = true
		}
	} else {
		if installErr := a.installSystemFile(ctx, sourcePath, sourceBytes); installErr != nil {
			return changes, modified, stateDirty, installErr
		}
		if st.record(sourcePath, owner, sha256Hex(sourceBytes)) {
			stateDirty = true
		}
		changes = append(changes, sdk.Change{Kind: "apt-source", Action: "created", Name: sourcePath})
		modified = true
	}

	// 3. Optional APT preferences pin.
	if src.Pin != nil {
		pinPath := a.pinFilePath(src.Name)
		renderedPin := renderAPTPin(*src.Pin)
		pinBytes := []byte(renderedPin)
		_, pinStatErr := os.Lstat(pinPath)
		pinExists := pinStatErr == nil
		pinOwned := st.isOwned(pinPath)

		switch {
		case pinExists && !pinOwned:
			changes = append(changes, sdk.Change{
				Kind:   "apt-pin",
				Action: "skipped",
				Name:   pinPath,
				Detail: map[string]any{"reason": "pre-existing"},
			})
		case pinExists && pinOwned:
			existing, readErr := os.ReadFile(pinPath)
			if readErr == nil && string(existing) == renderedPin {
				if st.record(pinPath, owner, sha256Hex(pinBytes)) {
					stateDirty = true
				}
			} else {
				if installErr := a.installSystemFile(ctx, pinPath, pinBytes); installErr != nil {
					return changes, modified, stateDirty, installErr
				}
				if st.record(pinPath, owner, sha256Hex(pinBytes)) {
					stateDirty = true
				}
				changes = append(changes, sdk.Change{Kind: "apt-pin", Action: "updated", Name: pinPath})
				modified = true
			}
		default:
			if installErr := a.installSystemFile(ctx, pinPath, pinBytes); installErr != nil {
				return changes, modified, stateDirty, installErr
			}
			if st.record(pinPath, owner, sha256Hex(pinBytes)) {
				stateDirty = true
			}
			changes = append(changes, sdk.Change{Kind: "apt-pin", Action: "created", Name: pinPath})
			modified = true
		}
	}

	return changes, modified, stateDirty, nil
}

// removeOwnedSourceFile drops owner from path in st and removes path only when
// no owners remain and the file's content hash still matches the recorded hash.
func (a *APTInstaller) removeOwnedSourceFile(ctx context.Context, path, kind, owner string, st *ownershipState, checkKeyRefs bool) (change *sdk.Change, stateDirty bool, err error) {
	wasOwner, remaining, entry := st.dropOwner(path, owner)
	if !wasOwner {
		return nil, false, nil
	}
	stateDirty = true
	if remaining > 0 {
		a.getLogger().Printf("Keeping shared %s %s (%d remaining owner(s))\n", kind, path, remaining)
		return nil, stateDirty, nil
	}
	if checkKeyRefs && a.anyRemainingSourceReferencesKey(path) {
		a.getLogger().Printf("Keeping %s %s: still referenced by a remaining APT source file\n", kind, path)
		return nil, stateDirty, nil
	}
	content, readErr := os.ReadFile(path)
	if errors.Is(readErr, os.ErrNotExist) {
		return nil, stateDirty, nil
	}
	if readErr != nil {
		return nil, stateDirty, fmt.Errorf("read %s %s: %w", kind, path, readErr)
	}
	if entry.SHA256 != "" && sha256Hex(content) != entry.SHA256 {
		a.getLogger().Warning("Leaving %s %s unchanged because its contents were modified", kind, path)
		return nil, stateDirty, nil
	}
	if rmErr := a.removeSystemFile(ctx, path); rmErr != nil {
		return nil, stateDirty, rmErr
	}
	return &sdk.Change{Kind: kind, Action: "removed", Name: path}, stateDirty, nil
}

// removeSourcesForItem drops ownership and removes unshared, unchanged DevEx-owned
// source, pin, and keyring files for item.
func (a *APTInstaller) removeSourcesForItem(ctx context.Context, owner string, sources []APTSource, st *ownershipState) (changes []sdk.Change, stateDirty bool, err error) {
	var errs []error
	for _, src := range sources {
		if err := validateSourceName(src.Name); err != nil {
			errs = append(errs, err)
			continue
		}
		sourcePath := a.sourceFilePath(src.Name)
		if ch, dirty, rmErr := a.removeOwnedSourceFile(ctx, sourcePath, "apt-source", owner, st, false); rmErr != nil {
			errs = append(errs, rmErr)
		} else {
			if dirty {
				stateDirty = true
			}
			if ch != nil {
				changes = append(changes, *ch)
			}
		}

		pinPath := a.pinFilePath(src.Name)
		if src.Pin != nil || st.isOwned(pinPath) {
			if ch, dirty, rmErr := a.removeOwnedSourceFile(ctx, pinPath, "apt-pin", owner, st, false); rmErr != nil {
				errs = append(errs, rmErr)
			} else {
				if dirty {
					stateDirty = true
				}
				if ch != nil {
					changes = append(changes, *ch)
				}
			}
		}

		keyPath := a.keyringFilePath(src.Name)
		if ch, dirty, rmErr := a.removeOwnedSourceFile(ctx, keyPath, "apt-keyring", owner, st, true); rmErr != nil {
			errs = append(errs, rmErr)
		} else {
			if dirty {
				stateDirty = true
			}
			if ch != nil {
				changes = append(changes, *ch)
			}
		}
	}
	return changes, stateDirty, errors.Join(errs...)
}

func (a *APTInstaller) plannedSourceChanges(sources []APTSource, action string) []sdk.Change {
	var changes []sdk.Change
	for _, src := range sources {
		changes = append(changes,
			sdk.Change{Kind: "apt-keyring", Action: action, Name: a.keyringFilePath(src.Name)},
			sdk.Change{Kind: "apt-source", Action: action, Name: a.sourceFilePath(src.Name)},
		)
		if src.Pin != nil {
			changes = append(changes, sdk.Change{Kind: "apt-pin", Action: action, Name: a.pinFilePath(src.Name)})
		}
	}
	return changes
}

// handleAddRepository applies item and settings deb822 sources and runs apt-get update once when needed.
func (a *APTInstaller) handleAddRepository(ctx context.Context, cc *sdk.CommandContext, items []APTItem, settings APTSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	getOpts, err := validateGetOptions(settings.GetOptions)
	if err != nil {
		return nil, err
	}
	maxAge, err := parseListsMaxAge(settings.ListsMaxAge)
	if err != nil {
		return nil, err
	}
	totalSources := len(settings.Sources)
	for _, src := range settings.Sources {
		if err := a.validateAPTSource(src); err != nil {
			return nil, fmt.Errorf("repository validation failed: %w", err)
		}
	}
	for _, item := range items {
		totalSources += len(item.Sources)
		for _, src := range item.Sources {
			if err := a.validateAPTSource(src); err != nil {
				return nil, fmt.Errorf("repository validation failed: %w", err)
			}
		}
	}
	if totalSources == 0 {
		return nil, fmt.Errorf("add-repository requires at least one source in items or settings.sources")
	}

	if cc.Options.DryRun {
		var results []sdk.Result
		if len(settings.Sources) > 0 && len(items) == 0 {
			results = append(results, sdk.Result{
				Item:    settingsSourceOwner,
				Status:  sdk.StatusPlanned,
				Changes: a.plannedSourceChanges(settings.Sources, "create"),
			})
			return results, nil
		}
		for _, item := range items {
			results = append(results, sdk.Result{
				Item:    item.itemID(),
				Status:  sdk.StatusPlanned,
				Changes: a.plannedSourceChanges(item.Sources, "create"),
			})
		}
		return results, nil
	}

	if err := a.checkAvailable(); err != nil {
		return nil, err
	}

	st, err := a.loadOwnership()
	if err != nil {
		return nil, err
	}

	sourcesChanged := false
	stateDirty := false
	var settingsChanges []sdk.Change
	for _, src := range settings.Sources {
		ch, mod, dirty, applyErr := a.applySource(ctx, cc, settingsSourceOwner, src, st)
		if dirty {
			stateDirty = true
		}
		if mod {
			sourcesChanged = true
		}
		settingsChanges = append(settingsChanges, ch...)
		if applyErr != nil {
			if stateDirty {
				_ = a.saveOwnership(st)
			}
			return nil, fmt.Errorf("apply settings source %s: %w", src.Name, applyErr)
		}
	}

	results := make([]sdk.Result, 0, max(len(items), 1))
	for _, item := range items {
		id := item.itemID()
		var itemChanges []sdk.Change
		var itemErr error
		allSkipped := len(item.Sources) > 0
		for _, src := range item.Sources {
			ch, mod, dirty, applyErr := a.applySource(ctx, cc, id, src, st)
			if dirty {
				stateDirty = true
			}
			if mod {
				sourcesChanged = true
			}
			itemChanges = append(itemChanges, ch...)
			for _, c := range ch {
				if c.Action != "skipped" {
					allSkipped = false
				}
			}
			if applyErr != nil {
				itemErr = fmt.Errorf("apply source %s: %w", src.Name, applyErr)
				break
			}
		}
		if itemErr != nil {
			results = append(results, sdk.Result{
				Item:    id,
				Status:  sdk.StatusFailed,
				Changes: itemChanges,
				Error:   itemErr.Error(),
			})
			continue
		}
		status := sdk.StatusInstalled
		if allSkipped && len(itemChanges) > 0 {
			status = sdk.StatusSkipped
		}
		results = append(results, sdk.Result{
			Item:    id,
			Status:  status,
			Changes: itemChanges,
		})
	}

	if stateDirty {
		if err := a.saveOwnership(st); err != nil {
			return results, err
		}
	}

	if len(items) == 0 && len(settings.Sources) > 0 {
		results = append(results, sdk.Result{
			Item:    settingsSourceOwner,
			Status:  sdk.StatusInstalled,
			Changes: settingsChanges,
		})
	}

	if err := a.ensureListsFresh(ctx, cc, settings, getOpts, maxAge, sourcesChanged); err != nil {
		return results, err
	}

	return results, nil
}

// handleRemoveRepository removes DevEx-owned sources, pins, and unused keyrings for items or settings.
func (a *APTInstaller) handleRemoveRepository(ctx context.Context, cc *sdk.CommandContext, items []APTItem, settings APTSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	getOpts, err := validateGetOptions(settings.GetOptions)
	if err != nil {
		return nil, err
	}
	totalSources := len(settings.Sources)
	for _, src := range settings.Sources {
		if err := validateSourceName(src.Name); err != nil {
			return nil, fmt.Errorf("repository validation failed: %w", err)
		}
	}
	for _, item := range items {
		totalSources += len(item.Sources)
		for _, src := range item.Sources {
			if err := validateSourceName(src.Name); err != nil {
				return nil, fmt.Errorf("repository validation failed: %w", err)
			}
		}
	}
	if totalSources == 0 {
		return nil, fmt.Errorf("remove-repository requires at least one source in items or settings.sources")
	}

	if cc.Options.DryRun {
		var results []sdk.Result
		if len(items) == 0 {
			results = append(results, sdk.Result{
				Item:    settingsSourceOwner,
				Status:  sdk.StatusPlanned,
				Changes: a.plannedSourceChanges(settings.Sources, "remove"),
			})
			return results, nil
		}
		for _, item := range items {
			results = append(results, sdk.Result{
				Item:    item.itemID(),
				Status:  sdk.StatusPlanned,
				Changes: a.plannedSourceChanges(item.Sources, "remove"),
			})
		}
		return results, nil
	}

	if err := a.checkAvailable(); err != nil {
		return nil, err
	}

	st, err := a.loadOwnership()
	if err != nil {
		return nil, err
	}

	stateDirty := false
	anyRemoved := false
	results := make([]sdk.Result, 0, max(len(items), 1))

	if len(items) == 0 {
		ch, dirty, rmErr := a.removeSourcesForItem(ctx, settingsSourceOwner, settings.Sources, st)
		if dirty {
			stateDirty = true
		}
		if len(ch) > 0 {
			anyRemoved = true
		}
		res := sdk.Result{Item: settingsSourceOwner, Status: sdk.StatusRemoved, Changes: ch}
		if rmErr != nil {
			res.Status = sdk.StatusFailed
			res.Error = rmErr.Error()
		} else if len(ch) == 0 {
			res.Status = sdk.StatusNotInstalled
		}
		results = append(results, res)
	} else {
		for _, item := range items {
			id := item.itemID()
			ch, dirty, rmErr := a.removeSourcesForItem(ctx, id, item.Sources, st)
			if dirty {
				stateDirty = true
			}
			if len(ch) > 0 {
				anyRemoved = true
			}
			res := sdk.Result{Item: id, Status: sdk.StatusRemoved, Changes: ch}
			if rmErr != nil {
				res.Status = sdk.StatusFailed
				res.Error = rmErr.Error()
			} else if len(ch) == 0 {
				res.Status = sdk.StatusNotInstalled
			}
			results = append(results, res)
		}
	}

	if stateDirty {
		if err := a.saveOwnership(st); err != nil {
			return results, err
		}
	}
	if anyRemoved && !settings.SkipUpdate {
		updateArgs := append(append([]string{}, getOpts...), "update")
		if err := a.execMutation(ctx, cc, "update", updateArgs...); err != nil {
			a.getLogger().Warning("Failed to update package lists after removing repository: %v", err)
		}
	}
	return results, nil
}

// handleValidateRepository validates declared deb822 sources (if supplied) and host APT configuration.
func (a *APTInstaller) handleValidateRepository(ctx context.Context, _ *sdk.CommandContext, items []APTItem, settings APTSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	for _, src := range settings.Sources {
		if err := a.validateAPTSource(src); err != nil {
			return nil, fmt.Errorf("repository validation failed: %w", err)
		}
	}
	for _, item := range items {
		for _, src := range item.Sources {
			if err := a.validateAPTSource(src); err != nil {
				return nil, fmt.Errorf("repository validation failed: %w", err)
			}
		}
	}
	if err := a.checkAvailable(); err != nil {
		return nil, err
	}

	a.getLogger().Printf("Validating repository configurations\n")

	for _, item := range items {
		for _, src := range item.Sources {
			sourcePath := a.sourceFilePath(src.Name)
			keyPath := a.keyringFilePath(src.Name)
			if _, err := os.Stat(sourcePath); err != nil {
				return nil, fmt.Errorf("source file not found: %s", sourcePath)
			}
			if _, err := os.Stat(keyPath); err != nil {
				return nil, fmt.Errorf("GPG key file not found: %s", keyPath)
			}
			if !keyringMatchesFingerprint(keyPath, src.KeyFingerprint) {
				return nil, fmt.Errorf("GPG key at %s does not match pinned fingerprint %s", keyPath, normalizeFingerprint(src.KeyFingerprint))
			}
		}
	}

	if err := sdk.ExecCommandWithContext(ctx, false, "apt-get", "check"); err != nil {
		return nil, fmt.Errorf("APT configuration validation failed: %w", err)
	}

	output, err := sdk.ExecCommandOutputWithContext(ctx, "apt-get", "update")
	if err != nil {
		a.getLogger().Warning("Some repositories may have issues: %v", err)
		if strings.Contains(output, "NO_PUBKEY") {
			return nil, fmt.Errorf("missing GPG keys detected - some repositories cannot be validated")
		}
		if strings.Contains(output, "404") {
			return nil, fmt.Errorf("repository not found errors detected")
		}
		return nil, fmt.Errorf("repository validation failed: %w", err)
	}

	a.getLogger().Printf("Configured repositories:\n")
	if err := sdk.ExecCommandWithContext(ctx, false, "apt-cache", "policy"); err != nil {
		a.getLogger().Warning("Failed to list repository policies: %v", err)
	}

	a.getLogger().Success("All repositories validated successfully")
	if len(items) > 0 {
		results := make([]sdk.Result, 0, len(items))
		for _, item := range items {
			results = append(results, sdk.Result{Item: item.itemID(), Status: sdk.StatusInstalled})
		}
		return results, nil
	}
	return []sdk.Result{{Item: "apt", Status: sdk.StatusInstalled}}, nil
}
