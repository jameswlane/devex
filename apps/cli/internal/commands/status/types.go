package status

import "time"

type ConfigDrift struct {
	Kind   string `json:"kind" yaml:"kind"`
	Path   string `json:"path" yaml:"path"`
	Detail string `json:"detail" yaml:"detail"`
	// Unselected marks an application that couldn't be selected at all.
	Unselected bool `json:"-" yaml:"-"`
}

// AppStatus represents the status of an installed application
type AppStatus struct {
	ConfigDrift       []ConfigDrift       `json:"config_drift,omitempty" yaml:"config_drift,omitempty"`
	Name              string              `json:"name"`
	Installed         bool                `json:"installed"`
	Version           string              `json:"version,omitempty"`
	LatestVersion     string              `json:"latest_version,omitempty"`
	InstallMethod     string              `json:"install_method,omitempty"`
	Channel           string              `json:"channel,omitempty"`
	InstallDate       *time.Time          `json:"install_date,omitempty"`
	Status            string              `json:"status"` // "healthy", "warning", "error", "not_installed"
	Issues            []string            `json:"issues,omitempty"`
	Dependencies      []DependencyStatus  `json:"dependencies,omitempty"`
	Services          []ServiceStatus     `json:"services,omitempty"`
	PathStatus        bool                `json:"in_path"`
	ConfigStatus      bool                `json:"config_valid"`
	RestartRequired   bool                `json:"restart_required,omitempty"` // Windows has to restart before it works
	HealthCheckResult string              `json:"health_check"`
	Performance       *PerformanceMetrics `json:"performance,omitempty"`
	UninstallInfo     *UninstallInfo      `json:"uninstall_info,omitempty"`
}

// DependencyStatus represents the status of a dependency
type DependencyStatus struct {
	Name      string `json:"name"`
	Installed bool   `json:"installed"`
	Status    string `json:"status"`          // "installed", "not_installed", "unknown", "error"
	Error     string `json:"error,omitempty"` // why the check failed, when Status is "error"
	Version   string `json:"version,omitempty"`
}

// ServiceStatus represents the status of a system service
type ServiceStatus struct {
	Name   string `json:"name"`
	Active bool   `json:"active"`
	Status string `json:"status"` // "active", "inactive", "unknown" (not Linux), "error" (check failed)
}

// PerformanceMetrics represents performance information for an application
type PerformanceMetrics struct {
	CPUUsage    float64 `json:"cpu_usage,omitempty"`    // CPU usage percentage
	MemoryUsage int64   `json:"memory_usage,omitempty"` // Memory usage in bytes
	ProcessID   int     `json:"process_id,omitempty"`   // Process ID if running
	Uptime      string  `json:"uptime,omitempty"`       // How long the process has been running
}

// UninstallInfo represents uninstall-related information for an application
type UninstallInfo struct {
	CanUninstall       bool       `json:"can_uninstall"`
	HasBackup          bool       `json:"has_backup,omitempty"`
	BackupDate         *time.Time `json:"backup_date,omitempty"`
	BackupPath         string     `json:"backup_path,omitempty"`
	OrphanedDependents []string   `json:"orphaned_dependents,omitempty"`
	RequiredBy         []string   `json:"required_by,omitempty"`
	UninstallRisks     []string   `json:"uninstall_risks,omitempty"`
}
