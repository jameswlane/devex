package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

const (
	settingsSourceOwner = "_settings"
	suiteCodenameToken  = "{codename}"
)

// APTPin configures an APT preferences pin in /etc/apt/preferences.d/<name>.pref.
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
	Suites         []string `json:"suites" devex:"required,description=Distribution suites for this repository (supports {codename} resolved from /etc/os-release)"`
	Components     []string `json:"components,omitempty" devex:"description=Repository components such as main"`
	Arch           []string `json:"arch,omitempty" devex:"description=Target dpkg architectures (defaults to host dpkg architecture)"`
	KeyURL         string   `json:"key_url,omitempty" devex:"source=key,description=HTTPS URL of the repository signing key; set exactly one of key_url / key_data / key_file"`
	KeyData        string   `json:"key_data,omitempty" devex:"secret,description=The armored public signing key itself; for a vendor that publishes no address for it"`
	KeyFile        string   `json:"key_file,omitempty" devex:"description=Public signing key file; relative to the configuration folder that defines this source"`
	KeyFileRoot    string   `json:"key_file_root,omitempty" devex:"description=Set by DevEx: the configuration folder key_file is relative to"`
	KeyFingerprint string   `json:"key_fingerprint" devex:"required,description=40-character hexadecimal primary GPG key fingerprint"`
	Pin            *APTPin  `json:"pin,omitempty" devex:"description=Optional APT preferences pin"`

	// localKey is the checked key of key_data or key_file, from loadKey.
	localKey []byte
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
	return filepath.Join(a.preferencesDir(), name+".pref")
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

type devexSourceClaim struct {
	name   string
	path   string
	uri    string
	suites []string
}

func suitesOverlap(a, b []string) bool {
	for _, sa := range a {
		for _, sb := range b {
			if sa == sb {
				return true
			}
		}
	}
	return false
}

func (a *APTInstaller) existingDevExSourceClaims(st *ownershipState) []devexSourceClaim {
	if st == nil {
		return nil
	}
	entries, err := os.ReadDir(a.sourcesDir())
	if err != nil {
		return nil
	}
	var claims []devexSourceClaim
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sources") {
			continue
		}
		fullPath := filepath.Join(a.sourcesDir(), entry.Name())
		if !st.isOwned(fullPath) {
			continue
		}
		found := &claims
		if st.plan != nil && st.plan.replaces(st.entryFor(fullPath)) {
			found = &st.plan.replaced
		}
		data, readErr := os.ReadFile(fullPath)
		if readErr != nil {
			continue
		}
		sourceName := strings.TrimSuffix(entry.Name(), ".sources")
		for _, stanza := range splitDeb822Stanzas(string(data)) {
			if strings.EqualFold(strings.TrimSpace(stanza["enabled"]), "no") {
				continue
			}
			suites := strings.Fields(stanza["suites"])
			for _, u := range strings.Fields(stanza["uris"]) {
				*found = append(*found, devexSourceClaim{
					name:   sourceName,
					path:   fullPath,
					uri:    normalizeRepoURI(u),
					suites: suites,
				})
			}
		}
	}
	return claims
}

func findDuplicateClaim(src APTSource, claims []devexSourceClaim) (devexSourceClaim, bool) {
	wantURI := normalizeRepoURI(src.URI)
	for _, claim := range claims {
		if claim.name != src.Name && claim.uri == wantURI && suitesOverlap(claim.suites, src.Suites) {
			return claim, true
		}
	}
	return devexSourceClaim{}, false
}

func (a *APTInstaller) sourcesEquivalent(first, second APTSource, defaultArch string) bool {
	keyPath := a.keyringFilePath(first.Name)
	if renderDeb822Source(first, keyPath, defaultArch) != renderDeb822Source(second, keyPath, defaultArch) {
		return false
	}
	if normalizeFingerprint(first.KeyFingerprint) != normalizeFingerprint(second.KeyFingerprint) {
		return false
	}
	if strings.TrimSpace(first.KeyURL) != strings.TrimSpace(second.KeyURL) {
		return false
	}
	if (first.localKey == nil) != (second.localKey == nil) || !sameAPTKey(first.localKey, second.localKey) {
		return false
	}
	if (first.Pin == nil) != (second.Pin == nil) {
		return false
	}
	if first.Pin != nil && renderAPTPin(*first.Pin) != renderAPTPin(*second.Pin) {
		return false
	}
	return true
}

func describeAPTSource(src APTSource, sourcePath string) string {
	parts := []string{src.URI, strings.Join(src.Suites, " ")}
	if len(src.Components) > 0 {
		parts = append(parts, strings.Join(src.Components, " "))
	}
	return fmt.Sprintf("Configure deb822 APT repository %s in %s", strings.Join(parts, " "), sourcePath)
}

func parseOSRelease(data []byte) map[string]string {
	values := make(map[string]string)
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, found := strings.Cut(line, "=")
		if !found {
			continue
		}
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		if len(value) >= 2 && value[0] == '"' && value[len(value)-1] == '"' {
			if unquoted, err := strconv.Unquote(value); err == nil {
				value = unquoted
			} else {
				value = value[1 : len(value)-1]
			}
		} else if len(value) >= 2 && value[0] == '\'' && value[len(value)-1] == '\'' {
			value = value[1 : len(value)-1]
		}
		values[key] = value
	}
	return values
}

// resolveOSReleaseCodename reads the distribution codename from os-release,
// preferring UBUNTU_CODENAME over VERSION_CODENAME so Ubuntu derivatives
// resolve to their Ubuntu base codename.
func (a *APTInstaller) resolveOSReleaseCodename() (string, error) {
	path := strings.TrimSpace(a.osReleasePath)
	customPath := path != ""
	if !customPath {
		path = "/etc/os-release"
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) && !customPath {
		// os-release(5): /usr/lib/os-release is the fallback when /etc has none.
		const fallback = "/usr/lib/os-release"
		if fallbackData, fallbackErr := os.ReadFile(fallback); fallbackErr == nil {
			path = fallback
			data = fallbackData
			err = nil
		}
	}
	if err != nil {
		return "", fmt.Errorf("cannot resolve %s: failed to read %s: %w", suiteCodenameToken, path, err)
	}
	values := parseOSRelease(data)
	codename := strings.TrimSpace(values["UBUNTU_CODENAME"])
	if codename == "" {
		codename = strings.TrimSpace(values["VERSION_CODENAME"])
	}
	if codename == "" {
		return "", fmt.Errorf("cannot resolve %s: neither UBUNTU_CODENAME nor VERSION_CODENAME is set in %s", suiteCodenameToken, path)
	}
	return codename, nil
}

// resolveAPTSource expands supported suite tokens (currently {codename}) so
// validation, equivalence, conflict detection, rendering, index verification,
// and describe output all see the resolved suite values.
func (a *APTInstaller) resolveAPTSource(src APTSource) (APTSource, error) {
	needsCodename := false
	for _, suite := range src.Suites {
		if strings.Contains(suite, suiteCodenameToken) {
			needsCodename = true
			break
		}
	}
	if !needsCodename {
		return src, nil
	}
	codename, err := a.resolveOSReleaseCodename()
	if err != nil {
		return APTSource{}, fmt.Errorf("source %q: %w", src.Name, err)
	}
	resolved := src
	resolved.Suites = make([]string, len(src.Suites))
	for i, suite := range src.Suites {
		resolved.Suites[i] = strings.ReplaceAll(suite, suiteCodenameToken, codename)
	}
	return resolved, nil
}

// validateAndDedupeSources resolves suite tokens, validates each APTSource,
// rejects conflicting definitions sharing a name within one owner before
// anything is written, and deduplicates identical repeats.
func (a *APTInstaller) validateAndDedupeSources(sources []APTSource, defaultArch string) ([]APTSource, error) {
	if len(sources) == 0 {
		return nil, nil
	}
	seen := make(map[string]APTSource, len(sources))
	deduped := make([]APTSource, 0, len(sources))
	for _, rawSrc := range sources {
		src, err := a.resolveAPTSource(rawSrc)
		if err != nil {
			return nil, err
		}
		if src, err = a.validateAPTSource(src); err != nil {
			return nil, err
		}
		if existing, ok := seen[src.Name]; ok {
			if !a.sourcesEquivalent(existing, src, defaultArch) {
				return nil, fmt.Errorf("conflicting definitions for source %q", src.Name)
			}
			continue
		}
		seen[src.Name] = src
		deduped = append(deduped, src)
	}
	return deduped, nil
}

// checkDuplicateDevExSources checks settings sources, all valid item sources in
// this request, and every DevEx-owned .sources file on disk before anything is
// written. The same normalized URI and an overlapping suite under a different
// source name would give apt two different Signed-By keyrings and break apt.
func (a *APTInstaller) checkDuplicateDevExSources(settingsSources []APTSource, itemSources [][]APTSource, itemSkip []error, st *ownershipState) ([]error, error) {
	claims := a.existingDevExSourceClaims(st)
	for _, src := range settingsSources {
		if dup, found := findDuplicateClaim(src, claims); found {
			return nil, fmt.Errorf("source %q duplicates DevEx source %q at %s; use the same name", src.Name, dup.name, dup.path)
		}
		claims = append(claims, devexSourceClaim{
			name:   src.Name,
			path:   a.sourceFilePath(src.Name),
			uri:    normalizeRepoURI(src.URI),
			suites: src.Suites,
		})
	}
	itemErrs := make([]error, len(itemSources))
	for i, sources := range itemSources {
		if itemSkip != nil && itemSkip[i] != nil {
			continue
		}
		var itemClaims []devexSourceClaim
		for _, src := range sources {
			if dup, found := findDuplicateClaim(src, claims); found {
				itemErrs[i] = fmt.Errorf("source %q duplicates DevEx source %q at %s; use the same name", src.Name, dup.name, dup.path)
				break
			}
			if dup, found := findDuplicateClaim(src, itemClaims); found {
				itemErrs[i] = fmt.Errorf("source %q duplicates DevEx source %q at %s; use the same name", src.Name, dup.name, dup.path)
				break
			}
			itemClaims = append(itemClaims, devexSourceClaim{
				name:   src.Name,
				path:   a.sourceFilePath(src.Name),
				uri:    normalizeRepoURI(src.URI),
				suites: src.Suites,
			})
		}
		if itemErrs[i] == nil {
			claims = append(claims, itemClaims...)
		}
	}
	return itemErrs, nil
}

// splitBracketOptions splits the contents of a one-line .list `[...]` option
// block on whitespace while keeping quoted segments intact.
func splitBracketOptions(opts string) []string {
	var tokens []string
	var cur strings.Builder
	var quote rune
	flush := func() {
		if cur.Len() > 0 {
			tokens = append(tokens, cur.String())
			cur.Reset()
		}
	}
	for _, r := range opts {
		switch {
		case quote != 0:
			cur.WriteRune(r)
			if r == quote {
				quote = 0
			}
		case r == '"' || r == '\'':
			quote = r
			cur.WriteRune(r)
		case r == ' ' || r == '\t':
			flush()
		default:
			cur.WriteRune(r)
		}
	}
	flush()
	return tokens
}

func stripMatchingQuotes(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 {
		if (s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'') {
			return s[1 : len(s)-1]
		}
	}
	return s
}

// splitCommaRespectingQuotes splits s on commas outside matching single or
// double quotes, keeping each segment's own quotes intact.
func splitCommaRespectingQuotes(s string) []string {
	var parts []string
	var cur strings.Builder
	var quote rune
	for _, r := range s {
		switch {
		case quote != 0:
			cur.WriteRune(r)
			if r == quote {
				quote = 0
			}
		case r == '"' || r == '\'':
			quote = r
			cur.WriteRune(r)
		case r == ',':
			parts = append(parts, cur.String())
			cur.Reset()
		default:
			cur.WriteRune(r)
		}
	}
	parts = append(parts, cur.String())
	return parts
}

func splitSignedByPaths(v string) []string {
	rawParts := splitCommaRespectingQuotes(strings.TrimSpace(v))
	paths := make([]string, 0, len(rawParts))
	for _, part := range rawParts {
		trimmed := strings.TrimSpace(part)
		stripped := stripMatchingQuotes(trimmed)
		if stripped != "" {
			paths = append(paths, stripped)
		}
		// Also accept a single outer-quoted comma-separated list like
		// signed-by="/a.gpg,/b.gpg" alongside signed-by="/a.gpg","/b.gpg".
		if len(rawParts) == 1 && stripped != trimmed && strings.Contains(stripped, ",") {
			for _, sub := range strings.Split(stripped, ",") {
				if cleaned := stripMatchingQuotes(sub); cleaned != "" {
					paths = append(paths, cleaned)
				}
			}
		}
	}
	return paths
}

// listContentReferencesKey parses signed-by= options in one-line .list syntax
// (with optional single/double quotes and comma-separated multiple paths) and
// checks whether any cleaned absolute path matches cleanedKey.
func listContentReferencesKey(content, cleanedKey string) bool {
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
		rest := strings.TrimSpace(line[strings.IndexAny(line, " \t"):])
		if !strings.HasPrefix(rest, "[") {
			continue
		}
		end := strings.Index(rest, "]")
		if end < 0 {
			continue
		}
		opts := rest[1:end]
		for _, token := range splitBracketOptions(opts) {
			k, v, ok := strings.Cut(token, "=")
			if !ok || !strings.EqualFold(k, "signed-by") {
				continue
			}
			for _, part := range splitSignedByPaths(v) {
				if filepath.IsAbs(part) && filepath.Clean(part) == cleanedKey {
					return true
				}
			}
		}
	}
	return false
}

// deb822ContentReferencesKey parses Signed-By fields in deb822 .sources stanzas
// and checks whether any cleaned absolute path matches cleanedKey. Inline
// armored PGP key blocks are ignored.
func deb822ContentReferencesKey(content, cleanedKey string) bool {
	for _, stanza := range splitDeb822Stanzas(content) {
		signedBy := strings.TrimSpace(stanza["signed-by"])
		if signedBy == "" || strings.Contains(signedBy, armorBeginPublicKey) {
			continue
		}
		for _, field := range strings.FieldsFunc(signedBy, func(r rune) bool {
			return r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == ','
		}) {
			field = stripMatchingQuotes(field)
			if filepath.IsAbs(field) && filepath.Clean(field) == cleanedKey {
				return true
			}
		}
	}
	return false
}

// APTIndexTarget is one package index that apt-get indextargets lists for a
// sources file: the suite as configured, its component (empty for a flat
// repository), its path relative to the suite's dists directory (MetaKey, as
// the Release file names it), and the absolute list file path apt stores it
// under.
type APTIndexTarget struct {
	Release   string
	Component string
	MetaKey   string
	Filename  string
}

// listAPTIndexTargets asks apt which Packages indexes one sources file
// configures. apt computes the list file names itself. --no-release-info lists
// every configured target, downloaded or not; without it apt lists only the
// files it already has. Tests replace it.
var listAPTIndexTargets = func(ctx context.Context, sourceFile, listsDir string) ([]APTIndexTarget, error) {
	output, err := sdk.ExecCommandOutputWithContext(ctx, "apt-get", "indextargets", "--no-release-info",
		"-o", "Dir::Etc::SourceList="+sourceFile,
		"-o", "Dir::Etc::SourceParts=/nonexistent",
		"-o", "Dir::State::Lists="+listsDir,
		"--format", "$(RELEASE)\t$(COMPONENT)\t$(METAKEY)\t$(FILENAME)",
		"Created-By: Packages")
	if err != nil {
		return nil, fmt.Errorf("apt-get indextargets: %w", err)
	}
	return ParseAPTIndexTargets(output), nil
}

// SetIndexTargetsForTesting replaces the apt-get indextargets lookup and
// returns a function that restores it.
func SetIndexTargetsForTesting(fn func(ctx context.Context, sourceFile, listsDir string) ([]APTIndexTarget, error)) func() {
	prev := listAPTIndexTargets
	listAPTIndexTargets = fn
	return func() { listAPTIndexTargets = prev }
}

// ParseAPTIndexTargets parses `apt-get indextargets --format
// '$(RELEASE)\t$(COMPONENT)\t$(METAKEY)\t$(FILENAME)'` output. apt prints an
// unset field (a flat repository's component) as its literal placeholder.
func ParseAPTIndexTargets(output string) []APTIndexTarget {
	var targets []APTIndexTarget
	for _, line := range strings.Split(output, "\n") {
		fields := strings.Split(strings.TrimRight(line, "\r"), "\t")
		if len(fields) != 4 || strings.TrimSpace(fields[2]) == "" || strings.TrimSpace(fields[3]) == "" {
			continue
		}
		component := fields[1]
		if component == "$(COMPONENT)" {
			component = ""
		}
		targets = append(targets, APTIndexTarget{Release: fields[0], Component: component, MetaKey: fields[2], Filename: fields[3]})
	}
	return targets
}

// aptIndexCompressionSuffixes are the extensions apt may keep a list file
// under when it stores indexes compressed.
var aptIndexCompressionSuffixes = []string{"", ".lz4", ".zst", ".gz", ".xz", ".bz2", ".lzma"}

func aptIndexFileExists(filename string) bool {
	for _, suffix := range aptIndexCompressionSuffixes {
		if info, err := os.Stat(filename + suffix); err == nil && !info.IsDir() {
			return true
		}
	}
	return false
}

// aptReleaseFiles returns the InRelease and Release list paths of the suite a
// target belongs to. apt names a list file after its URI with '/' turned into
// '_' and '_' itself quoted, so dropping the MetaKey's segments from the
// target's file name leaves the suite's dists prefix.
func aptReleaseFiles(target APTIndexTarget) []string {
	dir, base := filepath.Split(target.Filename)
	segments := strings.Split(base, "_")
	drop := strings.Count(target.MetaKey, "/") + 1
	if len(segments) <= drop {
		return nil
	}
	prefix := filepath.Join(dir, strings.Join(segments[:len(segments)-drop], "_"))
	return []string{prefix + "_InRelease", prefix + "_Release"}
}

// aptPublishedIndex is how a Release file lists one index: empty is true when
// its uncompressed size is 0, which apt doesn't store as a list file.
type aptPublishedIndex struct {
	empty bool
}

// aptReleaseInfo is what the index check needs from a suite's Release file.
type aptReleaseInfo struct {
	// published maps each index path, without compression suffix, to how the
	// Release file lists it.
	published map[string]aptPublishedIndex
	// architectures and noSupportForAll are the Release file's
	// "Architectures" and "No-Support-for-Architecture-all" lists, split the
	// way apt splits them (on single spaces only).
	architectures   []string
	noSupportForAll []string
}

// requiresArchAllPackages mirrors apt's debReleaseIndex::
// IsArchitectureAllSupportedFor for the Packages target: an explicit "all"
// in the source's architectures forces the binary-all index; otherwise apt
// fetches it when the Release supports architecture all and doesn't list
// Packages under No-Support-for-Architecture-all.
func (info aptReleaseInfo) requiresArchAllPackages(explicitAll bool) bool {
	if explicitAll {
		return true
	}
	if len(info.architectures) > 0 && !slices.Contains(info.architectures, "all") {
		return false
	}
	return !slices.Contains(info.noSupportForAll, "Packages")
}

// splitAPTList splits a Release field value like apt's VectorizeString(value,
// ' '); an empty value is no list.
func splitAPTList(value string) []string {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	return strings.Split(value, " ")
}

var aptReleaseChecksumFields = map[string]bool{"md5sum": true, "sha1": true, "sha256": true, "sha512": true}

// parseAPTRelease parses the deb822 fields of a Release or InRelease file.
// Checksum entries ("<hash> <size> <path>", any whitespace) may start on the
// field's own line or on continuation lines.
func parseAPTRelease(content string) aptReleaseInfo {
	info := aptReleaseInfo{published: make(map[string]aptPublishedIndex)}
	addEntry := func(entry string) {
		fields := strings.Fields(entry)
		if len(fields) != 3 {
			return
		}
		size, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil || size < 0 {
			return
		}
		name := fields[2]
		compressed := false
		for _, suffix := range aptIndexCompressionSuffixes[1:] {
			if trimmed, ok := strings.CutSuffix(name, suffix); ok {
				name, compressed = trimmed, true
			}
		}
		published := info.published[name]
		if !compressed && size == 0 {
			published.empty = true
		}
		info.published[name] = published
	}
	// apt reads a folded field as its lines joined by newlines.
	listValues := map[string]string{}
	field := ""
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.HasPrefix(line, "-----BEGIN PGP SIGNATURE-----") {
			break
		}
		if line != "" && (line[0] == ' ' || line[0] == '\t') {
			if aptReleaseChecksumFields[field] {
				addEntry(line)
			}
			if _, ok := listValues[field]; ok {
				listValues[field] += "\n" + line
			}
			continue
		}
		name, value, ok := strings.Cut(line, ":")
		if !ok {
			field = ""
			continue
		}
		field = strings.ToLower(strings.TrimSpace(name))
		rawValue := value
		value = strings.TrimSpace(value)
		switch {
		case aptReleaseChecksumFields[field] && value != "":
			addEntry(value)
		case field == "no-support-for-architecture-all" || field == "architectures":
			// apt keeps interior whitespace, including a trailing space
			// before a fold; splitAPTList trims the finished value once.
			listValues[field] = strings.TrimLeft(rawValue, " \t")
		}
	}
	info.architectures = splitAPTList(listValues["architectures"])
	info.noSupportForAll = splitAPTList(listValues["no-support-for-architecture-all"])
	return info
}

// readAPTRelease reads the suite's downloaded InRelease or Release file, or
// returns false when it has none.
func readAPTRelease(target APTIndexTarget) (aptReleaseInfo, bool) {
	for _, path := range aptReleaseFiles(target) {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		return parseAPTRelease(string(data)), true
	}
	return aptReleaseInfo{}, false
}

// verifySourceIndexes confirms through apt that every suite and component of a
// DevEx source has its package indexes. Each suite needs its Release file, and
// every non-empty Packages index that Release file publishes for a configured
// architecture must be downloaded. A component the repository does not
// publish, or an index that failed to download, fails the source, so its
// packages never install from another origin.
func (a *APTInstaller) verifySourceIndexes(ctx context.Context, src APTSource) error {
	targets, err := listAPTIndexTargets(ctx, a.sourceFilePath(src.Name), a.listsPath())
	if err != nil {
		return fmt.Errorf("check the APT package index for %s: %w", src.URI, err)
	}
	missing := func(suite, component string) error {
		where := suite
		if component != "" {
			where += " " + component
		}
		return fmt.Errorf("APT has no package index for %s %s; check the repository or your network", src.URI, where)
	}
	for _, suite := range src.Suites {
		// apt reports the root flat suite "/" as an empty RELEASE.
		release := suite
		if release == "/" {
			release = ""
		}
		byComponent := make(map[string][]APTIndexTarget)
		var components []string
		for _, target := range targets {
			if target.Release != release {
				continue
			}
			if _, seen := byComponent[target.Component]; !seen {
				components = append(components, target.Component)
			}
			byComponent[target.Component] = append(byComponent[target.Component], target)
		}
		if len(components) == 0 {
			return missing(suite, "")
		}
		releaseInfo, ok := readAPTRelease(byComponent[components[0]][0])
		if !ok {
			return missing(suite, "")
		}
		for _, component := range components {
			expected := 0
			for _, target := range byComponent[component] {
				index, ok := releaseInfo.published[target.MetaKey]
				if !ok || (strings.Contains("/"+target.MetaKey, "/binary-all/") && !releaseInfo.requiresArchAllPackages(slices.Contains(src.Arch, "all"))) {
					// The repository doesn't publish this architecture, or
					// tells apt to skip its binary-all index.
					continue
				}
				expected++
				if !index.empty && !aptIndexFileExists(target.Filename) {
					return missing(suite, component)
				}
			}
			if expected == 0 {
				return missing(suite, component)
			}
		}
	}
	return nil
}

func listsStateData(state string) json.RawMessage {
	data, _ := json.Marshal(struct {
		Lists string `json:"lists"`
	}{Lists: state})
	return data
}

// anyRemainingSourceReferencesKey reports whether sources.list or any remaining
// .list or .sources file in sources.list.d references keyPath. An unreadable
// file conservatively counts as a reference so the keyring is kept.
func (a *APTInstaller) anyRemainingSourceReferencesKey(keyPath string, st *ownershipState) bool {
	cleanedKey := filepath.Clean(keyPath)
	references := func(path string, deb822 bool) bool {
		if st.plan != nil && st.plan.removed[path] {
			return false
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return !errors.Is(err, os.ErrNotExist)
		}
		if deb822 {
			return deb822ContentReferencesKey(string(content), cleanedKey)
		}
		return listContentReferencesKey(string(content), cleanedKey)
	}
	if references(a.sourcesListPath(), false) {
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
		fullPath := filepath.Join(a.sourcesDir(), name)
		switch {
		case strings.HasSuffix(name, ".list"):
			if references(fullPath, false) {
				return true
			}
		case strings.HasSuffix(name, ".sources"):
			if references(fullPath, true) {
				return true
			}
		}
	}
	return false
}

func (a *APTInstaller) installSystemFile(ctx context.Context, st *ownershipState, destPath string, data []byte) error {
	if st.plan != nil {
		return nil
	}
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

func (a *APTInstaller) removeSystemFile(ctx context.Context, st *ownershipState, destPath string) error {
	if st.plan != nil {
		st.plan.removed[destPath] = true
		return nil
	}
	if err := a.validateFilePath(destPath); err != nil {
		return fmt.Errorf("invalid file path %s: %w", destPath, err)
	}
	if err := sdk.ExecCommandWithContext(ctx, NeedsElevation(destPath), "rm", "-f", "--", destPath); err != nil {
		return fmt.Errorf("remove file %s: %w", destPath, err)
	}
	return nil
}

// applySource installs a single APTSource (keyring, deb822 .sources, optional pin)
// idempotently while respecting pre-existing user files (#705), preserving user
// edits, refusing conflicting multi-owner definitions, and recording ownership.
// configured reports whether this source is actively managed by DevEx (written
// or already present and DevEx-owned) and therefore subject to post-refresh
// release-index verification.
func (a *APTInstaller) applySource(ctx context.Context, cc *sdk.CommandContext, owner string, src APTSource, st *ownershipState) (changes []sdk.Change, modified bool, configured bool, stateDirty bool, err error) {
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
		}}, false, false, false, nil
	}

	// #705: if target .sources already exists and DevEx does not own it, leave it alone.
	if _, statErr := os.Lstat(sourcePath); statErr == nil && !st.isOwned(sourcePath) {
		a.getLogger().Printf("Skipping APT source %s: %s already exists and is not managed by DevEx\n", src.Name, sourcePath)
		return []sdk.Change{{
			Kind:   "apt-source",
			Action: "skipped",
			Name:   sourcePath,
			Detail: map[string]any{"reason": "pre-existing"},
		}}, false, false, false, nil
	}

	if err := st.claimKey(src); err != nil {
		return nil, false, false, false, err
	}

	// Pre-render source and pin and check shared ownership definitions before
	// writing any file. Multi-owner definitions are checked against the recorded
	// digest/fingerprint even when the file on disk is missing or user-modified
	// or when the keyring is pre-existing and not DevEx-owned.
	renderedSource := renderDeb822Source(src, keyPath, defaultHostArch(cc))
	sourceBytes := []byte(renderedSource)
	sourceDigest := sha256Hex(sourceBytes)
	wantFingerprint := normalizeFingerprint(src.KeyFingerprint)
	sourceOwned := st.isOwned(sourcePath)
	if sourceOwned {
		if others := st.otherOwners(sourcePath, owner); len(others) > 0 {
			entry := st.entryFor(sourcePath)
			if entry != nil && entry.Fingerprint != "" && entry.Fingerprint != wantFingerprint {
				return nil, false, false, false, fmt.Errorf("source %q at %s conflicts with existing DevEx-owned source owned by %s (different key fingerprint)", src.Name, sourcePath, strings.Join(others, ", "))
			}
			if entry != nil && entry.SHA256 != "" {
				if sourceDigest != entry.SHA256 {
					return nil, false, false, false, fmt.Errorf("source %q at %s conflicts with existing DevEx-owned source owned by %s", src.Name, sourcePath, strings.Join(others, ", "))
				}
			} else if existing, readErr := os.ReadFile(sourcePath); readErr == nil && string(existing) != renderedSource {
				return nil, false, false, false, fmt.Errorf("source %q at %s conflicts with existing DevEx-owned source owned by %s", src.Name, sourcePath, strings.Join(others, ", "))
			} else if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
				return nil, false, false, false, fmt.Errorf("read apt-source %s: %w", sourcePath, readErr)
			}
		}
	}

	var pinPath, renderedPin, pinDigest string
	var pinBytes []byte
	if src.Pin != nil {
		pinPath = a.pinFilePath(src.Name)
		renderedPin = renderAPTPin(*src.Pin)
		pinBytes = []byte(renderedPin)
		pinDigest = sha256Hex(pinBytes)
		if st.isOwned(pinPath) {
			if others := st.otherOwners(pinPath, owner); len(others) > 0 {
				entry := st.entryFor(pinPath)
				if entry != nil && entry.SHA256 != "" {
					if pinDigest != entry.SHA256 {
						return nil, false, false, false, fmt.Errorf("pin %q at %s conflicts with existing DevEx-owned pin owned by %s", src.Name, pinPath, strings.Join(others, ", "))
					}
				} else if existing, readErr := os.ReadFile(pinPath); readErr == nil && string(existing) != renderedPin {
					return nil, false, false, false, fmt.Errorf("pin %q at %s conflicts with existing DevEx-owned pin owned by %s", src.Name, pinPath, strings.Join(others, ", "))
				} else if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
					return nil, false, false, false, fmt.Errorf("read apt-pin %s: %w", pinPath, readErr)
				}
			}
		}
	}

	keyOwned := st.isOwned(keyPath)
	if keyOwned {
		if others := st.otherOwners(keyPath, owner); len(others) > 0 {
			entry := st.entryFor(keyPath)
			if entry != nil && entry.Fingerprint != "" && entry.Fingerprint != wantFingerprint {
				return nil, false, false, false, fmt.Errorf("keyring %q at %s conflicts with existing DevEx-owned keyring owned by %s", src.Name, keyPath, strings.Join(others, ", "))
			}
		}
	}

	if st.plan != nil {
		if st.plan.applied[src.planKey()] {
			return nil, false, false, false, nil
		}
		st.plan.applied[src.planKey()] = true
	}

	// 1. Keyring.
	keyStatErr := func() error {
		_, e := os.Lstat(keyPath)
		return e
	}()
	keyExists := keyStatErr == nil
	keyAbsent := errors.Is(keyStatErr, os.ErrNotExist)

	switch {
	case keyExists && !keyOwned:
		// Pre-existing keyring not owned by DevEx: keep untouched and never take ownership,
		// but verify it matches the pinned fingerprint before writing a source that trusts it.
		if !keyringMatchesFingerprint(keyPath, src.KeyFingerprint) {
			return changes, modified, false, stateDirty, fmt.Errorf("pre-existing APT keyring %s does not match pinned fingerprint %s", keyPath, wantFingerprint)
		}
		a.getLogger().Printf("Leaving pre-existing APT keyring %s unchanged\n", keyPath)
		changes = append(changes, sdk.Change{
			Kind:   "apt-keyring",
			Action: "skipped",
			Name:   keyPath,
			Detail: map[string]any{"reason": "pre-existing"},
		})
	case keyExists && keyOwned:
		existingKey, readErr := os.ReadFile(keyPath)
		if readErr != nil {
			return changes, modified, false, stateDirty, fmt.Errorf("read apt-keyring %s: %w", keyPath, readErr)
		}
		entry := st.entryFor(keyPath)
		keyModified := entry != nil && entry.SHA256 != "" && sha256Hex(existingKey) != entry.SHA256
		if keyringMatchesFingerprint(keyPath, src.KeyFingerprint) {
			if keyModified {
				a.getLogger().Warning("Leaving apt-keyring %s unchanged because its contents were modified", keyPath)
				changes = append(changes, sdk.Change{
					Kind:   "apt-keyring",
					Action: "skipped",
					Name:   keyPath,
					Detail: map[string]any{"reason": "modified"},
				})
			} else {
				change, renewErr := a.refreshKeyring(ctx, owner, src, st, cc.Options.Offline)
				if renewErr != nil {
					return changes, modified, false, stateDirty, renewErr
				}
				if change != nil {
					changes = append(changes, *change)
					modified = true
					stateDirty = true
				}
				if st.recordWithFingerprint(keyPath, owner, "", wantFingerprint) {
					stateDirty = true
				}
			}
		} else {
			if keyModified {
				a.getLogger().Warning("Leaving apt-keyring %s unchanged because its contents were modified", keyPath)
				changes = append(changes, sdk.Change{
					Kind:   "apt-keyring",
					Action: "skipped",
					Name:   keyPath,
					Detail: map[string]any{"reason": "modified"},
				})
				return changes, modified, false, stateDirty, fmt.Errorf("modified APT keyring %s does not match pinned fingerprint %s", keyPath, wantFingerprint)
			}
			if others := st.otherOwners(keyPath, owner); len(others) > 0 {
				return changes, modified, false, stateDirty, fmt.Errorf("keyring %q at %s conflicts with existing DevEx-owned keyring owned by %s", src.Name, keyPath, strings.Join(others, ", "))
			}
			pinnedBytes, keyErr := a.sourceKey(ctx, src, st)
			if keyErr != nil {
				return changes, modified, false, stateDirty, keyErr
			}
			if installErr := a.installSystemFile(ctx, st, keyPath, pinnedBytes); installErr != nil {
				return changes, modified, false, stateDirty, installErr
			}
			if st.recordWithFingerprint(keyPath, owner, sha256Hex(pinnedBytes), wantFingerprint) {
				stateDirty = true
			}
			changes = append(changes, sdk.Change{Kind: "apt-keyring", Action: "updated", Name: keyPath})
			modified = true
		}
	default:
		pinnedBytes, keyErr := a.sourceKey(ctx, src, st)
		if keyErr != nil {
			return changes, modified, false, stateDirty, keyErr
		}
		digest := sha256Hex(pinnedBytes)
		if keyOwned {
			if others := st.otherOwners(keyPath, owner); len(others) > 0 {
				entry := st.entryFor(keyPath)
				if entry != nil && entry.Fingerprint == "" && entry.SHA256 != "" && pinnedBytes != nil && digest != entry.SHA256 {
					return changes, modified, false, stateDirty, fmt.Errorf("keyring %q at %s conflicts with existing DevEx-owned keyring owned by %s", src.Name, keyPath, strings.Join(others, ", "))
				}
			}
		}
		if installErr := a.installSystemFile(ctx, st, keyPath, pinnedBytes); installErr != nil {
			return changes, modified, false, stateDirty, installErr
		}
		action := "created"
		if !keyAbsent && keyOwned {
			action = "updated"
		}
		if keyAbsent || keyOwned {
			if st.recordWithFingerprint(keyPath, owner, digest, wantFingerprint) {
				stateDirty = true
			}
		}
		changes = append(changes, sdk.Change{Kind: "apt-keyring", Action: action, Name: keyPath})
		modified = true
	}

	// 2. Deb822 .sources file.
	if sourceOwned {
		existing, readErr := os.ReadFile(sourcePath)
		entry := st.entryFor(sourcePath)
		userModified := readErr == nil && entry != nil && entry.SHA256 != "" && sha256Hex(existing) != entry.SHA256
		switch {
		case userModified:
			a.getLogger().Warning("Leaving apt-source %s unchanged because its contents were modified", sourcePath)
			changes = append(changes, sdk.Change{
				Kind:   "apt-source",
				Action: "skipped",
				Name:   sourcePath,
				Detail: map[string]any{"reason": "modified"},
			})
		case readErr == nil && string(existing) == renderedSource:
			if st.recordWithFingerprint(sourcePath, owner, sourceDigest, wantFingerprint) {
				stateDirty = true
			}
			configured = true
		case readErr == nil, errors.Is(readErr, os.ErrNotExist):
			if installErr := a.installSystemFile(ctx, st, sourcePath, sourceBytes); installErr != nil {
				return changes, modified, configured, stateDirty, installErr
			}
			if st.recordWithFingerprint(sourcePath, owner, sourceDigest, wantFingerprint) {
				stateDirty = true
			}
			changes = append(changes, sdk.Change{Kind: "apt-source", Action: "updated", Name: sourcePath})
			modified = true
			configured = true
		default:
			return changes, modified, configured, stateDirty, fmt.Errorf("read apt-source %s: %w", sourcePath, readErr)
		}
	} else {
		if installErr := a.installSystemFile(ctx, st, sourcePath, sourceBytes); installErr != nil {
			return changes, modified, configured, stateDirty, installErr
		}
		if st.recordWithFingerprint(sourcePath, owner, sourceDigest, wantFingerprint) {
			stateDirty = true
		}
		changes = append(changes, sdk.Change{Kind: "apt-source", Action: "created", Name: sourcePath})
		modified = true
		configured = true
	}

	// 3. Optional APT preferences pin.
	if src.Pin != nil {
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
			entry := st.entryFor(pinPath)
			userModified := readErr == nil && entry != nil && entry.SHA256 != "" && sha256Hex(existing) != entry.SHA256
			switch {
			case userModified:
				a.getLogger().Warning("Leaving apt-pin %s unchanged because its contents were modified", pinPath)
				changes = append(changes, sdk.Change{
					Kind:   "apt-pin",
					Action: "skipped",
					Name:   pinPath,
					Detail: map[string]any{"reason": "modified"},
				})
			case readErr == nil && string(existing) == renderedPin:
				if st.record(pinPath, owner, pinDigest) {
					stateDirty = true
				}
			case readErr == nil:
				if installErr := a.installSystemFile(ctx, st, pinPath, pinBytes); installErr != nil {
					return changes, modified, configured, stateDirty, installErr
				}
				if st.record(pinPath, owner, pinDigest) {
					stateDirty = true
				}
				changes = append(changes, sdk.Change{Kind: "apt-pin", Action: "updated", Name: pinPath})
				modified = true
			default:
				return changes, modified, configured, stateDirty, fmt.Errorf("read apt-pin %s: %w", pinPath, readErr)
			}
		default:
			if installErr := a.installSystemFile(ctx, st, pinPath, pinBytes); installErr != nil {
				return changes, modified, configured, stateDirty, installErr
			}
			if st.record(pinPath, owner, pinDigest) {
				stateDirty = true
			}
			changes = append(changes, sdk.Change{Kind: "apt-pin", Action: "created", Name: pinPath})
			modified = true
		}
	}

	return changes, modified, configured, stateDirty, nil
}

// removeOwnedSourceFile removes path only when no other owners remain and the
// file's content hash still matches the recorded hash. When reading or removal
// fails, the owner stays recorded so a retry can finish.
func (a *APTInstaller) removeOwnedSourceFile(ctx context.Context, path, kind, owner string, st *ownershipState, checkKeyRefs bool) (change *sdk.Change, stateDirty bool, err error) {
	isOwner, remaining, entry := st.hasOwner(path, owner)
	if !isOwner {
		return nil, false, nil
	}
	if remaining > 0 {
		st.dropOwner(path, owner)
		a.getLogger().Printf("Keeping shared %s %s (%d remaining owner(s))\n", kind, path, remaining)
		return &sdk.Change{
			Kind:   kind,
			Action: "skipped",
			Name:   path,
			Detail: map[string]any{"reason": "shared"},
		}, true, nil
	}
	if checkKeyRefs && a.anyRemainingSourceReferencesKey(path, st) {
		st.dropOwner(path, owner)
		a.getLogger().Printf("Keeping %s %s: still referenced by a remaining APT source file\n", kind, path)
		return &sdk.Change{
			Kind:   kind,
			Action: "skipped",
			Name:   path,
			Detail: map[string]any{"reason": "referenced"},
		}, true, nil
	}
	content, readErr := os.ReadFile(path)
	if errors.Is(readErr, os.ErrNotExist) {
		st.dropOwner(path, owner)
		return nil, true, nil
	}
	if readErr != nil {
		return nil, false, fmt.Errorf("read %s %s: %w", kind, path, readErr)
	}
	if entry != nil && entry.SHA256 != "" && sha256Hex(content) != entry.SHA256 {
		st.dropOwner(path, owner)
		a.getLogger().Warning("Leaving %s %s unchanged because its contents were modified", kind, path)
		return &sdk.Change{
			Kind:   kind,
			Action: "skipped",
			Name:   path,
			Detail: map[string]any{"reason": "modified"},
		}, true, nil
	}
	if rmErr := a.removeSystemFile(ctx, st, path); rmErr != nil {
		return nil, false, rmErr
	}
	st.dropOwner(path, owner)
	return &sdk.Change{Kind: kind, Action: "removed", Name: path}, true, nil
}

// removeSourcesForItem drops ownership and removes unshared, unchanged DevEx-owned
// source, pin, and keyring files for item. When removing the .sources file fails,
// the keyring and its owner entry are left untouched so a retry can finish.
func (a *APTInstaller) removeSourcesForItem(ctx context.Context, owner string, sources []APTSource, st *ownershipState) (changes []sdk.Change, stateDirty bool, err error) {
	var errs []error
	for _, src := range sources {
		if err := validateSourceName(src.Name); err != nil {
			errs = append(errs, err)
			continue
		}
		sourceRemovedOK := true
		sourcePath := a.sourceFilePath(src.Name)
		if ch, dirty, rmErr := a.removeOwnedSourceFile(ctx, sourcePath, "apt-source", owner, st, false); rmErr != nil {
			sourceRemovedOK = false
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

		if !sourceRemovedOK {
			continue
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

func hasRemovedChange(changes []sdk.Change) bool {
	for _, ch := range changes {
		if ch.Action == "removed" {
			return true
		}
	}
	return false
}

// handleAddRepository applies item and settings deb822 sources, validates item
// debconf lines, applies the list freshness rule once, and verifies release
// indexes for configured DevEx-owned sources. Calling add-repository with no
// sources is allowed and applies the list freshness rule.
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
	defaultArch := defaultHostArch(cc)
	settingsSources, err := a.validateAndDedupeSources(settings.Sources, defaultArch)
	if err != nil {
		return nil, fmt.Errorf("repository validation failed: %w", err)
	}
	itemErrs := make([]error, len(items))
	itemSources := make([][]APTSource, len(items))
	for i, item := range items {
		deduped, srcErr := a.validateAndDedupeSources(item.Sources, defaultArch)
		if srcErr != nil {
			itemErrs[i] = fmt.Errorf("repository validation failed: %w", srcErr)
			continue
		}
		itemSources[i] = deduped
		for _, line := range item.Debconf {
			if err := validateDebconfLine(line); err != nil {
				itemErrs[i] = fmt.Errorf("invalid debconf preseed for %s: %w", item.itemID(), err)
				break
			}
		}
	}

	if cc.Options.DryRun {
		plans, notes, err := a.planRequestSources(ctx, cc, settingsSources, items, itemSources, itemErrs)
		if err != nil {
			return nil, err
		}
		a.warnAll(notes)
		if len(items) == 0 {
			if len(settingsSources) > 0 {
				return []sdk.Result{{Item: settingsSourceOwner, Status: sdk.StatusPlanned, Changes: plans[0]}}, nil
			}
			return []sdk.Result{{Item: "apt", Status: sdk.StatusPlanned}}, nil
		}
		results := make([]sdk.Result, 0, len(items))
		for i, item := range items {
			results = append(results, plannedResult(item, plans[i], itemErrs[i]))
		}
		return results, nil
	}

	if err := a.checkAvailable(); err != nil {
		return nil, err
	}

	hasAnySources := len(settingsSources) > 0
	for i := range items {
		if itemErrs[i] == nil && len(itemSources[i]) > 0 {
			hasAnySources = true
			break
		}
	}

	sourcesChanged := false
	var settingsChanges []sdk.Change
	var configuredSettingsSources []APTSource
	configuredItemSources := make([][]APTSource, len(items))
	results := make([]sdk.Result, 0, max(len(items), 1))
	anySucceeded := len(settingsSources) > 0 || len(items) == 0

	if hasAnySources {
		unlock, lockErr := a.lockOwnership()
		if lockErr != nil {
			return nil, lockErr
		}
		st, loadErr := a.loadOwnership()
		if loadErr != nil {
			unlock()
			return nil, loadErr
		}

		itemDupErrs, settingsDupErr := a.checkDuplicateDevExSources(settingsSources, itemSources, itemErrs, st)
		if settingsDupErr != nil {
			unlock()
			return nil, settingsDupErr
		}
		for i, dupErr := range itemDupErrs {
			if dupErr != nil && itemErrs[i] == nil {
				itemErrs[i] = dupErr
			}
		}
		groups := [][]APTSource{settingsSources}
		for i := range items {
			if itemErrs[i] == nil {
				groups = append(groups, itemSources[i])
			}
		}
		if err := a.checkCARoots(st, cc.Options.Offline, groups...); err != nil {
			unlock()
			return nil, err
		}

		stateDirty := false
		for _, src := range settingsSources {
			ch, mod, configured, dirty, applyErr := a.applySource(ctx, cc, settingsSourceOwner, src, st)
			if dirty {
				stateDirty = true
			}
			if mod {
				sourcesChanged = true
			}
			if configured {
				configuredSettingsSources = append(configuredSettingsSources, src)
			}
			settingsChanges = append(settingsChanges, ch...)
			if applyErr != nil {
				if stateDirty {
					_ = a.saveOwnership(st)
				}
				unlock()
				return nil, fmt.Errorf("apply settings source %s: %w", src.Name, applyErr)
			}
		}

		for i, item := range items {
			id := item.itemID()
			if itemErrs[i] != nil {
				results = append(results, sdk.Result{
					Item:   id,
					Status: sdk.StatusFailed,
					Error:  itemErrs[i].Error(),
				})
				continue
			}
			var itemChanges []sdk.Change
			var itemErr error
			allSkipped := len(itemSources[i]) > 0
			for _, src := range itemSources[i] {
				ch, mod, configured, dirty, applyErr := a.applySource(ctx, cc, id, src, st)
				if dirty {
					stateDirty = true
				}
				if mod {
					sourcesChanged = true
				}
				if configured {
					configuredItemSources[i] = append(configuredItemSources[i], src)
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
			anySucceeded = true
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
			if saveErr := a.saveOwnership(st); saveErr != nil {
				unlock()
				return results, saveErr
			}
		}
		unlock()
	} else {
		for i, item := range items {
			id := item.itemID()
			if itemErrs[i] != nil {
				results = append(results, sdk.Result{
					Item:   id,
					Status: sdk.StatusFailed,
					Error:  itemErrs[i].Error(),
				})
				continue
			}
			anySucceeded = true
			results = append(results, sdk.Result{
				Item:   id,
				Status: sdk.StatusInstalled,
			})
		}
	}

	if len(items) == 0 {
		if len(settingsSources) > 0 {
			results = append(results, sdk.Result{
				Item:    settingsSourceOwner,
				Status:  sdk.StatusInstalled,
				Changes: settingsChanges,
			})
		} else {
			results = append(results, sdk.Result{
				Item:   "apt",
				Status: sdk.StatusInstalled,
			})
		}
	}

	if len(items) > 0 && len(settingsChanges) > 0 {
		results[0].Changes = append(settingsChanges, results[0].Changes...)
	}

	listsStatus := "skipped"
	if anySucceeded {
		allConfigured := append([]APTSource(nil), configuredSettingsSources...)
		for i := range items {
			if results[i].Status != sdk.StatusFailed {
				allConfigured = append(allConfigured, configuredItemSources[i]...)
			}
		}
		status, refreshErr := a.ensureListsFresh(ctx, cc, settings, getOpts, maxAge, sourcesChanged, allConfigured)
		if refreshErr != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			failedData := listsStateData("failed")
			for i := range results {
				if results[i].Status != sdk.StatusFailed {
					results[i].Status = sdk.StatusFailed
					results[i].Error = refreshErr.Error()
				}
				results[i].Data = failedData
			}
			return results, nil
		}
		listsStatus = status

		if listsStatus == "refreshed" || listsStatus == "fresh" {
			var settingsIdxErr error
			for _, src := range configuredSettingsSources {
				if idxErr := a.verifySourceIndexes(ctx, src); idxErr != nil {
					settingsIdxErr = idxErr
					break
				}
			}
			if settingsIdxErr != nil {
				listsStatus = "failed"
				for i := range results {
					if results[i].Status != sdk.StatusFailed {
						results[i].Status = sdk.StatusFailed
						results[i].Error = settingsIdxErr.Error()
					}
				}
			} else if len(items) > 0 {
				for i := range items {
					if results[i].Status == sdk.StatusFailed {
						continue
					}
					for _, src := range configuredItemSources[i] {
						if idxErr := a.verifySourceIndexes(ctx, src); idxErr != nil {
							results[i].Status = sdk.StatusFailed
							results[i].Error = idxErr.Error()
							break
						}
					}
				}
			}
		}
	}

	data := listsStateData(listsStatus)
	for i := range results {
		results[i].Data = data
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
	itemErrs := make([]error, len(items))
	for i, item := range items {
		totalSources += len(item.Sources)
		for _, src := range item.Sources {
			if err := validateSourceName(src.Name); err != nil {
				itemErrs[i] = fmt.Errorf("repository validation failed: %w", err)
				break
			}
		}
	}
	if totalSources == 0 {
		return nil, fmt.Errorf("remove-repository requires at least one source in items or settings.sources")
	}

	if cc.Options.DryRun {
		st, err := a.planState()
		if err != nil {
			return nil, err
		}
		if len(items) == 0 {
			changes, err := a.planRemoval(ctx, settingsSourceOwner, settings.Sources, st)
			if err != nil {
				return nil, err
			}
			return []sdk.Result{{Item: settingsSourceOwner, Status: sdk.StatusPlanned, Changes: changes}}, nil
		}
		results := make([]sdk.Result, 0, len(items))
		for i, item := range items {
			var changes []sdk.Change
			if itemErrs[i] == nil {
				changes, itemErrs[i] = a.planRemoval(ctx, item.itemID(), item.Sources, st)
			}
			results = append(results, plannedResult(item, changes, itemErrs[i]))
		}
		return results, nil
	}

	if err := a.checkAvailable(); err != nil {
		return nil, err
	}

	unlock, err := a.lockOwnership()
	if err != nil {
		return nil, err
	}
	st, err := a.loadOwnership()
	if err != nil {
		unlock()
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
		removed := hasRemovedChange(ch)
		if removed {
			anyRemoved = true
		}
		res := sdk.Result{Item: settingsSourceOwner, Status: sdk.StatusRemoved, Changes: ch}
		if rmErr != nil {
			res.Status = sdk.StatusFailed
			res.Error = rmErr.Error()
		} else if !removed {
			res.Status = sdk.StatusNotInstalled
		}
		results = append(results, res)
	} else {
		for i, item := range items {
			id := item.itemID()
			if itemErrs[i] != nil {
				results = append(results, sdk.Result{
					Item:   id,
					Status: sdk.StatusFailed,
					Error:  itemErrs[i].Error(),
				})
				continue
			}
			ch, dirty, rmErr := a.removeSourcesForItem(ctx, id, item.Sources, st)
			if dirty {
				stateDirty = true
			}
			removed := hasRemovedChange(ch)
			if removed {
				anyRemoved = true
			}
			res := sdk.Result{Item: id, Status: sdk.StatusRemoved, Changes: ch}
			if rmErr != nil {
				res.Status = sdk.StatusFailed
				res.Error = rmErr.Error()
			} else if !removed {
				res.Status = sdk.StatusNotInstalled
			}
			results = append(results, res)
		}
	}

	if stateDirty {
		if err := a.saveOwnership(st); err != nil {
			unlock()
			return results, err
		}
	}
	unlock()

	if anyRemoved && !settings.SkipUpdate && !cc.Options.Offline {
		updateArgs := append(append([]string{}, getOpts...), "update")
		if err := a.execMutation(ctx, cc, "update", updateArgs...); err != nil {
			a.getLogger().Warning("Failed to update package lists after removing repository: %v", err)
		}
	}
	return results, nil
}

// handleValidateRepository validates declared deb822 sources (if supplied) and host APT configuration.
func (a *APTInstaller) handleValidateRepository(ctx context.Context, cc *sdk.CommandContext, items []APTItem, settings APTSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	defaultArch := defaultHostArch(cc)
	if _, err := a.validateAndDedupeSources(settings.Sources, defaultArch); err != nil {
		return nil, fmt.Errorf("repository validation failed: %w", err)
	}
	for _, item := range items {
		if len(item.Sources) == 0 {
			return nil, fmt.Errorf("validate-repository requires sources for %s", item.itemID())
		}
		if _, err := a.validateAndDedupeSources(item.Sources, defaultArch); err != nil {
			return nil, fmt.Errorf("repository validation failed: %w", err)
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

	if cc.Options.Offline {
		return nil, fmt.Errorf("validate-repository needs the network; run it without --offline")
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
