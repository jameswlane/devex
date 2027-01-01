package status

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"

	"github.com/jameswlane/devex/apps/cli/internal/gitplugin"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/utils"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// hostRoot goes before every path the checks look at. It is only set in specs.
var hostRoot string

// missing reports whether nothing exists at path. A path in a folder this user
// may not enter isn't missing: /etc/redis on Debian is open to redis only.
func missing(path string) bool {
	_, err := os.Stat(hostRoot + path) // #nosec G703 -- read-only existence check
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

func allMissing(paths []string) bool {
	return !slices.ContainsFunc(paths, func(path string) bool { return !missing(path) })
}

// readHostFile returns the text of the file at path, or "" when there is none.
func readHostFile(path string) (string, error) {
	name := strings.TrimPrefix(filepath.ToSlash(filepath.Clean(path)), "/")
	content, err := fs.ReadFile(os.DirFS(hostRoot+"/"), name) // which refuses a name that leads out of the root
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) { // it has the name without the root
		err = &fs.PathError{Op: pathErr.Op, Path: hostRoot + path, Err: pathErr.Err}
	}
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return "", nil
	}
	return string(content), err
}

// globalGitConfig returns the files Git may read its global configuration from
// and the name to show for them.
func globalGitConfig(home string) (files []string, name string) {
	getenv := sdk.EnvForHome(home)
	if file := getenv("GIT_CONFIG_GLOBAL"); file != "" {
		return []string{file}, file
	}
	config := getenv("XDG_CONFIG_HOME")
	if config == "" {
		config = filepath.Join(home, ".config")
	}
	return []string{filepath.Join(home, ".gitconfig"), filepath.Join(config, filepath.FromSlash("git/config"))}, "~/.gitconfig"
}

// CheckFileIntegrity verifies that critical files for an application exist and are accessible
func CheckFileIntegrity(ctx context.Context, app *types.AppConfig) []string {
	if InContainer(app) {
		return nil
	}
	var issues []string

	switch strings.ToLower(app.Name) {
	case "docker":
		// Check critical Docker files
		criticalFiles := []string{
			"/var/run/docker.sock",
			"/etc/docker/daemon.json",
		}

		for _, file := range criticalFiles {
			if file == "/etc/docker/daemon.json" {
				// This file is optional, and Docker accepts an empty one
				if content, err := readHostFile(file); err != nil {
					issues = append(issues, FailedCheck("Docker daemon.json", err))
				} else if strings.TrimSpace(content) != "" && !json.Valid([]byte(content)) {
					issues = append(issues, fmt.Sprintf("Docker daemon.json is not valid JSON: %s", file))
				}
			} else {
				// Critical files must exist
				if missing(file) {
					issues = append(issues, fmt.Sprintf("Critical Docker file missing: %s", file))
				} else if _, err := os.Stat(hostRoot + file); os.IsPermission(err) {
					issues = append(issues, fmt.Sprintf("Permission denied accessing Docker file: %s", file))
				}
			}
		}

	case "git":
		// Check Git configuration files
		homeDir, _ := utils.GetHomeDir()
		if files, name := globalGitConfig(homeDir); allMissing(files) {
			issues = append(issues, fmt.Sprintf("Git configuration file missing (%s)", name))
		}

		path, err := gitplugin.ExcludesFile(ctx)
		if err != nil {
			issues = append(issues, err.Error())
		} else if path != "" && missing(path) {
			issues = append(issues, fmt.Sprintf("Global gitignore file missing: %s", path))
		}

	case "mysql":
		// Check MySQL configuration and data directory
		configFiles := []string{
			"/etc/mysql/mysql.conf.d/mysqld.cnf",
			"/etc/mysql/my.cnf",
			"/etc/my.cnf",
		}

		if allMissing(configFiles) {
			issues = append(issues, "MySQL configuration file not found")
		}

	case "postgresql", "postgres":
		// Check PostgreSQL configuration
		configDirs := []string{
			"/etc/postgresql",
			"/var/lib/postgresql",
		}
		// Fedora, openSUSE and Arch keep the configuration with the data.
		if !allMissing([]string{"/var/lib/pgsql", "/var/lib/postgres"}) {
			configDirs = nil
		}

		for _, dir := range configDirs {
			if missing(dir) {
				issues = append(issues, fmt.Sprintf("PostgreSQL directory missing: %s", dir))
			}
		}

	case "nginx":
		// Check Nginx configuration and log directories
		criticalPaths := []string{
			"/etc/nginx/nginx.conf",
			"/var/log/nginx",
			"/usr/share/nginx/html",
		}

		for _, path := range criticalPaths {
			if missing(path) {
				issues = append(issues, fmt.Sprintf("Nginx path missing: %s", path))
			}
		}

		// Test nginx configuration syntax
		if !nginxConfigValid(ctx) {
			issues = append(issues, "Nginx configuration syntax error")
		}

	case "apache2", "httpd":
		// Check Apache configuration
		configFiles := []string{
			"/etc/apache2/apache2.conf",
			"/etc/httpd/conf/httpd.conf",
		}

		if allMissing(configFiles) {
			issues = append(issues, "Apache configuration file not found")
		} else if !apacheConfigValid(ctx) {
			issues = append(issues, "Apache configuration syntax error")
		}

	case "redis":
		// Check Redis configuration
		configFiles := []string{
			"/etc/redis/redis.conf",
			"/etc/redis.conf",
		}

		if allMissing(configFiles) {
			issues = append(issues, "Redis configuration file not found")
		}

	case "jenkins":
		// Check Jenkins home directory
		home := jenkinsHome()
		if missing(home) {
			issues = append(issues, "Jenkins home directory missing")
		} else {
			// Check critical Jenkins files
			criticalFiles := []string{
				filepath.Join(home, "config.xml"),
				filepath.Join(home, "secrets"),
				filepath.Join(home, "plugins"),
			}

			for _, file := range criticalFiles {
				if missing(file) {
					issues = append(issues, fmt.Sprintf("Jenkins file/directory missing: %s", filepath.Base(file)))
				}
			}
		}

	case "node", "nodejs":
		// Check Node.js global modules directory
		homeDir, _ := utils.GetHomeDir()
		nodeModules := filepath.Join(homeDir, ".npm")
		if missing(nodeModules) {
			// Not critical, but worth noting
			issues = append(issues, "NPM cache directory not initialized")
		}

	case "python", "python3":
		// Check Python packages directory
		homeDir, _ := utils.GetHomeDir()
		pipCache := filepath.Join(homeDir, ".cache/pip")
		if missing(pipCache) {
			// Not critical, just informational
			issues = append(issues, "Python pip cache directory not initialized")
		}

	case "go":
		// Check Go workspace
		goPath := os.Getenv("GOPATH")
		if goPath == "" {
			homeDir, _ := utils.GetHomeDir()
			goPath = filepath.Join(homeDir, "go")
		}

		if missing(goPath) {
			issues = append(issues, "Go workspace directory missing")
		}
	}

	return issues
}

// jenkinsHome returns the folder Jenkins keeps its data in. The packages use
// /var/lib/jenkins. Without a package, Jenkins uses the user's home folder.
func jenkinsHome() string {
	if home := os.Getenv("JENKINS_HOME"); home != "" {
		return home
	}
	if home := "/var/lib/jenkins"; !missing(home) {
		return home
	}
	homeDir, _ := utils.GetHomeDir()
	return filepath.Join(homeDir, ".jenkins")
}

// SbinDir holds the servers' own commands. Debian leaves it out of a normal
// user's PATH. It is only changed in specs.
var SbinDir = "/usr/sbin"

// ServerCommand returns name, or its path when it is only in SbinDir.
func ServerCommand(name string) string {
	if _, err := exec.LookPath(name); err != nil {
		if path, err := exec.LookPath(filepath.Join(SbinDir, name)); err == nil {
			return path
		}
	}
	return name
}

// findServer makes cmd run the server's command from PATH, if it is there, or
// else from SbinDir.
func findServer(cmd *exec.Cmd) *exec.Cmd {
	cmd.Path, cmd.Err = exec.LookPath(ServerCommand(filepath.Base(cmd.Path)))
	return cmd
}

// nginxConfigValid runs nginx's own configuration test. The test also opens
// the PID and log files and reads TLS keys, which a normal user may not do.
// Stopping there says nothing about the configuration, so it isn't an error.
func nginxConfigValid(ctx context.Context) bool {
	output, err := findServer(exec.CommandContext(ctx, "/usr/sbin/nginx", "-t")).CombinedOutput()
	if err == nil {
		return true
	}
	// nginx stops at the first [emerg] line. Lower levels, such as the [alert]
	// for a log file it may not open, don't make the test fail.
	_, reason, _ := strings.Cut(string(output), "[emerg]")
	reason, _, _ = strings.Cut(reason, "\n")
	return strings.Contains(reason, "Permission denied")
}

// apacheUnreadable matches the file Apache's configuration test stopped at.
var apacheUnreadable = regexp.MustCompile(`file '([^']+)' does not exist or is empty`)

// apacheConfigValid runs Apache's own configuration test. The test says that a
// file, such as a TLS key, doesn't exist when this user may not look at it.
// Stopping there says nothing about the configuration, so it isn't an error.
func apacheConfigValid(ctx context.Context) bool {
	for _, test := range []*exec.Cmd{exec.CommandContext(ctx, "/usr/sbin/apache2ctl", "configtest"), exec.CommandContext(ctx, "/usr/sbin/httpd", "-t")} {
		output, err := findServer(test).CombinedOutput()
		if err == nil {
			return true
		}
		if m := apacheUnreadable.FindSubmatch(output); m != nil {
			if _, err := os.Stat(string(m[1])); errors.Is(err, os.ErrPermission) {
				return true
			}
		}
	}
	return false
}
