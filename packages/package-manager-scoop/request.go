package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

const (
	errMissingScoop = "scoop is not installed or not on PATH; from a normal, non-administrator PowerShell, run `Set-ExecutionPolicy -ExecutionPolicy RemoteSigned -Scope CurrentUser` then `Invoke-RestMethod -Uri https://get.scoop.sh | Invoke-Expression`, then open a new terminal and retry"

	errGlobalUnsupported = "Scoop global/system scope is not supported: a global install needs an administrator terminal and changes every user's apps, and DevEx runs Scoop only as the current user"

	errElevatedScoop = "Scoop cannot run from an elevated (Administrator) terminal: Scoop installs into the current user's profile, and files created by an administrator cannot be updated or removed later by the user; open a normal, non-administrator terminal and retry"

	maxSegmentLength = 64
	maxQueryLength   = 128
	maxURLLength     = 2048
)

// knownBuckets mirrors Scoop v0.6.0 buckets.json so omitted URLs for built-in
// buckets are resolved explicitly for both `scoop bucket add` and policy checks.
var knownBuckets = map[string]string{
	"main":         "https://github.com/ScoopInstaller/Main",
	"extras":       "https://github.com/ScoopInstaller/Extras",
	"versions":     "https://github.com/ScoopInstaller/Versions",
	"nirsoft":      "https://github.com/ScoopInstaller/Nirsoft",
	"sysinternals": "https://github.com/ScoopInstaller/Sysinternals",
	"php":          "https://github.com/ScoopInstaller/PHP",
	"nerd-fonts":   "https://github.com/matthewjberger/scoop-nerd-fonts",
	"nonportable":  "https://github.com/ScoopInstaller/Nonportable",
	"java":         "https://github.com/ScoopInstaller/Java",
	"games":        "https://github.com/ScoopInstaller/Games",
}

// ScoopBucket declares a Scoop bucket under plugins.package-manager-scoop.buckets.
type ScoopBucket struct {
	Name string `json:"name" devex:"required,description=Scoop bucket name"`
	URL  string `json:"url,omitempty" devex:"source=url,description=HTTPS Git repository URL for the bucket (optional for Scoop's known buckets)"`
}

// ScoopItem is the per-item payload accepted by the Scoop plugin.
type ScoopItem struct {
	sdk.PackagesItem `devex:"describes=install|ensure-installed|update|upgrade"`
	Scope            string `json:"scope,omitempty" devex:"enum=user,description=Installation scope (only user is supported)"`
	Query            string `json:"query,omitempty" devex:"description=Search query string"`
}

func (i ScoopItem) effectivePackages() []string {
	if len(i.Packages) > 0 {
		return i.Packages
	}
	if i.ID != "" {
		return []string{i.ID}
	}
	return nil
}

func (i ScoopItem) itemID() string {
	if i.ID != "" {
		return i.ID
	}
	if len(i.Packages) > 0 {
		return i.Packages[0]
	}
	return i.Query
}

// ScoopSettings holds provider-wide settings for Scoop commands.
type ScoopSettings struct {
	sdk.SettingsBase
	Buckets []ScoopBucket `json:"buckets,omitempty" devex:"description=Scoop buckets ensured before installing packages"`
	Scope   string        `json:"scope,omitempty" devex:"enum=user,description=Installation scope (only user is supported)"`
	Query   string        `json:"query,omitempty" devex:"description=Search query string"`
}

type packageRef struct {
	raw    string
	bucket string
	app    string
}

// installBucket defaults bare package names to the main bucket so Scoop never
// picks another bucket or a local file matching the app name.
func (r packageRef) installBucket() string {
	if r.bucket != "" {
		return r.bucket
	}
	return "main"
}

func (r packageRef) installTarget() string {
	return r.installBucket() + "/" + r.app
}

type resolvedItem struct {
	id   string
	refs []packageRef
}

type resolvedBucket struct {
	name        string
	explicitURL string
	url         string
}

var (
	// Scoop's parse_app accepts [A-Za-z0-9._-]; we also forbid leading '-' or '.'.
	segmentPattern   = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]*$`)
	bucketURLCharset = regexp.MustCompile(`^[A-Za-z0-9:/._~-]+$`)
	searchCharset    = regexp.MustCompile(`^[A-Za-z0-9._ -]+$`)
)

// rejectRawGlobal catches global/-g flags in raw settings or items before
// StrictSettings decoding turns them into a generic unknown-field error.
func rejectRawGlobal(req sdk.Request) error {
	if req.Command == sdk.CommandSchema {
		return nil
	}
	if err := validateScope(req.Options.Scope); err != nil {
		return err
	}
	if err := checkJSONForGlobal(req.Settings); err != nil {
		return err
	}
	for _, raw := range req.Items {
		if err := checkJSONForGlobal(raw); err != nil {
			return err
		}
	}
	return nil
}

func checkJSONForGlobal(raw json.RawMessage) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return fmt.Errorf("scoop settings and items must be objects: %w", err)
	}
	for k := range fields {
		if strings.EqualFold(k, "global") || strings.EqualFold(k, "g") {
			return fmt.Errorf("%s", errGlobalUnsupported)
		}
		if strings.EqualFold(k, "options") {
			var opts map[string]json.RawMessage
			if json.Unmarshal(fields[k], &opts) == nil {
				for ok := range opts {
					if strings.EqualFold(ok, "global") || strings.EqualFold(ok, "g") {
						return fmt.Errorf("%s", errGlobalUnsupported)
					}
				}
			}
		}
	}
	return nil
}

func validateScope(scope string) error {
	trimmed := strings.TrimSpace(scope)
	if trimmed == "" || strings.EqualFold(trimmed, "user") {
		return nil
	}
	switch strings.ToLower(trimmed) {
	case "system", "machine", "global":
		return fmt.Errorf("%s", errGlobalUnsupported)
	default:
		return fmt.Errorf("unsupported Scoop scope %q: only user scope is supported", scope)
	}
}

func validateItemOptions(item ScoopItem) error {
	if err := validateScope(item.Scope); err != nil {
		return err
	}
	for k, v := range item.Options {
		if strings.EqualFold(k, "global") || strings.EqualFold(k, "g") {
			return fmt.Errorf("%s", errGlobalUnsupported)
		}
		if strings.EqualFold(k, "scope") {
			s, ok := v.(string)
			if !ok || strings.TrimSpace(s) == "" {
				return fmt.Errorf("option --scope requires user")
			}
			if err := validateScope(s); err != nil {
				return err
			}
			continue
		}
		return fmt.Errorf("unsupported Scoop option %q: native Scoop flags are not accepted", k)
	}
	return nil
}

func isValidSegment(seg string) bool {
	if seg == "" || len(seg) > maxSegmentLength {
		return false
	}
	if strings.HasSuffix(seg, ".") || strings.Contains(seg, "..") {
		return false
	}
	return segmentPattern.MatchString(seg)
}

func parsePackageRef(raw string) (packageRef, error) {
	if raw == "" || strings.TrimSpace(raw) != raw {
		return packageRef{}, fmt.Errorf("invalid Scoop package identifier %q: use <app> or <bucket>/<app>", raw)
	}
	if strings.HasPrefix(raw, "-") {
		return packageRef{}, fmt.Errorf("unsupported Scoop option %q: pass only package names (<app> or <bucket>/<app>)", raw)
	}
	if strings.Contains(raw, "://") || strings.ContainsAny(raw, `\:`) {
		return packageRef{}, fmt.Errorf("invalid Scoop package identifier %q: URLs and file paths are not supported; pass only <app> or <bucket>/<app>", raw)
	}
	if strings.Contains(raw, "@") {
		return packageRef{}, fmt.Errorf("invalid Scoop package identifier %q: @version pins are not supported; pass only <app> or <bucket>/<app>", raw)
	}
	if strings.HasSuffix(strings.ToLower(raw), ".json") {
		return packageRef{}, fmt.Errorf("invalid Scoop package identifier %q: manifest files are not supported; pass only <app> or <bucket>/<app>", raw)
	}

	parts := strings.Split(raw, "/")
	if len(parts) > 2 {
		return packageRef{}, fmt.Errorf("invalid Scoop package identifier %q: use <app> or <bucket>/<app>", raw)
	}

	var bucket, app string
	if len(parts) == 2 {
		bucket, app = parts[0], parts[1]
		if !isValidSegment(bucket) {
			return packageRef{}, fmt.Errorf("invalid Scoop bucket name in %q: use letters, digits, '-', '_', and '.' without leading '-' or '.'", raw)
		}
	} else {
		app = parts[0]
	}

	if !isValidSegment(app) {
		return packageRef{}, fmt.Errorf("invalid Scoop package identifier %q: use <app> or <bucket>/<app> with letters, digits, '-', '_', and '.'", raw)
	}
	if strings.EqualFold(app, "scoop") {
		return packageRef{}, fmt.Errorf("refusing Scoop package %q: managing Scoop itself through DevEx is not supported", raw)
	}

	return packageRef{raw: raw, bucket: bucket, app: app}, nil
}

func validateBucketURL(raw string) error {
	if raw == "" || strings.TrimSpace(raw) != raw || len(raw) > maxURLLength {
		return fmt.Errorf("bucket URL %q must be a valid https:// URL", safeURL(raw))
	}
	if strings.HasPrefix(raw, "-") {
		return fmt.Errorf("bucket URL %q must start with https://", safeURL(raw))
	}
	if strings.Contains(raw, "?") || strings.Contains(raw, "#") {
		return fmt.Errorf("bucket URL %q must not contain query parameters or fragments", safeURL(raw))
	}
	if !bucketURLCharset.MatchString(raw) {
		return fmt.Errorf("bucket URL %q contains disallowed characters", safeURL(raw))
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("bucket URL %q is not a valid URL", safeURL(raw))
	}
	if !strings.EqualFold(parsed.Scheme, "https") || parsed.Opaque != "" {
		return fmt.Errorf("bucket URL %q must use https://", safeURL(raw))
	}
	if parsed.User != nil {
		return fmt.Errorf("bucket URL %q must not contain user info", safeURL(raw))
	}
	if parsed.Host == "" || parsed.Hostname() == "" {
		return fmt.Errorf("bucket URL %q must include a host", safeURL(raw))
	}
	if parsed.Path == "" || parsed.Path == "/" || strings.Contains(parsed.Path, "..") {
		return fmt.Errorf("bucket URL %q must include a repository path", safeURL(raw))
	}
	return nil
}

func parseBuckets(buckets []ScoopBucket) ([]resolvedBucket, error) {
	if len(buckets) == 0 {
		return nil, nil
	}
	ordered := make([]resolvedBucket, 0, len(buckets))
	index := make(map[string]int, len(buckets))

	for _, b := range buckets {
		if !isValidSegment(b.Name) {
			return nil, fmt.Errorf("invalid Scoop bucket name %q: use letters, digits, '-', '_', and '.' without leading '-' or '.'", b.Name)
		}
		key := strings.ToLower(b.Name)
		resolvedURL := b.URL
		if resolvedURL == "" {
			known, ok := knownBuckets[key]
			if !ok {
				return nil, fmt.Errorf("scoop bucket %q is not a known bucket and requires an explicit https:// url", b.Name)
			}
			resolvedURL = known
		} else {
			if err := validateBucketURL(resolvedURL); err != nil {
				return nil, fmt.Errorf("invalid URL for Scoop bucket %q: %w", b.Name, err)
			}
		}

		if idx, exists := index[key]; exists {
			existing := ordered[idx]
			if normalizeRemoteURL(existing.url) != normalizeRemoteURL(resolvedURL) {
				return nil, fmt.Errorf("conflicting URLs for Scoop bucket %q: %s vs %s", b.Name, existing.url, resolvedURL)
			}
			continue
		}
		index[key] = len(ordered)
		ordered = append(ordered, resolvedBucket{
			name:        b.Name,
			explicitURL: b.URL,
			url:         resolvedURL,
		})
	}
	return ordered, nil
}

func validateBaseRequest(cc *sdk.CommandContext, settings ScoopSettings) ([]resolvedBucket, error) {
	if cc != nil {
		if err := validateScope(cc.Options.Scope); err != nil {
			return nil, err
		}
	}
	if err := validateScope(settings.Scope); err != nil {
		return nil, err
	}
	return parseBuckets(settings.Buckets)
}

func parsePackageRequest(cc *sdk.CommandContext, items []ScoopItem, settings ScoopSettings) ([]resolvedItem, []resolvedBucket, error) {
	buckets, err := validateBaseRequest(cc, settings)
	if err != nil {
		return nil, nil, err
	}
	if len(items) == 0 {
		return nil, nil, fmt.Errorf("no Scoop packages specified")
	}

	resolved := make([]resolvedItem, 0, len(items))
	for _, item := range items {
		if err := validateItemOptions(item); err != nil {
			return nil, nil, err
		}
		pkgs := item.effectivePackages()
		if len(pkgs) == 0 {
			return nil, nil, fmt.Errorf("no Scoop packages specified")
		}
		refs := make([]packageRef, 0, len(pkgs))
		for _, pkg := range pkgs {
			ref, err := parsePackageRef(pkg)
			if err != nil {
				return nil, nil, err
			}
			refs = append(refs, ref)
		}
		resolved = append(resolved, resolvedItem{id: item.itemID(), refs: refs})
	}
	return resolved, buckets, nil
}

func parseSearchQuery(cc *sdk.CommandContext, items []ScoopItem, settings ScoopSettings) (query, escaped string, err error) {
	if _, err := validateBaseRequest(cc, settings); err != nil {
		return "", "", err
	}

	var terms []string
	if strings.TrimSpace(settings.Query) != "" {
		terms = append(terms, strings.TrimSpace(settings.Query))
	}
	for _, item := range items {
		if err := validateItemOptions(item); err != nil {
			return "", "", err
		}
		if strings.TrimSpace(item.Query) != "" {
			terms = append(terms, strings.TrimSpace(item.Query))
			continue
		}
		for _, pkg := range item.effectivePackages() {
			if strings.TrimSpace(pkg) == "" {
				return "", "", fmt.Errorf("invalid Scoop search term %q", pkg)
			}
			terms = append(terms, strings.TrimSpace(pkg))
		}
	}
	if len(terms) == 0 {
		return "", "", fmt.Errorf("no search term specified")
	}

	query = strings.Join(terms, " ")
	if strings.HasPrefix(query, "-") || len(query) > maxQueryLength || !searchCharset.MatchString(query) {
		return "", "", fmt.Errorf("invalid Scoop search term %q: use only letters, digits, spaces, '-', '_', and '.'", query)
	}
	// Escape '.' so Scoop's default regex search treats dots literally.
	// Backslash before '.' passes unchanged through cmd.exe and PowerShell.
	escaped = strings.ReplaceAll(query, ".", `\.`)
	return query, escaped, nil
}
