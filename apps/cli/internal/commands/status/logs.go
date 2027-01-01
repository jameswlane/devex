package status

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// AnalyzeApplicationLogs parses recent application logs for errors and warnings
func AnalyzeApplicationLogs(ctx context.Context, app *types.AppConfig) []string {
	if InContainer(app) {
		return nil
	}
	var issues []string

	switch strings.ToLower(app.Name) {
	case "docker":
		// Analyze Docker daemon logs
		if dockerLogs := analyzeDockerLogs(ctx); len(dockerLogs) > 0 {
			issues = append(issues, dockerLogs...)
		}

	case "mysql":
		// Analyze MySQL error logs
		if mysqlLogs := analyzeMySQLLogs(ctx); len(mysqlLogs) > 0 {
			issues = append(issues, mysqlLogs...)
		}

	case "postgresql", "postgres":
		// Analyze PostgreSQL logs
		if pgLogs := analyzePostgreSQLLogs(ctx); len(pgLogs) > 0 {
			issues = append(issues, pgLogs...)
		}

	case "nginx":
		// Analyze Nginx error logs
		if nginxLogs := analyzeNginxLogs(ctx); len(nginxLogs) > 0 {
			issues = append(issues, nginxLogs...)
		}

	case "apache2", "httpd":
		// Analyze Apache error logs
		if apacheLogs := analyzeApacheLogs(ctx); len(apacheLogs) > 0 {
			issues = append(issues, apacheLogs...)
		}

	case "redis":
		// Analyze Redis logs
		if redisLogs := analyzeRedisLogs(ctx); len(redisLogs) > 0 {
			issues = append(issues, redisLogs...)
		}

	case "jenkins":
		// Analyze Jenkins logs
		if jenkinsLogs := analyzeJenkinsLogs(ctx); len(jenkinsLogs) > 0 {
			issues = append(issues, jenkinsLogs...)
		}
	}

	return issues
}

// errJournalUnreadable is the reason for a journal that this user may not read.
var errJournalUnreadable = errors.New("this user may not read the system's journal; root and members of the groups adm and systemd-journal may")

// journal returns the entries of the last hour for the units, at the priority
// or above it. A host without journalctl, or without a journal, has none.
func journal(ctx context.Context, priority string, units ...string) ([]string, error) {
	// Not -q: that also hides the note that other users' entries are left out.
	args := make([]string, 0, 5+2*len(units))
	args = append(args, "--since", "1 hour ago", "-p", priority, "--no-pager")
	for _, unit := range units {
		args = append(args, "-u", unit)
	}
	output, stderr, err := sdk.RunQuery(ctx, "journalctl", args...)
	switch {
	case errors.Is(err, exec.ErrNotFound), strings.Contains(stderr, "No journal files were found"):
		return nil, nil
	case containsAny(stderr, []string{"not seeing messages from other users", "insufficient permissions"}):
		return nil, errJournalUnreadable
	case err != nil:
		return nil, err
	}
	var entries []string
	for line := range strings.Lines(output) {
		// Lines such as "-- No entries --" and "-- Boot ... --" are notes.
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "-- ") {
			entries = append(entries, line)
		}
	}
	return entries, nil
}

// journalIssues returns the entries of the units that contain one of the
// words, after label.
func journalIssues(ctx context.Context, label string, units []string, words ...string) []string {
	entries, err := journal(ctx, "warning", units...)
	if err != nil {
		return []string{FailedCheck("service logs", err)}
	}
	var issues []string
	for _, entry := range entries {
		if containsAny(entry, words) {
			issues = append(issues, fmt.Sprintf("%s: %s", label, extractLogMessage(entry)))
		}
	}
	return issues
}

// logFileIssues returns the last entries of the first log file that exists and
// contain one of the words, after label.
func logFileIssues(ctx context.Context, label, lines string, paths []string, words ...string) []string {
	for _, path := range paths {
		if missing(path) {
			continue
		}
		output, err := ask(ctx, "tail", "-n", lines, hostRoot+path)
		if err != nil {
			return []string{FailedCheck(label+" logs", err)}
		}
		var issues []string
		for line := range strings.Lines(output) {
			if containsAny(line, words) && isRecentLogEntry(line) {
				issues = append(issues, fmt.Sprintf("%s: %s", label, extractLogMessage(line)))
			}
		}
		return issues
	}
	return nil
}

func containsAny(text string, words []string) bool {
	return slices.ContainsFunc(words, func(word string) bool { return strings.Contains(text, word) })
}

// AnalyzeSystemdLogs checks systemd service logs for a specific service
func AnalyzeSystemdLogs(ctx context.Context, serviceName string) []string {
	entries, err := journal(ctx, "err", serviceName)
	if err != nil {
		return []string{FailedCheck("service logs", err)}
	}
	var issues []string
	for _, entry := range entries {
		issues = append(issues, fmt.Sprintf("Service %s: %s", serviceName, extractLogMessage(entry)))
	}
	return issues
}

// analyzeDockerLogs checks Docker daemon logs for recent errors
func analyzeDockerLogs(ctx context.Context) []string {
	entries, err := journal(ctx, "err", "docker.service")
	if err != nil {
		return []string{FailedCheck("service logs", err)}
	}
	var issues []string
	for i, entry := range entries {
		if i == 3 { // Limit to first 3 errors
			issues = append(issues, fmt.Sprintf("Docker has %d additional errors in the last hour", len(entries)-3))
			break
		}
		if containsAny(entry, []string{"failed", "error"}) {
			issues = append(issues, fmt.Sprintf("Docker error: %s", extractLogMessage(entry)))
		}
	}
	return issues
}

// analyzeMySQLLogs checks MySQL error logs for recent issues
func analyzeMySQLLogs(ctx context.Context) []string {
	return logFileIssues(ctx, "MySQL", "100", []string{
		"/var/log/mysql/error.log",
		"/var/log/mysqld.log",
		"/var/lib/mysql/mysql-error.log",
	}, "[ERROR]", "[Warning]")
}

// analyzePostgreSQLLogs checks PostgreSQL logs for recent issues
func analyzePostgreSQLLogs(ctx context.Context) []string {
	return journalIssues(ctx, "PostgreSQL", []string{"postgresql.service"}, "ERROR", "FATAL")
}

// analyzeNginxLogs checks Nginx error logs
func analyzeNginxLogs(ctx context.Context) []string {
	return logFileIssues(ctx, "Nginx", "50", []string{"/var/log/nginx/error.log"}, "[error]", "[crit]")
}

// analyzeApacheLogs checks Apache error logs
func analyzeApacheLogs(ctx context.Context) []string {
	return logFileIssues(ctx, "Apache", "50", []string{
		"/var/log/apache2/error.log",
		"/var/log/httpd/error_log",
	}, "error]", "crit]") // Apache 2.4 writes the module first: [core:error]
}

// analyzeRedisLogs checks Redis logs for issues. Debian and its derivatives
// call the service redis-server.
func analyzeRedisLogs(ctx context.Context) []string {
	return journalIssues(ctx, "Redis", []string{"redis.service", "redis-server.service"}, "WARNING", "ERROR")
}

// analyzeJenkinsLogs checks Jenkins logs for issues
func analyzeJenkinsLogs(ctx context.Context) []string {
	return journalIssues(ctx, "Jenkins", []string{"jenkins.service"}, "WARNING", "ERROR", "SEVERE")
}

// extractLogMessage extracts the meaningful part of a log line
func extractLogMessage(logLine string) string {
	// Remove timestamp and common prefixes
	line := strings.TrimSpace(logLine)

	// Remove systemd journal prefix
	if idx := strings.Index(line, "]: "); idx != -1 {
		line = line[idx+3:]
	}

	// Limit message length
	if len(line) > 100 {
		line = line[:97] + "..."
	}

	return line
}

// logTimes are the formats in which MySQL, MariaDB, Nginx and Apache write the
// time of a log entry. Only MySQL gives the time zone.
var logTimes = []struct {
	pattern *regexp.Regexp
	layout  string
}{
	{regexp.MustCompile(`^\d{4}-\d\d-\d\dT\S+`), time.RFC3339Nano},
	{regexp.MustCompile(`^\d{4}-\d\d-\d\d +\d{1,2}:\d\d:\d\d`), "2006-01-02 15:04:05"},
	{regexp.MustCompile(`^\d{4}/\d\d/\d\d \d\d:\d\d:\d\d`), "2006/01/02 15:04:05"},
	{regexp.MustCompile(`^\[\w{3} \w{3} +\d+ \d\d:\d\d:\d\d[.\d]* \d{4}`), "[Mon Jan 2 15:04:05 2006"},
}

// isRecentLogEntry checks if a log entry is from the last hour. An entry
// whose time it can't read counts as recent.
func isRecentLogEntry(logLine string) bool {
	for _, format := range logTimes {
		found := strings.Join(strings.Fields(format.pattern.FindString(logLine)), " ")
		if at, err := time.ParseInLocation(format.layout, found, time.Local); err == nil {
			return time.Since(at) <= time.Hour
		}
	}
	return true
}
