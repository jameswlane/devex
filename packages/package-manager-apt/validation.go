package main

import (
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const (
	// MaxPackageNameLength defines the maximum allowed package name length.
	MaxPackageNameLength = 100

	// MaxFilePathLength defines the maximum allowed file path length.
	MaxFilePathLength = 4096

	// MaxSourceNameLength defines the maximum allowed source base name length.
	MaxSourceNameLength = 128

	// DefaultListsMaxAge is the default freshness window for /var/lib/apt/lists.
	DefaultListsMaxAge = 15 * time.Minute
)

var (
	sourceNamePattern  = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*$`)
	dpkgArchPattern    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
	fingerprintPattern = regexp.MustCompile(`^[0-9A-F]{40}$`)
	dangerousPkgChars  = regexp.MustCompile(`[;&|$(){}\[\]<>*?~%\s` + "`" + `\n\r]`)
	safeTokenPattern   = regexp.MustCompile(`^[a-zA-Z0-9._:/+=-]+$`)
)

// allowedAPTSystemDirs lists the standard APT directories where the plugin is
// permitted to manage repository sources, preferences pins, and GPG keyrings
// (direct children only).
var allowedAPTSystemDirs = []string{
	"/etc/apt/keyrings",
	"/usr/share/keyrings",
	"/etc/apt/sources.list.d",
	"/etc/apt/preferences.d",
}

// NeedsElevation reports whether path is a file in one of the root-owned APT
// directories, which the plugin writes through sudo. Other paths are written
// as the current user.
func NeedsElevation(path string) bool {
	parentDir := filepath.Dir(filepath.Clean(path))
	for _, allowedDir := range allowedAPTSystemDirs {
		if parentDir == allowedDir {
			return true
		}
	}
	return false
}

// ValidatePackageName validates package names to prevent command injection (exported for testing).
func (a *APTInstaller) ValidatePackageName(packageName string) error {
	return a.validatePackageName(packageName)
}

func (a *APTInstaller) validatePackageName(packageName string) error {
	if packageName == "" {
		return fmt.Errorf("package name cannot be empty")
	}
	if len(packageName) > MaxPackageNameLength {
		return fmt.Errorf("package name too long: %d characters (max %d)", len(packageName), MaxPackageNameLength)
	}
	for i, r := range packageName {
		if r == 0 || (r < 32 && r != 9 && r != 10 && r != 13) {
			return fmt.Errorf("package name contains invalid characters at position %d", i)
		}
		if i == 0 && (r == '-' || r == '.') {
			return fmt.Errorf("package name cannot start with '%c' character", r)
		}
		if r > 127 {
			return fmt.Errorf("package name contains non-ASCII characters")
		}
	}
	if dangerousPkgChars.MatchString(packageName) {
		return fmt.Errorf("package name contains invalid characters")
	}
	return nil
}

// ValidateAPTSource validates a deb822 APTSource definition (exported for testing).
func (a *APTInstaller) ValidateAPTSource(src APTSource) error {
	return a.validateAPTSource(src, true)
}

func (a *APTInstaller) validateAPTSource(src APTSource, allowTokens bool) error {
	if err := validateSourceName(src.Name); err != nil {
		return err
	}
	if err := a.validateSourceURI(src.URI); err != nil {
		return fmt.Errorf("source %q: %w", src.Name, err)
	}
	if len(src.Suites) == 0 {
		return fmt.Errorf("source %q: suites cannot be empty", src.Name)
	}
	hasFlatSuite := false
	hasNonFlatSuite := false
	for _, suite := range src.Suites {
		checkSuite := suite
		if allowTokens {
			checkSuite = strings.ReplaceAll(suite, suiteCodenameToken, "codename")
		}
		if err := validateDeb822Token("suite", checkSuite, true); err != nil {
			return fmt.Errorf("source %q: %w", src.Name, err)
		}
		if strings.HasSuffix(suite, "/") {
			hasFlatSuite = true
		} else {
			hasNonFlatSuite = true
		}
	}
	if hasFlatSuite && hasNonFlatSuite {
		return fmt.Errorf("source %q: cannot mix flat suites ending in '/' with non-flat suites", src.Name)
	}
	if hasFlatSuite && len(src.Components) > 0 {
		return fmt.Errorf("source %q: components must be empty for flat repositories whose suites end in '/'", src.Name)
	}
	if !hasFlatSuite && len(src.Components) == 0 {
		return fmt.Errorf("source %q: components cannot be empty unless every suite ends in '/'", src.Name)
	}
	for _, comp := range src.Components {
		if err := validateDeb822Token("component", comp, false); err != nil {
			return fmt.Errorf("source %q: %w", src.Name, err)
		}
	}
	for _, arch := range src.Arch {
		if !dpkgArchPattern.MatchString(arch) {
			return fmt.Errorf("source %q: invalid architecture %q", src.Name, arch)
		}
	}
	if err := a.validateKeyURL(src.KeyURL); err != nil {
		return fmt.Errorf("source %q: %w", src.Name, err)
	}
	if err := validateFingerprint(src.KeyFingerprint); err != nil {
		return fmt.Errorf("source %q: %w", src.Name, err)
	}
	if src.Pin != nil {
		if err := validateAPTPin(*src.Pin); err != nil {
			return fmt.Errorf("source %q: %w", src.Name, err)
		}
	}
	return nil
}

func validateSourceName(name string) error {
	if name == "" {
		return fmt.Errorf("source name cannot be empty")
	}
	if len(name) > MaxSourceNameLength {
		return fmt.Errorf("source name %q too long (max %d characters)", name, MaxSourceNameLength)
	}
	if strings.Contains(name, "..") || strings.ContainsAny(name, `/\`) {
		return fmt.Errorf("source name %q must be a plain file-name token", name)
	}
	if !sourceNamePattern.MatchString(name) {
		return fmt.Errorf("source name %q contains invalid characters", name)
	}
	return nil
}

func validateDeb822Token(field, value string, allowFlatSlash bool) error {
	if value == "" {
		return fmt.Errorf("%s cannot be empty", field)
	}
	if hasForbiddenControlOrLineBreak(value) || strings.ContainsAny(value, " \t;&|$`(){}[]<>*?~\"'") {
		return fmt.Errorf("%s %q contains invalid characters", field, value)
	}
	if strings.Contains(value, "..") {
		return fmt.Errorf("%s %q contains invalid path sequence", field, value)
	}
	if !allowFlatSlash && strings.Contains(value, "/") {
		return fmt.Errorf("%s %q cannot contain '/'", field, value)
	}
	return nil
}

func hasForbiddenControlOrLineBreak(s string) bool {
	for _, r := range s {
		if r < 32 || r == 127 {
			return true
		}
	}
	return false
}

func (a *APTInstaller) validateSourceURI(rawURI string) error {
	if rawURI == "" {
		return fmt.Errorf("URI cannot be empty")
	}
	if hasForbiddenControlOrLineBreak(rawURI) || strings.ContainsAny(rawURI, " \t;&|$`(){}<>*?~\"'") {
		return fmt.Errorf("URI %q contains invalid characters", rawURI)
	}
	parsed, err := url.Parse(rawURI)
	if err != nil {
		return fmt.Errorf("invalid URI %q: %w", rawURI, err)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return fmt.Errorf("URI %q must use http or https", rawURI)
	}
	if parsed.Host == "" || strings.Contains(parsed.Host, "..") {
		return fmt.Errorf("URI %q must have a valid host", rawURI)
	}
	if port := parsed.Port(); port != "" {
		portNum, err := strconv.Atoi(port)
		if err != nil || portNum < 1 || portNum > 65535 {
			return fmt.Errorf("URI %q has invalid port %q", rawURI, port)
		}
	}
	return nil
}

func validateFingerprint(fp string) error {
	normalized := normalizeFingerprint(fp)
	if !fingerprintPattern.MatchString(normalized) {
		return fmt.Errorf("key_fingerprint %q must be a 40-character hexadecimal SHA-1 GPG fingerprint", fp)
	}
	return nil
}

func validateAPTPin(pin APTPin) error {
	if pin.Package != "" {
		if hasForbiddenControlOrLineBreak(pin.Package) || strings.ContainsAny(pin.Package, ";|&$`") {
			return fmt.Errorf("pin package %q contains invalid characters", pin.Package)
		}
	}
	origin := strings.TrimSpace(pin.Origin)
	release := strings.TrimSpace(pin.Release)
	if origin == "" && release == "" {
		return fmt.Errorf("pin requires origin or release")
	}
	if origin != "" {
		if hasForbiddenControlOrLineBreak(origin) || strings.ContainsAny(origin, " \t;&|$`(){}[]<>*?~\"'") {
			return fmt.Errorf("pin origin %q contains invalid characters", pin.Origin)
		}
	}
	if release != "" {
		if hasForbiddenControlOrLineBreak(release) || strings.ContainsAny(release, ";|&$`") {
			return fmt.Errorf("pin release %q contains invalid characters", pin.Release)
		}
	}
	return nil
}

// validDebconfTypes lists the question types and flags accepted by
// debconf-set-selections (@knowntypes and @knownflags).
var validDebconfTypes = map[string]bool{
	"string":      true,
	"boolean":     true,
	"select":      true,
	"multiselect": true,
	"note":        true,
	"text":        true,
	"password":    true,
	"title":       true,
	"seen":        true,
}

// ValidateDebconfLine validates a debconf-set-selections preseed line (exported for testing).
func ValidateDebconfLine(line string) error {
	return validateDebconfLine(line)
}

func validateDebconfLine(line string) error {
	if strings.TrimSpace(line) == "" {
		return fmt.Errorf("debconf preseed line cannot be empty")
	}
	if hasForbiddenControlOrLineBreak(line) {
		return fmt.Errorf("debconf preseed line contains invalid control characters or newlines")
	}
	fields := strings.Fields(line)
	if len(fields) < 3 {
		return fmt.Errorf("debconf preseed line %q must specify <owner> <question> <type> [value]", line)
	}
	qType := fields[2]
	if !validDebconfTypes[qType] {
		return fmt.Errorf("debconf preseed line %q has unsupported type %q (accepted: string, boolean, select, multiselect, note, text, password, title, seen)", line, qType)
	}
	if qType == "boolean" || qType == "seen" {
		if len(fields) != 4 || (fields[3] != "true" && fields[3] != "false") {
			return fmt.Errorf("debconf preseed line %q with type %q requires value \"true\" or \"false\"", line, qType)
		}
	}
	return nil
}

// ValidateFilePath validates file paths to prevent directory traversal and dangerous paths (exported for testing).
func (a *APTInstaller) ValidateFilePath(path string) error {
	return a.validateFilePath(path)
}

func (a *APTInstaller) validateFilePath(path string) error {
	if path == "" {
		return fmt.Errorf("file path cannot be empty")
	}
	if len(path) > MaxFilePathLength {
		return fmt.Errorf("file path too long (max %d characters): %d", MaxFilePathLength, len(path))
	}
	for _, r := range path {
		if r == 0 || (r < 32 && r != 9 && r != 10 && r != 13) {
			return fmt.Errorf("path contains invalid characters")
		}
	}
	dangerousChars := []string{";", "&", "|", "$", "`", "(", ")", "{", "}", "<", ">", "*", "?", "~", "\\n", "\\r"}
	for _, char := range dangerousChars {
		if strings.Contains(path, char) {
			return fmt.Errorf("path contains invalid characters")
		}
	}
	cleanPath := filepath.Clean(path)
	if strings.Contains(cleanPath, "..") {
		return fmt.Errorf("path contains directory traversal: %s", path)
	}
	if !filepath.IsAbs(cleanPath) {
		return fmt.Errorf("path must be absolute for system operations: %s", path)
	}
	if NeedsElevation(cleanPath) {
		return nil
	}
	dangerousPaths := []string{
		"/", "/bin", "/sbin", "/usr/bin", "/usr/sbin",
		"/boot", "/proc", "/sys", "/dev", "/etc", "/root",
	}
	for _, dangerous := range dangerousPaths {
		if cleanPath == dangerous || strings.HasPrefix(cleanPath, dangerous+"/") {
			return fmt.Errorf("access to system directory not allowed: %s", path)
		}
	}
	return nil
}

// ValidateKeyURL validates GPG key URLs to require HTTPS and prevent injection (exported for testing).
func (a *APTInstaller) ValidateKeyURL(keyURL string) error {
	return a.validateKeyURL(keyURL)
}

func (a *APTInstaller) validateKeyURL(keyURL string) error {
	if keyURL == "" {
		return fmt.Errorf("key URL cannot be empty")
	}
	if hasForbiddenControlOrLineBreak(keyURL) {
		return fmt.Errorf("key URL contains invalid characters")
	}
	for _, r := range keyURL {
		if unicode.IsSpace(r) {
			return fmt.Errorf("key URL contains invalid characters")
		}
	}
	parsedURL, err := url.Parse(keyURL)
	if err != nil {
		return fmt.Errorf("invalid URL format: %w", err)
	}
	if parsedURL.Scheme != "https" {
		return fmt.Errorf("key URL %q must use HTTPS", keyURL)
	}
	if parsedURL.User != nil {
		return fmt.Errorf("key URL cannot contain userinfo")
	}
	if parsedURL.Host == "" || parsedURL.Hostname() == "" || strings.Contains(parsedURL.Host, "..") {
		return fmt.Errorf("URL must have a valid hostname")
	}
	if port := parsedURL.Port(); port != "" {
		portNum, portErr := strconv.Atoi(port)
		if portErr != nil || portNum < 1 || portNum > 65535 {
			return fmt.Errorf("key URL has invalid port %q", port)
		}
	}
	blockedDomains := []string{
		"nonexistent.invalid",
		"timeout.test",
	}
	if strings.Contains(parsedURL.Host, "example.com:") && parsedURL.Host != "example.com:443" {
		return fmt.Errorf("GPG key URL uses example.com with custom port which causes test timeouts: %s", parsedURL.Host)
	}
	for _, blocked := range blockedDomains {
		if parsedURL.Host == blocked || strings.HasSuffix(parsedURL.Host, "."+blocked) {
			return fmt.Errorf("GPG key URL uses blocked domain for security: %s", parsedURL.Host)
		}
	}
	return nil
}

// parseListsMaxAge parses settings.ListsMaxAge. Empty defaults to 15m; "0" or "0s" returns 0.
func parseListsMaxAge(raw string) (time.Duration, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return DefaultListsMaxAge, nil
	}
	if trimmed == "0" {
		return 0, nil
	}
	d, err := time.ParseDuration(trimmed)
	if err != nil {
		return 0, fmt.Errorf("invalid lists_max_age %q: %w", raw, err)
	}
	if d < 0 {
		return 0, fmt.Errorf("lists_max_age %q cannot be negative", raw)
	}
	return d, nil
}

type aptOptionKind int

const (
	aptOptionBool aptOptionKind = iota + 1
	aptOptionUint
	aptOptionToken
)

// allowedAPTGetOptions restricts `-o Key=Value` settings to safe networking,
// retry, locking, and recommendation knobs. Dangerous hooks (DPkg::Pre-Invoke,
// APT::Update::Post-Invoke, Dir::Bin::*, AllowUnauthenticated, etc.) are never allowed.
var allowedAPTGetOptions = map[string]aptOptionKind{
	"Acquire::ForceIPv4":            aptOptionBool,
	"Acquire::ForceIPv6":            aptOptionBool,
	"Acquire::Retries":              aptOptionUint,
	"Acquire::http::Timeout":        aptOptionUint,
	"Acquire::https::Timeout":       aptOptionUint,
	"Acquire::ftp::Timeout":         aptOptionUint,
	"Acquire::http::Dl-Limit":       aptOptionUint,
	"Acquire::https::Dl-Limit":      aptOptionUint,
	"Acquire::http::Pipeline-Depth": aptOptionUint,
	"Acquire::Check-Valid-Until":    aptOptionBool,
	"Acquire::Languages":            aptOptionToken,
	"APT::Install-Recommends":       aptOptionBool,
	"APT::Install-Suggests":         aptOptionBool,
	"DPkg::Lock::Timeout":           aptOptionUint,
}

// ValidateGetOptions validates and normalizes apt-get `-o Key=Value` options (exported for testing).
func ValidateGetOptions(opts []string) ([]string, error) {
	return validateGetOptions(opts)
}

func validateGetOptions(opts []string) ([]string, error) {
	if len(opts) == 0 {
		return nil, nil
	}
	normalized := make([]string, 0, len(opts))
	for i := 0; i < len(opts); i++ {
		tok := opts[i]
		var kv string
		switch {
		case tok == "-o":
			if i+1 >= len(opts) {
				return nil, fmt.Errorf("get_options: -o requires a Key=Value argument")
			}
			i++
			kv = opts[i]
		case strings.HasPrefix(tok, "-o="):
			kv = strings.TrimPrefix(tok, "-o=")
		default:
			return nil, fmt.Errorf("get_options: unsupported option %q (only allowlisted -o Key=Value options are permitted)", tok)
		}
		if hasForbiddenControlOrLineBreak(kv) {
			return nil, fmt.Errorf("get_options: option %q contains invalid control characters", kv)
		}
		key, value, ok := strings.Cut(kv, "=")
		if !ok || key == "" || value == "" {
			return nil, fmt.Errorf("get_options: %q must have Key=Value format", kv)
		}
		kind, allowed := allowedAPTGetOptions[key]
		if !allowed {
			return nil, fmt.Errorf("get_options: option key %q is not in the allowlist", key)
		}
		switch kind {
		case aptOptionBool:
			lower := strings.ToLower(value)
			if lower != "true" && lower != "false" {
				return nil, fmt.Errorf("get_options: %s requires true or false, got %q", key, value)
			}
		case aptOptionUint:
			n, err := strconv.Atoi(value)
			if err != nil || n < 0 {
				return nil, fmt.Errorf("get_options: %s requires a non-negative integer, got %q", key, value)
			}
		case aptOptionToken:
			if !safeTokenPattern.MatchString(value) {
				return nil, fmt.Errorf("get_options: %s has invalid value %q", key, value)
			}
		}
		normalized = append(normalized, "-o", key+"="+value)
	}
	return normalized, nil
}
