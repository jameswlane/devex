package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"strings"
)

type scoopExport struct {
	Buckets []exportBucket
	Apps    []exportApp
}

type exportBucket struct {
	Name    string `json:"Name"`
	Source  string `json:"Source"`
	Updated string `json:"Updated"`
}

type exportApp struct {
	Name    string `json:"Name"`
	Version string `json:"Version"`
	Source  string `json:"Source"`
	Updated string `json:"Updated"`
	Info    string `json:"Info"`
}

// flexList decodes a JSON array, null, or a single JSON object (PowerShell 5.1
// ConvertTo-Json can emit an object instead of a 1-element array).
type flexList[T any] []T

func (l *flexList[T]) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*l = nil
		return nil
	}
	if trimmed[0] == '[' {
		var many []T
		if err := json.Unmarshal(trimmed, &many); err != nil {
			return err
		}
		*l = many
		return nil
	}
	var one T
	if err := json.Unmarshal(trimmed, &one); err != nil {
		return err
	}
	*l = []T{one}
	return nil
}

// extractJSONObject strips a UTF-8 BOM and skips leading non-JSON lines (such
// as PowerShell or Scoop warnings) before the first JSON object.
func extractJSONObject(raw string) ([]byte, error) {
	cleaned := strings.TrimPrefix(raw, "\uFEFF")
	offset := 0
	for offset < len(cleaned) {
		end := strings.IndexByte(cleaned[offset:], '\n')
		var line string
		next := len(cleaned)
		if end >= 0 {
			line = cleaned[offset : offset+end]
			next = offset + end + 1
		} else {
			line = cleaned[offset:]
		}
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "{") {
			idx := strings.IndexByte(cleaned[offset:], '{')
			return []byte(cleaned[offset+idx:]), nil
		}
		offset = next
	}
	return nil, fmt.Errorf("output contained no JSON object")
}

func parseExport(raw string) (scoopExport, error) {
	payload, err := extractJSONObject(raw)
	if err != nil {
		return scoopExport{}, fmt.Errorf("parse scoop export: %w", err)
	}

	var envelope map[string]json.RawMessage
	dec := json.NewDecoder(bytes.NewReader(payload))
	if err := dec.Decode(&envelope); err != nil {
		return scoopExport{}, fmt.Errorf("parse scoop export JSON: %w", err)
	}
	if envelope == nil {
		return scoopExport{}, fmt.Errorf("parse scoop export JSON: expected object, got null")
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return scoopExport{}, fmt.Errorf("parse scoop export JSON: unexpected trailing content")
	}

	var bucketsRaw, appsRaw json.RawMessage
	hasBuckets, hasApps := false, false
	for k, v := range envelope {
		switch strings.ToLower(k) {
		case "buckets":
			bucketsRaw, hasBuckets = v, true
		case "apps":
			appsRaw, hasApps = v, true
		}
	}
	// Scoop always writes both; a missing list must not read as "nothing there".
	if !hasBuckets || !hasApps {
		return scoopExport{}, fmt.Errorf("parse scoop export JSON: missing buckets or apps field")
	}

	var buckets flexList[exportBucket]
	if err := json.Unmarshal(bucketsRaw, &buckets); err != nil {
		return scoopExport{}, fmt.Errorf("parse scoop export buckets: %w", err)
	}
	var apps flexList[exportApp]
	if err := json.Unmarshal(appsRaw, &apps); err != nil {
		return scoopExport{}, fmt.Errorf("parse scoop export apps: %w", err)
	}
	return scoopExport{Buckets: buckets, Apps: apps}, nil
}

func hasInfoToken(info, token string) bool {
	for _, part := range strings.Split(info, ",") {
		if strings.EqualFold(strings.TrimSpace(part), token) {
			return true
		}
	}
	return false
}

func findUserApp(apps []exportApp, name string) (exportApp, bool) {
	for _, app := range apps {
		if hasInfoToken(app.Info, "Global install") {
			continue
		}
		if strings.EqualFold(app.Name, name) {
			return app, true
		}
	}
	return exportApp{}, false
}

func findGlobalApp(apps []exportApp, name string) (exportApp, bool) {
	for _, app := range apps {
		if !hasInfoToken(app.Info, "Global install") {
			continue
		}
		if strings.EqualFold(app.Name, name) {
			return app, true
		}
	}
	return exportApp{}, false
}

func findBucket(buckets []exportBucket, name string) (exportBucket, bool) {
	for _, b := range buckets {
		if strings.EqualFold(b.Name, name) {
			return b, true
		}
	}
	return exportBucket{}, false
}

var (
	scpRemotePattern = regexp.MustCompile(`^[A-Za-z0-9._-]+@[A-Za-z0-9._-]+:.+`)
	urlRemotePattern = regexp.MustCompile(`(?i)^(https?|ssh|git)://`)
)

func isRemoteSource(source string) bool {
	trimmed := strings.TrimSpace(source)
	return urlRemotePattern.MatchString(trimmed) || scpRemotePattern.MatchString(trimmed)
}

// safeURL hides user info, query and fragment, which can hold credentials, so
// that a URL can be printed or reported.
func safeURL(raw string) string {
	scheme, rest, found := strings.Cut(raw, "://")
	if !found {
		return raw
	}
	if end := strings.IndexAny(rest, "?#"); end >= 0 {
		rest = rest[:end+1] + "[redacted]"
	}
	authority, path, hasPath := strings.Cut(rest, "/")
	if at := strings.LastIndexByte(authority, '@'); at >= 0 {
		authority = "[redacted]" + authority[at:]
	}
	if hasPath {
		authority += "/" + path
	}
	return scheme + "://" + authority
}

// httpRemoteURL returns the address of an http(s) remote without credentials.
func httpRemoteURL(source string) (string, bool) {
	trimmed := strings.TrimSpace(source)
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Host == "" {
		return "", false
	}
	if !strings.EqualFold(parsed.Scheme, "https") && !strings.EqualFold(parsed.Scheme, "http") {
		return "", false
	}
	parsed.User, parsed.RawQuery, parsed.Fragment = nil, "", ""
	return parsed.String(), true
}

func normalizeRemoteURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	trimmed = strings.TrimRight(trimmed, "/")
	if strings.HasSuffix(strings.ToLower(trimmed), ".git") {
		trimmed = trimmed[:len(trimmed)-4]
		trimmed = strings.TrimRight(trimmed, "/")
	}
	parsed, err := url.Parse(trimmed)
	if err == nil && parsed.Host != "" {
		parsed.Scheme = strings.ToLower(parsed.Scheme)
		parsed.Host = strings.ToLower(parsed.Host)
		if parsed.Hostname() == "github.com" {
			parsed.Path = strings.ToLower(parsed.Path)
		}
		return parsed.String()
	}
	return trimmed
}

func verifyExistingBucket(existing exportBucket, declared resolvedBucket) error {
	source := strings.TrimSpace(existing.Source)
	if isRemoteSource(source) {
		if normalizeRemoteURL(source) == normalizeRemoteURL(declared.url) {
			return nil
		}
		return fmt.Errorf("scoop bucket %q already points to %s, not declared URL %s", declared.name, safeURL(source), declared.url)
	}
	knownURL, isKnown := knownBuckets[strings.ToLower(declared.name)]
	if isKnown && (declared.explicitURL == "" || normalizeRemoteURL(declared.explicitURL) == normalizeRemoteURL(knownURL)) {
		return nil
	}
	return fmt.Errorf("scoop bucket %q has local source %q instead of declared remote %s", declared.name, source, declared.url)
}

var ansiEscapePattern = regexp.MustCompile(`\x1b\[[0-9;]*[A-Za-z]`)

func stripANSI(s string) string {
	return ansiEscapePattern.ReplaceAllString(s, "")
}

type teeOutput struct {
	stdout string
	stderr string
}

func (o teeOutput) lines() []string {
	var out []string
	for _, stream := range []string{o.stdout, o.stderr} {
		if stream == "" {
			continue
		}
		for _, line := range strings.Split(stripANSI(stream), "\n") {
			if trimmed := strings.TrimSpace(line); trimmed != "" {
				out = append(out, trimmed)
			}
		}
	}
	return out
}

// updateOutputFailure detects exit-0 failures printed by Scoop's `scoop update`
// (libexec/scoop-update.ps1 and lib/buckets.ps1) that leave Scoop or bucket
// lists stale. Plain local non-git buckets ("is not a git repository. Skipped.")
// have nothing to refresh and are not failures.
func updateOutputFailure(out teeOutput) (string, bool) {
	for _, trimmed := range out.lines() {
		lower := strings.ToLower(trimmed)
		switch {
		case strings.Contains(lower, "update aborted"):
			return trimmed, true
		case strings.Contains(lower, "powershell 5 or later is required to run scoop"):
			return trimmed, true
		case strings.Contains(lower, "'main' bucket not found"):
			return trimmed, true
		case strings.Contains(lower, "failed to remove local 'main' bucket"):
			return trimmed, true
		case strings.Contains(lower, "failed to add remote 'main' bucket"):
			return trimmed, true
		case strings.Contains(lower, "update failed."):
			return trimmed, true
		// `git pull` failures without a fatal: or error: prefix; Scoop ignores
		// the exit code of a bucket's pull.
		case strings.HasPrefix(lower, "there is no tracking information for the current branch"),
			strings.HasPrefix(lower, "you are not currently on a branch"),
			strings.HasPrefix(lower, "your configuration specifies to merge with the ref"),
			strings.HasPrefix(lower, "automatic merge failed"):
			return trimmed, true
		case strings.HasPrefix(lower, "fatal:"), strings.HasPrefix(lower, "error:"):
			return trimmed, true
		}
	}
	return "", false
}

// isUpgradeAlreadyLatest matches Scoop's affirmative no-op lines for this exact
// app and version (libexec/scoop-update.ps1 lines 275 and 439).
func isUpgradeAlreadyLatest(out teeOutput, app, version string) bool {
	if app == "" || version == "" {
		return false
	}
	statusSuffix := version + " (latest version)"
	warnSuffix := "' (" + version + ") is already installed."
	const warnPrefix = "The latest version of '"

	for _, trimmed := range out.lines() {
		if prefix, rest, ok := strings.Cut(trimmed, ": "); ok {
			if strings.EqualFold(prefix, app) && rest == statusSuffix {
				return true
			}
		}
		body := trimmed
		if after, ok := strings.CutPrefix(body, "WARN "); ok {
			body = strings.TrimSpace(after)
		}
		if after, ok := strings.CutPrefix(body, warnPrefix); ok {
			if name, ok := strings.CutSuffix(after, warnSuffix); ok && strings.EqualFold(name, app) {
				return true
			}
		}
	}
	return false
}

// upgradeFailureLine extracts the most relevant diagnostic line from
// `scoop update <app>` output when an upgrade exits 0 without changing version.
func upgradeFailureLine(out teeOutput) string {
	lines := out.lines()
	for _, trimmed := range lines {
		lower := strings.ToLower(trimmed)
		switch {
		case strings.Contains(lower, "running process detected"),
			strings.Contains(lower, "are still running"),
			strings.Contains(lower, "no manifest available"),
			strings.Contains(lower, "is held to version"),
			strings.Contains(lower, "isn't installed"),
			strings.Contains(lower, "please reinstall it or fix the manifest"),
			strings.HasPrefix(lower, "error "),
			strings.HasPrefix(lower, "error:"),
			strings.HasPrefix(lower, "fatal:"):
			return trimmed
		}
	}
	for _, trimmed := range lines {
		if strings.HasPrefix(strings.ToLower(trimmed), "warn ") {
			return trimmed
		}
	}
	if len(lines) > 0 {
		return lines[len(lines)-1]
	}
	return ""
}
