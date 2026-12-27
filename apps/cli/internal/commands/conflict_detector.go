package commands

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// ConflictType represents the type of conflict detected
type ConflictType string

const (
	ConflictTypeDependency      ConflictType = "dependency"
	ConflictTypeFileConflict    ConflictType = "file_conflict"
	ConflictTypeServiceConflict ConflictType = "service_conflict"
	ConflictTypeSystemPackage   ConflictType = "system_package"
	ConflictTypeActiveService   ConflictType = "active_service"
)

// UninstallConflict represents a conflict that prevents uninstallation
type UninstallConflict struct {
	Type        ConflictType `json:"type"`
	AppName     string       `json:"app_name"`
	ConflictApp string       `json:"conflict_app,omitempty"`
	Description string       `json:"description"`
	Severity    string       `json:"severity"` // "critical", "warning", "info"
	Resolution  string       `json:"resolution"`
}

// ConflictDetector handles detection of uninstall conflicts
type ConflictDetector struct {
	dependencyManager *DependencyManager
}

// NewConflictDetector creates a new conflict detector
func NewConflictDetector(repo types.Repository) *ConflictDetector {
	return &ConflictDetector{
		dependencyManager: NewDependencyManager(repo),
	}
}

// DetectConflicts checks the whole selection so co-removed packages never
// appear as dependents of one another.
func (cd *ConflictDetector) DetectConflicts(ctx context.Context, targets []removalTarget, cascade, dryRun bool, warnings io.Writer) []UninstallConflict {
	// npm's eslint is not apt's, nor is dnf's, so only packages in the same
	// system database count.
	removing := make(map[string]bool)
	for _, target := range targets {
		manager, supported := cd.dependencyManager.dependencyProvider(target.app.InstallMethod)
		if !supported {
			continue
		}
		for _, pkg := range target.packages {
			removing[packageDatabase(manager)+"/"+pkg] = true
		}
	}

	var conflicts []UninstallConflict
	for _, target := range targets {
		if !dryRun {
			conflicts = append(conflicts, cd.checkDependencyConflicts(ctx, target, removing, cascade, warnings)...)
		}
		app := &target.app
		conflicts = append(conflicts, cd.checkSystemPackageConflicts(target)...)
		conflicts = append(conflicts, cd.checkActiveServiceConflicts(ctx, app)...)
		conflicts = append(conflicts, cd.checkFileConflicts(app)...)
	}
	return conflicts
}

// packageDatabase names the package database that manager works on.
func packageDatabase(manager string) string {
	if resource := providers.Policy(manager).Resource; resource != "" {
		return resource
	}
	return manager
}

func (cd *ConflictDetector) checkDependencyConflicts(ctx context.Context, target removalTarget, removing map[string]bool, cascade bool, warnings io.Writer) []UninstallConflict {
	dm := cd.dependencyManager
	manager, supported := dm.dependencyProvider(target.app.InstallMethod)
	if !supported {
		if target.app.InstallMethod == types.InstallMethodPlugin {
			fmt.Fprintf(warnings, "Dependents of %s were not checked: its plugin chooses the packages it removes\n", target.app.Name)
		}
		return nil
	}

	var conflicts []UninstallConflict
	var affected, dependents, failed []string
	var firstErr error
	seen := make(map[string]bool)
	for _, pkg := range target.packages {
		names, err := dm.GetDependents(ctx, manager, pkg)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			failed = append(failed, pkg)
			continue
		}
		hasDependents := false
		for _, name := range names {
			if name == "" || removing[packageDatabase(manager)+"/"+name] {
				continue
			}
			critical := dm.IsSystemPackage(name)
			hasDependents = hasDependents || !critical
			if seen[name] {
				continue
			}
			seen[name] = true
			if critical {
				conflicts = append(conflicts, UninstallConflict{
					Type:        ConflictTypeDependency,
					AppName:     target.app.Name,
					ConflictApp: name,
					Description: fmt.Sprintf("Critical system package '%s' depends on '%s'", name, pkg),
					Severity:    "critical",
					Resolution:  "Cannot uninstall without breaking system functionality",
				})
				continue
			}
			dependents = append(dependents, name)
		}
		if hasDependents {
			affected = append(affected, pkg)
		}
	}
	if firstErr != nil {
		fmt.Fprintf(warnings, "Dependents of %s were not checked: %v\n", strings.Join(failed, ", "), firstErr)
	}
	if len(dependents) > 0 {
		severity := "warning"
		resolution := "Review these packages before uninstalling"
		if cascade {
			severity = "info"
			resolution = "Dependency conflict allowed by --cascade; select dependents explicitly to uninstall them"
		}
		pronoun := "it"
		if len(affected) > 1 {
			pronoun = "them"
		}
		conflicts = append(conflicts, UninstallConflict{
			Type:        ConflictTypeDependency,
			AppName:     target.app.Name,
			Description: fmt.Sprintf("Installed packages depend on %s and may be removed with %s: %s", strings.Join(affected, ", "), pronoun, strings.Join(dependents, ", ")),
			Severity:    severity,
			Resolution:  resolution,
		})
	}
	return conflicts
}

// checkSystemPackageConflicts checks whether target removes a critical system
// package. The providers' protect globs are left out: they match ordinary
// libraries that catalog applications install.
func (cd *ConflictDetector) checkSystemPackageConflicts(target removalTarget) []UninstallConflict {
	if _, supported := cd.dependencyManager.dependencyProvider(target.app.InstallMethod); !supported {
		return nil
	}
	var conflicts []UninstallConflict
	for _, pkg := range target.packages {
		if criticalPackage(pkg) {
			conflicts = append(conflicts, UninstallConflict{
				Type:        ConflictTypeSystemPackage,
				AppName:     target.app.Name,
				Description: fmt.Sprintf("'%s' is a critical system package", pkg),
				Severity:    "critical",
				Resolution:  "Use --force flag to override (not recommended)",
			})
		}
	}

	return conflicts
}

// checkActiveServiceConflicts checks for conflicts with active services
func (cd *ConflictDetector) checkActiveServiceConflicts(ctx context.Context, app *types.AppConfig) []UninstallConflict {
	var conflicts []UninstallConflict

	services := getAppServicesForUninstall(app)
	for _, service := range services {
		if cd.isServiceActive(ctx, service) {
			conflicts = append(conflicts, UninstallConflict{
				Type:        ConflictTypeActiveService,
				AppName:     app.Name,
				Description: fmt.Sprintf("Service '%s' is currently active", service),
				Severity:    "warning",
				Resolution:  "Use --stop-services flag to stop services before uninstall",
			})
		}
	}

	return conflicts
}

// checkFileConflicts checks for potential file conflicts
func (cd *ConflictDetector) checkFileConflicts(app *types.AppConfig) []UninstallConflict {
	var conflicts []UninstallConflict

	// Check if any config files are shared with other applications
	for _, configFile := range app.ConfigFiles {
		if cd.isSharedFile(configFile.Destination) {
			conflicts = append(conflicts, UninstallConflict{
				Type:        ConflictTypeFileConflict,
				AppName:     app.Name,
				Description: fmt.Sprintf("Config file '%s' may be shared with other applications", configFile.Destination),
				Severity:    "warning",
				Resolution:  "Use --keep-config flag to preserve shared configuration files",
			})
		}
	}

	return conflicts
}

// isServiceActive checks if a systemd service is currently active
func (cd *ConflictDetector) isServiceActive(ctx context.Context, serviceName string) bool {
	output, err := runCommand(ctx, fmt.Sprintf("systemctl is-active %s", serviceName))
	if err != nil {
		return false
	}
	return strings.TrimSpace(output) == "active"
}

// isSharedFile checks if a file is potentially shared between applications
func (cd *ConflictDetector) isSharedFile(filePath string) bool {
	// Simple heuristic: files in common locations are likely shared
	sharedPaths := []string{
		"/etc/",
		"/usr/share/",
		"/opt/",
		"~/.bashrc",
		"~/.zshrc",
		"~/.profile",
		"~/.config/git/",
	}

	for _, sharedPath := range sharedPaths {
		if strings.HasPrefix(filePath, sharedPath) {
			return true
		}
	}

	return false
}

// ResolveConflicts provides automatic resolution for some conflicts
func (cd *ConflictDetector) ResolveConflicts(conflicts []UninstallConflict, options UninstallOptions) ([]UninstallConflict, error) {
	var remainingConflicts []UninstallConflict

	for _, conflict := range conflicts {
		resolved := false

		switch conflict.Type {
		case ConflictTypeActiveService:
			if options.StopServices {
				log.Info("Auto-resolving service conflict", "service", conflict.Description)
				resolved = true
			}
		case ConflictTypeDependency:
			if options.Cascade && conflict.Severity != "critical" {
				log.Info("Auto-resolving dependency conflict with cascade", "conflict", conflict.Description)
				resolved = true
			}
		case ConflictTypeFileConflict:
			if options.KeepConfig {
				log.Info("Auto-resolving file conflict by keeping config", "conflict", conflict.Description)
				resolved = true
			}
		case ConflictTypeSystemPackage:
			if options.Force {
				log.Warn("Force-resolving system package conflict", "package", conflict.AppName)
				resolved = true
			}
		}

		if !resolved {
			remainingConflicts = append(remainingConflicts, conflict)
		}
	}

	return remainingConflicts, nil
}

// UninstallOptions represents the options for uninstall operation
type UninstallOptions struct {
	Force         bool
	KeepConfig    bool
	KeepData      bool
	RemoveOrphans bool
	Cascade       bool
	Backup        bool
	StopServices  bool
	CleanupSystem bool
}

// ConflictSummary provides a summary of conflicts
type ConflictSummary struct {
	TotalConflicts int
	CriticalCount  int
	WarningCount   int
	InfoCount      int
	CanProceed     bool
}

// SummarizeConflicts creates a summary of detected conflicts
func (cd *ConflictDetector) SummarizeConflicts(conflicts []UninstallConflict) ConflictSummary {
	summary := ConflictSummary{
		TotalConflicts: len(conflicts),
	}

	for _, conflict := range conflicts {
		switch conflict.Severity {
		case "critical":
			summary.CriticalCount++
		case "warning":
			summary.WarningCount++
		case "info":
			summary.InfoCount++
		}
	}

	// Can proceed if there are no critical conflicts
	summary.CanProceed = summary.CriticalCount == 0

	return summary
}
