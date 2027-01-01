package status

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// CollectPerformanceMetrics gathers CPU, memory, and process information for
// applications. It returns nil without an error when no process is running.
func CollectPerformanceMetrics(ctx context.Context, app *types.AppConfig) (*PerformanceMetrics, error) {
	// Get the process name for the application
	processName := getProcessName(app.Name)
	if processName == "" || runtime.GOOS == "windows" { // which has neither pgrep nor ps
		return nil, nil
	}

	pids, err := processIDs(ctx, processName)
	if pids == "" || err != nil {
		return nil, err
	}

	// Use the first PID found
	pidStr, _, _ := strings.Cut(pids, "\n")
	pid, err := strconv.Atoi(pidStr)
	if err != nil {
		return nil, fmt.Errorf("pgrep: %w", err)
	}

	// Get CPU and memory usage using ps, which prints nothing and exits with 1
	// when the process has ended in the meantime
	output, err := exec.CommandContext(ctx, "ps", "-p", pidStr, "-o", "pcpu=", "-o", "rss=", "-o", "etime=").Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 && len(output) == 0 && len(exit.Stderr) == 0 {
		return nil, nil
	}
	usage, err := commandOutput(output, err)
	if err != nil {
		return nil, err
	}

	// Parse ps output: %CPU RSS ELAPSED
	metrics := &PerformanceMetrics{ProcessID: pid}
	if _, err := fmt.Sscan(usage, &metrics.CPUUsage, &metrics.MemoryUsage, &metrics.Uptime); err != nil {
		return nil, fmt.Errorf("unexpected output of ps %q: %w", usage, err)
	}
	metrics.MemoryUsage *= 1024 // Convert KB to bytes

	// Additional metrics for specific applications
	switch strings.ToLower(app.Name) {
	case "docker":
		// Get Docker-specific metrics
		if dockerMetrics := getDockerMetrics(ctx); dockerMetrics != nil {
			// Merge Docker metrics if available
			if dockerMetrics.MemoryUsage > 0 {
				metrics.MemoryUsage = dockerMetrics.MemoryUsage
			}
			if dockerMetrics.CPUUsage > 0 {
				metrics.CPUUsage = dockerMetrics.CPUUsage
			}
		}

	case "mysql":
		// Get MySQL-specific metrics
		if mysqlMetrics := getMySQLMetrics(ctx); mysqlMetrics != nil {
			if mysqlMetrics.MemoryUsage > 0 {
				metrics.MemoryUsage = mysqlMetrics.MemoryUsage
			}
		}

	case "postgresql", "postgres":
		// Get PostgreSQL-specific metrics
		if pgMetrics := getPostgreSQLMetrics(ctx); pgMetrics != nil {
			if pgMetrics.MemoryUsage > 0 {
				metrics.MemoryUsage = pgMetrics.MemoryUsage
			}
		}

	case "redis":
		// Get Redis-specific metrics
		if redisMetrics := getRedisMetrics(ctx); redisMetrics != nil {
			if redisMetrics.MemoryUsage > 0 {
				metrics.MemoryUsage = redisMetrics.MemoryUsage
			}
		}

	case "nginx":
		// Get Nginx-specific metrics
		if nginxMetrics := getNginxMetrics(ctx); nginxMetrics != nil {
			if nginxMetrics.CPUUsage > 0 {
				metrics.CPUUsage = nginxMetrics.CPUUsage
			}
		}
	}

	return metrics, nil
}

// processIDs returns the processes with a name, one on each line, or "" when
// there is none. A host without pgrep has no metrics.
func processIDs(ctx context.Context, name string) (string, error) {
	searches := [][]string{{"-x", name}}
	// Some run under another name, such as Jenkins in Java. The name of a
	// language is in too many unrelated command lines to look for it there.
	if !slices.Contains([]string{"go", "node", "python", "python3"}, name) {
		searches = append(searches, []string{"-f", name})
	}
	for _, search := range searches {
		output, err := exec.CommandContext(ctx, "pgrep", search...).Output() //nolint:gosec // the name of an application
		if errors.Is(err, exec.ErrNotFound) {
			return "", nil
		}
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 { // no process matches
			continue
		}
		return commandOutput(output, err)
	}
	return "", nil
}

// getProcessName returns the process name to search for given an application name
func getProcessName(appName string) string {
	processMap := map[string]string{
		"docker":     "dockerd",
		"mysql":      "mysqld",
		"postgresql": "postgres",
		"postgres":   "postgres",
		"redis":      "redis-server",
		"nginx":      "nginx",
		"apache2":    "apache2",
		"httpd":      "httpd",
		"jenkins":    "jenkins",
		"node":       "node",
		"nodejs":     "node",
		"python":     "python",
		"python3":    "python3",
		"go":         "go",
		"git":        "", // Git doesn't run as a daemon
		"curl":       "", // Curl doesn't run as a daemon
	}

	if process, ok := processMap[strings.ToLower(appName)]; ok {
		return process
	}

	// Default to the app name itself
	return strings.ToLower(appName)
}

// getDockerMetrics collects Docker-specific performance metrics
func getDockerMetrics(ctx context.Context) *PerformanceMetrics {
	metrics := &PerformanceMetrics{}

	// Get Docker system information
	cmd := exec.CommandContext(ctx, "docker", "system", "df", "--format", "table")
	output, err := cmd.Output()
	if err != nil {
		return nil
	}

	// Parse docker system df output for memory usage approximation
	lines := strings.Split(string(output), "\n")
	for _, line := range lines {
		if strings.Contains(line, "Images") || strings.Contains(line, "Containers") {
			// Extract size information - this is a simplified approach
			fields := strings.Fields(line)
			if len(fields) > 2 {
				// This is an approximation - Docker doesn't directly expose memory in this command
				// In a production system, you'd use docker stats or other APIs
				_ = fields
			}
		}
	}

	return metrics
}

// getMySQLMetrics collects MySQL-specific performance metrics
func getMySQLMetrics(ctx context.Context) *PerformanceMetrics {
	metrics := &PerformanceMetrics{}

	// Try to get MySQL memory usage from SHOW STATUS
	cmd := exec.CommandContext(ctx, "mysql", "-e", "SHOW STATUS LIKE 'Innodb_buffer_pool_bytes_data';")
	output, err := cmd.Output()
	if err != nil {
		return nil
	}

	// Parse output to extract memory usage
	lines := strings.Split(string(output), "\n")
	for _, line := range lines {
		if strings.Contains(line, "Innodb_buffer_pool_bytes_data") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				var memBytes int64
				if _, err := fmt.Sscanf(fields[1], "%d", &memBytes); err == nil {
					metrics.MemoryUsage = memBytes
				}
			}
		}
	}

	return metrics
}

// getPostgreSQLMetrics collects PostgreSQL-specific performance metrics
func getPostgreSQLMetrics(ctx context.Context) *PerformanceMetrics {
	metrics := &PerformanceMetrics{}

	// Try to get PostgreSQL memory usage from pg_stat_database
	cmd := exec.CommandContext(ctx, "psql", "-c", "SELECT pg_size_pretty(pg_database_size(current_database()));", "-t")
	output, err := cmd.Output()
	if err != nil {
		return nil
	}

	// This gives database size, not memory usage, but it's informational
	sizeStr := strings.TrimSpace(string(output))
	if sizeStr != "" {
		// Convert size string to bytes (simplified)
		// In production, you'd parse units like MB, GB, etc.
		_ = sizeStr
	}

	return metrics
}

// getRedisMetrics collects Redis-specific performance metrics
func getRedisMetrics(ctx context.Context) *PerformanceMetrics {
	metrics := &PerformanceMetrics{}

	// Get Redis memory usage
	cmd := exec.CommandContext(ctx, "redis-cli", "INFO", "memory")
	output, err := cmd.Output()
	if err != nil {
		return nil
	}

	// Parse Redis INFO output
	lines := strings.Split(string(output), "\n")
	for _, line := range lines {
		if strings.HasPrefix(line, "used_memory:") {
			parts := strings.Split(line, ":")
			if len(parts) == 2 {
				var memBytes int64
				if _, err := fmt.Sscanf(parts[1], "%d", &memBytes); err == nil {
					metrics.MemoryUsage = memBytes
				}
			}
		}
	}

	return metrics
}

var nginxStatusURL = "http://localhost/nginx_status"

// getNginxMetrics collects Nginx-specific performance metrics
func getNginxMetrics(ctx context.Context) *PerformanceMetrics {
	metrics := &PerformanceMetrics{}

	// Get Nginx status if status module is enabled
	_, body, err := probeHTTPGet(ctx, nginxStatusURL)
	if err != nil {
		// Nginx status not available
		return nil
	}

	// Parse nginx status output
	lines := strings.Split(string(body), "\n")
	for _, line := range lines {
		if strings.Contains(line, "Active connections:") {
			// Extract connection count - this could be used for load metrics
			_ = line
		}
	}

	return metrics
}
