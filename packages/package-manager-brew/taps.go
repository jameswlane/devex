package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// BrewTap describes a Homebrew tap repository.
type BrewTap struct {
	Name string `json:"name" devex:"required,source=tap,description=Homebrew tap name in user/repo form"`
	URL  string `json:"url,omitempty" devex:"source=url,description=Optional custom HTTPS repository URL for the tap"`
}

var (
	brewTapSegment   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	brewCaskLangExpr = regexp.MustCompile(`^[A-Za-z0-9_-]+(,[A-Za-z0-9_-]+)*$`)
)

// allowlistedCaskDirFlags are Homebrew's documented HOMEBREW_CASK_OPTS
// directory flags (`--<x>dir=PATH`).
var allowlistedCaskDirFlags = map[string]bool{
	"--appdir":               true,
	"--colorpickerdir":       true,
	"--prefpanedir":          true,
	"--qlplugindir":          true,
	"--mdimporterdir":        true,
	"--dictionarydir":        true,
	"--fontdir":              true,
	"--servicedir":           true,
	"--input-methoddir":      true,
	"--input_methoddir":      true,
	"--internet-plugindir":   true,
	"--internet_plugindir":   true,
	"--audio-unit-plugindir": true,
	"--audio_unit_plugindir": true,
	"--vst-plugindir":        true,
	"--vst_plugindir":        true,
	"--vst3-plugindir":       true,
	"--vst3_plugindir":       true,
	"--screen-saverdir":      true,
	"--screen_saverdir":      true,
	"--keyboard-layoutdir":   true,
	"--keyboard_layoutdir":   true,
}

// allowlistedCaskBoolFlags are Homebrew's documented boolean HOMEBREW_CASK_OPTS
// flags that do not disable macOS Gatekeeper protections.
var allowlistedCaskBoolFlags = map[string]bool{
	"--require-sha": true,
	"--no-binaries": true,
	"--binaries":    true,
}

func normalizeTapName(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}

func validateBrewTap(tap BrewTap) error {
	name := tap.Name
	if name == "" || strings.TrimSpace(name) != name {
		return fmt.Errorf("invalid Homebrew tap name %q: must be in user/repo form", name)
	}
	parts := strings.Split(name, "/")
	if len(parts) != 2 {
		return fmt.Errorf("invalid Homebrew tap name %q: must be in user/repo form", name)
	}
	userPart, repoPart := parts[0], parts[1]
	if !brewTapSegment.MatchString(userPart) || !brewTapSegment.MatchString(repoPart) ||
		strings.Contains(userPart, "..") || strings.Contains(repoPart, "..") {
		return fmt.Errorf("invalid Homebrew tap name %q: must be in user/repo form", name)
	}
	if strings.HasPrefix(strings.ToLower(repoPart), "homebrew-") {
		stripped := repoPart
		for strings.HasPrefix(strings.ToLower(stripped), "homebrew-") {
			stripped = stripped[len("homebrew-"):]
		}
		if !brewTapSegment.MatchString(stripped) {
			// Without the prefix no valid tap name is left to suggest.
			return fmt.Errorf("invalid Homebrew tap name %q: must be in user/repo form", name)
		}
		return fmt.Errorf("invalid Homebrew tap name %q: omit the homebrew- prefix (use %q)", name, userPart+"/"+stripped)
	}
	if tap.URL != "" {
		if err := validateTapURL(tap.URL); err != nil {
			return fmt.Errorf("invalid URL for Homebrew tap %q: %w", name, err)
		}
	}
	return nil
}

func validateTapURL(raw string) error {
	if strings.TrimSpace(raw) != raw || strings.ContainsAny(raw, " \t\r\n\x00") {
		return fmt.Errorf("tap URL %q must not contain whitespace or control characters", raw)
	}
	if strings.HasPrefix(raw, "-") {
		return fmt.Errorf("tap URL %q must use https://", raw)
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("parse tap URL %q: %w", raw, err)
	}
	if !strings.EqualFold(parsed.Scheme, "https") || parsed.Host == "" {
		return fmt.Errorf("tap URL %q must use https:// with a non-empty host", raw)
	}
	return nil
}

// extractPackageTap returns the user/repo tap prefix of a tap-qualified
// package name (user/repo/name), or ("", false) for an unqualified package.
func extractPackageTap(pkg string) (string, bool) {
	parts := strings.Split(pkg, "/")
	if len(parts) == 3 {
		return parts[0] + "/" + parts[1], true
	}
	return "", false
}

func validateCaskOptions(opts []string) error {
	for _, opt := range opts {
		if opt == "" || strings.ContainsAny(opt, " \t\r\n\x00\"'\\;|&<>`$") {
			return fmt.Errorf("unsupported Homebrew cask option %q: option contains disallowed whitespace or shell characters", opt)
		}
		if allowlistedCaskBoolFlags[opt] {
			continue
		}
		flag, value, hasEq := strings.Cut(opt, "=")
		if !hasEq {
			return fmt.Errorf("unsupported Homebrew cask option %q: allowed options are --<x>dir=PATH, --language=LANGS, --require-sha, --no-binaries, and --binaries", opt)
		}
		if flag == "--language" {
			if !brewCaskLangExpr.MatchString(value) {
				return fmt.Errorf("invalid Homebrew cask option %q: --language must list comma-separated language tags", opt)
			}
			continue
		}
		if !allowlistedCaskDirFlags[flag] {
			return fmt.Errorf("unsupported Homebrew cask option %q: allowed options are --<x>dir=PATH, --language=LANGS, --require-sha, --no-binaries, and --binaries", opt)
		}
		if value == "" || hasPathTraversal(value) {
			return fmt.Errorf("invalid Homebrew cask option %q: directory path must be non-empty and must not contain '..'", opt)
		}
	}
	return nil
}

func hasPathTraversal(p string) bool {
	for _, seg := range strings.FieldsFunc(p, func(r rune) bool { return r == '/' || r == '\\' }) {
		if seg == ".." {
			return true
		}
	}
	return false
}

func validateBrewSettings(settings BrewSettings) error {
	seen := make(map[string]string, len(settings.Taps))
	for _, tap := range settings.Taps {
		if err := validateBrewTap(tap); err != nil {
			return fmt.Errorf("invalid settings tap: %w", err)
		}
		key := normalizeTapName(tap.Name)
		if prevURL, exists := seen[key]; exists && prevURL != "" && tap.URL != "" && prevURL != tap.URL {
			return fmt.Errorf("conflicting URLs for Homebrew tap %q in settings", tap.Name)
		} else if !exists || (prevURL == "" && tap.URL != "") {
			seen[key] = tap.URL
		}
	}
	if err := validateCaskOptions(settings.CaskOptions); err != nil {
		return err
	}
	return nil
}

// collectUniqueTaps merges settings.Taps followed by item taps in declaration
// order, deduplicating by normalized tap name and rejecting conflicting custom
// URLs for the same tap.
func collectUniqueTaps(settingsTaps []BrewTap, items []resolvedBrewItem) ([]BrewTap, error) {
	var ordered []BrewTap
	index := make(map[string]int)
	add := func(tap BrewTap) error {
		key := normalizeTapName(tap.Name)
		if idx, exists := index[key]; exists {
			existing := ordered[idx]
			if existing.URL != "" && tap.URL != "" && existing.URL != tap.URL {
				return fmt.Errorf("conflicting URLs for Homebrew tap %q (%q vs %q)", tap.Name, existing.URL, tap.URL)
			}
			if existing.URL == "" && tap.URL != "" {
				ordered[idx].URL = tap.URL
			}
			return nil
		}
		index[key] = len(ordered)
		ordered = append(ordered, tap)
		return nil
	}
	for _, tap := range settingsTaps {
		if err := add(tap); err != nil {
			return nil, err
		}
	}
	for _, item := range items {
		if item.tap != nil {
			if err := add(*item.tap); err != nil {
				return nil, err
			}
		}
	}
	return ordered, nil
}

func brewSettingsEnv(settings BrewSettings, noninteractive, includeCaskOpts bool) []string {
	var env []string
	if noninteractive {
		env = append(env, "NONINTERACTIVE=1")
	}
	if settings.Analytics != nil && !*settings.Analytics {
		env = append(env, "HOMEBREW_NO_ANALYTICS=1")
	}
	if settings.NoAutoUpdate {
		env = append(env, "HOMEBREW_NO_AUTO_UPDATE=1")
	}
	if includeCaskOpts && len(settings.CaskOptions) > 0 {
		env = append(env, "HOMEBREW_CASK_OPTS="+strings.Join(settings.CaskOptions, " "))
	}
	return env
}

func (p *BrewPlugin) runBrewOutput(ctx context.Context, settings BrewSettings, args ...string) (string, error) {
	var stdout, stderr bytes.Buffer
	err := sdk.RunOperation(ctx, sdk.ExecutionRequest{
		Privilege: *userScope,
		Name:      p.brew,
		Args:      args,
		Env:       brewSettingsEnv(settings, false, false),
	}, sdk.OperationIO{Stdout: &stdout, Stderr: &stderr})
	if err != nil {
		_, _ = os.Stderr.Write(stderr.Bytes())
		return "", err
	}
	return stdout.String(), nil
}

func (p *BrewPlugin) listTappedRepos(ctx context.Context, settings BrewSettings) (map[string]bool, error) {
	out, err := p.runBrewOutput(ctx, settings, "tap")
	if err != nil {
		return nil, fmt.Errorf("list Homebrew taps: %w", err)
	}
	present := make(map[string]bool)
	for _, line := range strings.Split(out, "\n") {
		if name := normalizeTapName(line); name != "" {
			present[name] = true
		}
	}
	return present, nil
}

func (p *BrewPlugin) tapRemote(ctx context.Context, settings BrewSettings, name string) (string, error) {
	out, err := p.runBrewOutput(ctx, settings, "tap-info", "--json", name)
	if err != nil {
		return "", fmt.Errorf("read Homebrew tap %s remote: %w", name, err)
	}
	var info []struct {
		Remote string `json:"remote"`
	}
	if err := json.Unmarshal([]byte(out), &info); err != nil {
		return "", fmt.Errorf("decode Homebrew tap %s info: %w", name, err)
	}
	if len(info) != 1 || strings.TrimSpace(info[0].Remote) == "" {
		return "", fmt.Errorf("cannot verify Homebrew tap %s remote", name)
	}
	return strings.TrimSpace(info[0].Remote), nil
}

func normalizeTapRemote(remote string) string {
	remote = strings.TrimSuffix(strings.TrimRight(remote, "/"), ".git")
	if u, err := url.Parse(remote); err == nil && u.Host != "" {
		u.Host = strings.ToLower(u.Host)
		// GitHub owner and repository names are case-insensitive, and the
		// fallback remote is built from the lowercased tap key.
		if u.Host == "github.com" {
			u.Path = strings.ToLower(u.Path)
		}
		return u.String()
	}
	return remote
}

func (p *BrewPlugin) listInstalledFullNames(ctx context.Context, settings BrewSettings) ([]string, error) {
	out, err := p.runBrewOutput(ctx, settings, "list", "--full-name")
	if err != nil {
		return nil, fmt.Errorf("list installed Homebrew packages: %w", err)
	}
	var names []string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "==>") {
			continue
		}
		names = append(names, line)
	}
	return names, nil
}

func tapChange(tap BrewTap, action string, reason string) sdk.Change {
	ch := sdk.Change{
		Kind:   "repository",
		Action: action,
		Name:   tap.Name,
	}
	if tap.URL != "" || reason != "" {
		detail := make(map[string]any)
		if tap.URL != "" {
			detail["url"] = tap.URL
		}
		if reason != "" {
			detail["reason"] = reason
		}
		ch.Detail = detail
	}
	return ch
}

// ensureTaps taps every unique tap from settings and items that is not already
// present on the host, recording only taps newly added by DevEx in ownership.json.
// It holds the ownership lock only while it adds taps; a caller that installs
// tap-dependent packages afterwards must use lockTapsForInstall instead.
func (p *BrewPlugin) ensureTaps(ctx context.Context, cc *sdk.CommandContext, settings BrewSettings, items []resolvedBrewItem) (map[string]sdk.Change, error) {
	added, unlock, err := p.lockTapsForInstall(ctx, cc, settings, items)
	unlock()
	return added, err
}

// lockTapsForInstall ensures the taps like ensureTaps, but returns with the
// ownership lock still held so a concurrent cleanupOwnedTaps cannot untap a
// tap between the tap check and the package install that depends on it. The
// caller must call the returned unlock (always non-nil) when the install ends.
func (p *BrewPlugin) lockTapsForInstall(ctx context.Context, cc *sdk.CommandContext, settings BrewSettings, items []resolvedBrewItem) (map[string]sdk.Change, func(), error) {
	noop := func() {}
	taps, err := collectUniqueTaps(settings.Taps, items)
	if err != nil {
		return nil, noop, err
	}
	if len(taps) == 0 {
		return nil, noop, nil
	}

	unlock, err := p.lockOwnership()
	if err != nil {
		return nil, noop, err
	}
	added, err := p.ensureTapsLocked(ctx, cc, settings, taps)
	if err != nil {
		unlock()
		return nil, noop, err
	}
	return added, unlock, nil
}

// tapRecheckTimeout bounds the tap listing after a failed brew tap.
const tapRecheckTimeout = 30 * time.Second

// ensureTapsLocked adds the missing taps; the caller holds the ownership lock.
func (p *BrewPlugin) ensureTapsLocked(ctx context.Context, cc *sdk.CommandContext, settings BrewSettings, taps []BrewTap) (map[string]sdk.Change, error) {
	present, err := p.listTappedRepos(ctx, settings)
	if err != nil {
		return nil, err
	}
	st, err := p.loadOwnership()
	if err != nil {
		return nil, err
	}

	added := make(map[string]sdk.Change)
	for _, tap := range taps {
		key := normalizeTapName(tap.Name)
		if present[key] {
			// Pre-existing taps are never recorded as DevEx-owned.
			continue
		}
		args := []string{"tap", tap.Name}
		if tap.URL != "" {
			args = append(args, tap.URL)
		}
		// Persist intent before brew can change the host. Reset any stale remote
		// from a previous installation of this now-absent tap.
		st.Taps[key] = &ownedTap{URL: tap.URL}
		if err := p.saveOwnership(st); err != nil {
			return nil, err
		}
		cc.Progress("", fmt.Sprintf("Adding Homebrew tap %s", tap.Name), 20)
		if err := p.runBrew(ctx, settings, false, args...); err != nil {
			tapErr := fmt.Errorf("add Homebrew tap %s: %w", tap.Name, err)
			// A failing tap may still have created the repository. Recheck even
			// when ctx was cancelled, so a cancelled tap does not keep its intent.
			probeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), tapRecheckTimeout)
			current, listErr := p.listTappedRepos(probeCtx, settings)
			cancel()
			if listErr != nil || current[key] {
				return nil, errors.Join(tapErr, listErr)
			}
			delete(st.Taps, key)
			return nil, errors.Join(tapErr, p.saveOwnership(st))
		}
		remote, err := p.tapRemote(ctx, settings, tap.Name)
		if err != nil {
			return nil, err
		}
		st.Taps[key].Remote = remote
		if err := p.saveOwnership(st); err != nil {
			return nil, err
		}
		added[key] = tapChange(tap, "added", "")
	}
	return added, nil
}

// cleanupOwnedTaps untaps DevEx-owned taps referenced by uninstalled items when
// they are not pinned in settings.taps and have no remaining installed formulae
// or casks. Pre-existing user taps are never touched, and --force is never used.
func (p *BrewPlugin) cleanupOwnedTaps(ctx context.Context, cc *sdk.CommandContext, settings BrewSettings, items []resolvedBrewItem) (map[string]sdk.Change, error) {
	var referenced []BrewTap
	seen := make(map[string]bool)
	for _, item := range items {
		if item.tap == nil {
			continue
		}
		key := normalizeTapName(item.tap.Name)
		if !seen[key] {
			seen[key] = true
			referenced = append(referenced, *item.tap)
		}
	}
	if len(referenced) == 0 {
		return nil, nil
	}

	unlock, err := p.lockOwnership()
	if err != nil {
		return nil, err
	}
	defer unlock()

	st, err := p.loadOwnership()
	if err != nil {
		return nil, err
	}

	settingsTapSet := make(map[string]bool, len(settings.Taps))
	for _, t := range settings.Taps {
		settingsTapSet[normalizeTapName(t.Name)] = true
	}

	changes := make(map[string]sdk.Change)
	var candidates []BrewTap
	for _, tap := range referenced {
		key := normalizeTapName(tap.Name)
		if st.Taps[key] == nil {
			changes[key] = tapChange(tap, "skipped", "pre-existing user tap")
			continue
		}
		if settingsTapSet[key] {
			changes[key] = tapChange(tap, "skipped", "configured in settings.taps")
			continue
		}
		candidates = append(candidates, tap)
	}
	if len(candidates) == 0 {
		return changes, nil
	}

	installedNames, err := p.listInstalledFullNames(ctx, settings)
	if err != nil {
		return changes, err
	}
	inUse := make(map[string]bool)
	for _, pkg := range installedNames {
		if tapPrefix, ok := extractPackageTap(pkg); ok {
			inUse[normalizeTapName(tapPrefix)] = true
		}
	}

	var toUntap []BrewTap
	for _, tap := range candidates {
		key := normalizeTapName(tap.Name)
		if inUse[key] {
			changes[key] = tapChange(tap, "skipped", "still in use by installed packages")
			continue
		}
		toUntap = append(toUntap, tap)
	}
	if len(toUntap) == 0 {
		return changes, nil
	}

	present, err := p.listTappedRepos(ctx, settings)
	if err != nil {
		return changes, err
	}

	for _, tap := range toUntap {
		key := normalizeTapName(tap.Name)
		if present[key] {
			remote, err := p.tapRemote(ctx, settings, tap.Name)
			if err != nil {
				return changes, err
			}
			if normalizeTapRemote(remote) != normalizeTapRemote(st.Taps[key].expectedRemote(key)) {
				changes[key] = tapChange(tap, "skipped", "tap remote changed; not DevEx's tap")
			} else {
				cc.Progress("", fmt.Sprintf("Removing Homebrew tap %s", tap.Name), 85)
				if err := p.runBrew(ctx, settings, false, "untap", tap.Name); err != nil {
					return changes, fmt.Errorf("remove Homebrew tap %s: %w", tap.Name, err)
				}
				changes[key] = tapChange(tap, "removed", "")
			}
		}
		delete(st.Taps, key)
		if err := p.saveOwnership(st); err != nil {
			return changes, err
		}
	}
	return changes, nil
}
