package status

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// CheckSecurityAndUpdates validates security settings and checks for available updates
func CheckSecurityAndUpdates(ctx context.Context, app *types.AppConfig) []string {
	var issues []string

	// Check for security updates
	if securityUpdates := packageDiagnostics(ctx, app, sdk.CommandSecurityUpdates); len(securityUpdates) > 0 {
		issues = append(issues, securityUpdates...)
	}

	if InContainer(app) {
		return issues
	}

	// Application-specific security validations
	switch strings.ToLower(app.Name) {
	case "docker":
		if dockerSecurity := validateDockerSecurity(ctx); len(dockerSecurity) > 0 {
			issues = append(issues, dockerSecurity...)
		}

	case "mysql":
		if mysqlSecurity := validateMySQLSecurity(ctx); len(mysqlSecurity) > 0 {
			issues = append(issues, mysqlSecurity...)
		}

	case "postgresql", "postgres":
		if pgSecurity := validatePostgreSQLSecurity(ctx); len(pgSecurity) > 0 {
			issues = append(issues, pgSecurity...)
		}

	case "nginx":
		if nginxSecurity := validateNginxSecurity(); len(nginxSecurity) > 0 {
			issues = append(issues, nginxSecurity...)
		}

	case "apache2", "httpd":
		if apacheSecurity := validateApacheSecurity(); len(apacheSecurity) > 0 {
			issues = append(issues, apacheSecurity...)
		}

	case "redis":
		if redisSecurity := validateRedisSecurity(ctx); len(redisSecurity) > 0 {
			issues = append(issues, redisSecurity...)
		}

	case "ssh", "openssh":
		if sshSecurity := validateSSHSecurity(); len(sshSecurity) > 0 {
			issues = append(issues, sshSecurity...)
		}
	}

	return issues
}

// dockerInfo is the part of "docker system info" that the security checks read.
type dockerInfo struct {
	ServerVersion   string
	SecurityOptions []string
	RegistryConfig  struct {
		InsecureRegistryCIDRs []string
		IndexConfigs          map[string]struct{ Secure bool }
	}
}

// insecureRegistries reports whether Docker may use a registry without TLS.
// Docker always allows that for the loopback addresses.
func (info dockerInfo) insecureRegistries() bool {
	for _, index := range info.RegistryConfig.IndexConfigs {
		if !index.Secure {
			return true
		}
	}
	return slices.ContainsFunc(info.RegistryConfig.InsecureRegistryCIDRs, func(cidr string) bool {
		return cidr != "127.0.0.0/8" && cidr != "::1/128"
	})
}

// validateDockerSecurity checks Docker security configuration
func validateDockerSecurity(ctx context.Context) []string {
	var issues []string

	var info dockerInfo
	output, err := askDocker(ctx, "system", "info", "--format", "{{json .}}")
	if err == nil {
		err = json.Unmarshal([]byte(output), &info)
	}
	if err == nil && info.ServerVersion == "" { // such as Podman's docker command
		err = errors.New("the docker command did not describe a Docker engine")
	}
	if err != nil {
		issues = append(issues, FailedCheck("Docker security", err))
	} else {
		// Check if Docker daemon is running with secure defaults
		if options := strings.Join(info.SecurityOptions, " "); !strings.Contains(options, "apparmor") && !strings.Contains(options, "selinux") {
			issues = append(issues, "Docker missing mandatory access control (AppArmor/SELinux)")
		}
		if info.insecureRegistries() {
			issues = append(issues, "Docker configured with insecure registries")
		}
	}

	// Check Docker socket permissions
	if stat, err := os.Stat(hostRoot + "/var/run/docker.sock"); err == nil {
		mode := stat.Mode()
		if mode.Perm() != 0660 {
			issues = append(issues, "Docker socket has insecure permissions")
		}
	}

	return issues
}

// oldMySQL matches "mysql --version" for MySQL or MariaDB 5.5 and 5.6.
var oldMySQL = regexp.MustCompile(`\b(?:Ver|Distrib) 5\.[56]\.`)

// validateMySQLSecurity checks MySQL security configuration
func validateMySQLSecurity(ctx context.Context) []string {
	var issues []string

	// Check for default/weak MySQL users
	output, err := ask(ctx, "mysql", "-e", "SELECT User, Host FROM mysql.user WHERE User IN ('', 'root') AND Host='%';")
	if err != nil {
		issues = append(issues, FailedCheck("MySQL user accounts", err))
	} else if strings.Contains(output, "\n") { // More than just header
		issues = append(issues, "MySQL has insecure user accounts (root@% or anonymous users)")
	}

	// Check MySQL version for known vulnerabilities
	// This is a simplified check - in production you'd check against CVE databases
	version, err := ask(ctx, "mysql", "--version")
	if err != nil {
		issues = append(issues, FailedCheck("MySQL version", err))
	} else if oldMySQL.MatchString(version) {
		issues = append(issues, "MySQL version may have known security vulnerabilities")
	}

	return issues
}

// activeLines returns a configuration file with its comments left blank.
func activeLines(config string) string {
	var active strings.Builder
	for line := range strings.Lines(config) {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			line = "\n"
		}
		active.WriteString(line)
	}
	return active.String()
}

// includeLine matches the directive that Nginx, Apache and OpenSSH share.
var includeLine = regexp.MustCompile(`(?im)^\s*include(?:optional)?\s+(.+)$`)

// maxIncludeDepth stops files that include each other. OpenSSH allows 16.
const maxIncludeDepth = 16

// readServerConfig returns the active lines of a configuration file with the
// files it includes in their place, or "" when there is no such file. Relative
// includes start at root.
func readServerConfig(path, root string) (string, error) {
	return readIncludes(path, root, 0)
}

func readIncludes(path, root string, depth int) (string, error) {
	if depth > maxIncludeDepth {
		return "", fmt.Errorf("%s: more than %d files include each other", path, maxIncludeDepth)
	}
	content, err := readHostFile(path)
	if err != nil {
		return "", err
	}
	var config strings.Builder
	match := "Match all\n"
	for line := range strings.Lines(activeLines(content)) {
		if sshMatch.MatchString(line) {
			match = line
		}
		include := includeLine.FindStringSubmatch(line)
		if include == nil {
			config.WriteString(line)
			continue
		}
		for _, pattern := range strings.Fields(strings.TrimRight(include[1], "; \t\r\n")) {
			pattern = strings.Trim(pattern, `"'`)
			if !filepath.IsAbs(pattern) {
				pattern = filepath.Join(root, pattern)
			}
			files, err := hostFiles(pattern)
			if err != nil {
				return "", err
			}
			for _, file := range files {
				included, err := readIncludes(file, root, depth+1)
				if err != nil {
					return "", err
				}
				config.WriteString(included + "\n")
				// A Match block of OpenSSH ends with the file that it is in.
				if sshMatch.MatchString(included) {
					config.WriteString(match)
				}
			}
		}
	}
	return config.String(), nil
}

// hostFiles returns the files that match pattern.
func hostFiles(pattern string) ([]string, error) {
	// Glob does not say that it can't read a folder.
	if _, err := os.ReadDir(hostRoot + filepath.Dir(pattern)); errors.Is(err, os.ErrPermission) {
		return nil, err
	}
	matches, err := filepath.Glob(hostRoot + pattern)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", pattern, err)
	}
	var files []string
	for _, match := range matches {
		if info, err := os.Stat(match); err == nil && info.IsDir() {
			continue
		}
		files = append(files, strings.TrimPrefix(match, hostRoot))
	}
	return files, nil
}

// validatePostgreSQLSecurity checks PostgreSQL security configuration
func validatePostgreSQLSecurity(ctx context.Context) []string {
	var issues []string

	// Check PostgreSQL authentication methods. Never ask for a password.
	hbaFile, err := ask(ctx, "psql", "-w", "-c", "SHOW hba_file;", "-t")
	if err != nil { // the next query would fail for the same reason
		return []string{FailedCheck("PostgreSQL security", err)}
	}
	// Only the postgres user may read pg_hba.conf on most systems.
	if config, err := readHostFile(hbaFile); err != nil {
		issues = append(issues, FailedCheck("PostgreSQL authentication", err))
	} else {
		config = activeLines(config)
		if strings.Contains(config, "trust") {
			issues = append(issues, "PostgreSQL using insecure 'trust' authentication")
		}
		if strings.Contains(config, "0.0.0.0/0") {
			issues = append(issues, "PostgreSQL allowing connections from any IP address")
		}
	}

	// Check for superuser accounts
	superusers, err := ask(ctx, "psql", "-w", "-c", "SELECT rolname FROM pg_roles WHERE rolsuper = true;", "-t")
	if err != nil {
		issues = append(issues, FailedCheck("PostgreSQL superuser accounts", err))
	} else if strings.Contains(superusers, "\n") { // More than just postgres user
		issues = append(issues, "Multiple PostgreSQL superuser accounts detected")
	}

	return issues
}

// validateNginxSecurity checks Nginx security configuration
func validateNginxSecurity() []string {
	config, err := readServerConfig("/etc/nginx/nginx.conf", "/etc/nginx")
	if err != nil {
		return []string{FailedCheck("Nginx security", err)}
	}
	if config == "" {
		return nil
	}
	var issues []string

	// Check Nginx configuration for security headers
	securityHeaders := []string{
		"X-Frame-Options",
		"X-Content-Type-Options",
		"X-XSS-Protection",
		"Strict-Transport-Security",
	}

	missingHeaders := []string{}
	for _, header := range securityHeaders {
		if !strings.Contains(config, header) {
			missingHeaders = append(missingHeaders, header)
		}
	}

	if len(missingHeaders) > 0 {
		issues = append(issues, fmt.Sprintf("Nginx missing security headers: %s", strings.Join(missingHeaders, ", ")))
	}

	// Check for server tokens
	if !strings.Contains(config, "server_tokens off") {
		issues = append(issues, "Nginx server tokens not disabled (information disclosure)")
	}

	return issues
}

// apacheIndexes matches an Options directive that turns directory listings on.
var apacheIndexes = regexp.MustCompile(`(?im)^\s*Options\b.*[\s+]Indexes\b`)

// validateApacheSecurity checks Apache security configuration
func validateApacheSecurity() []string {
	// Check Apache configuration for security settings
	for _, server := range []struct{ config, root string }{
		{"/etc/apache2/apache2.conf", "/etc/apache2"},
		{"/etc/httpd/conf/httpd.conf", "/etc/httpd"},
	} {
		config, err := readServerConfig(server.config, server.root)
		if err != nil {
			return []string{FailedCheck("Apache security", err)}
		}
		if config == "" {
			continue
		}
		var issues []string

		// Check for server signature
		if !strings.Contains(config, "ServerSignature Off") {
			issues = append(issues, "Apache server signature not disabled")
		}

		// Check for server tokens
		if !strings.Contains(config, "ServerTokens Prod") {
			issues = append(issues, "Apache server tokens not set to production mode")
		}

		// Check for directory browsing
		if apacheIndexes.MatchString(config) {
			issues = append(issues, "Apache directory browsing may be enabled")
		}

		return issues
	}

	return nil
}

// redisSetting asks Redis for a setting. redis-cli exits 0 and prints the
// reason as its output when Redis refuses, for example without the password.
func redisSetting(ctx context.Context, name string) (string, error) {
	output, err := ask(ctx, "redis-cli", "CONFIG", "GET", name)
	if err != nil {
		return "", err
	}
	label, value, _ := strings.Cut(output, "\n")
	if strings.TrimSpace(label) != name {
		return "", fmt.Errorf("redis-cli CONFIG GET %s: %s", name, output)
	}
	return strings.TrimSpace(value), nil
}

// validateRedisSecurity checks Redis security configuration
func validateRedisSecurity(ctx context.Context) []string {
	var issues []string

	// Check Redis authentication
	password, err := redisSetting(ctx, "requirepass")
	if err != nil { // the next question would fail for the same reason
		return []string{FailedCheck("Redis security", err)}
	}
	if password == "" {
		issues = append(issues, "Redis authentication not configured")
	}

	// Check Redis bind configuration. "*" is Redis's own default.
	bind, err := redisSetting(ctx, "bind")
	if err != nil {
		issues = append(issues, FailedCheck("Redis network access", err))
	} else if addresses := strings.Fields(bind); slices.Contains(addresses, "0.0.0.0") || slices.Contains(addresses, "*") {
		issues = append(issues, "Redis bound to all interfaces (security risk)")
	}

	return issues
}

// sshMatch matches the line that starts a block for some connections only, or
// for all of them again.
var sshMatch = regexp.MustCompile(`(?im)^\s*Match\s+(.+)$`)

// sshSetting returns the values that a setting has for some connection. Outside
// Match blocks, OpenSSH uses the first value, or else its own default. A block
// overrides that for the connections it matches.
func sshSetting(config, name, fallback string) []string {
	setting := regexp.MustCompile(`(?i)^\s*` + name + `(?:\s+|\s*=\s*)"?([^\s"#]+)`)
	var global string
	var values []string
	conditional := false
	for line := range strings.Lines(config) {
		if match := sshMatch.FindStringSubmatch(line); match != nil {
			conditional = !strings.EqualFold(strings.TrimSpace(match[1]), "all")
			continue
		}
		match := setting.FindStringSubmatch(line)
		switch {
		case match == nil:
		case conditional:
			values = append(values, strings.ToLower(match[1]))
		case global == "":
			global = strings.ToLower(match[1])
		}
	}
	return append(values, cmp.Or(global, fallback))
}

// validateSSHSecurity checks SSH security configuration
func validateSSHSecurity() []string {
	config, err := readServerConfig("/etc/ssh/sshd_config", "/etc/ssh")
	if err != nil {
		return []string{FailedCheck("SSH security", err)}
	}
	if config == "" {
		return nil
	}

	var issues []string
	if slices.Contains(sshSetting(config, "PermitRootLogin", "prohibit-password"), "yes") {
		issues = append(issues, "SSH root login is enabled")
	}
	if slices.Contains(sshSetting(config, "PasswordAuthentication", "yes"), "yes") {
		issues = append(issues, "SSH password authentication enabled (prefer key-based)")
	}
	if slices.Contains(sshSetting(config, "PermitEmptyPasswords", "no"), "yes") {
		issues = append(issues, "SSH allows empty passwords")
	}
	if strings.Contains(sshSetting(config, "Protocol", "2")[0], "1") {
		issues = append(issues, "SSH using insecure Protocol 1")
	}
	if slices.Contains(sshSetting(config, "X11Forwarding", "no"), "yes") {
		issues = append(issues, "SSH X11 forwarding enabled (potential security risk)")
	}
	return issues
}
