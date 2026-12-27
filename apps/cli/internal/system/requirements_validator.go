package system

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/utils"
)

// RequirementsValidator validates system requirements
type RequirementsValidator struct {
	versionChecker *VersionChecker
	run            func(string) (string, error)
	diskSpace      func(string) (int, error)
}

// NewRequirementsValidator creates a new requirements validator
func NewRequirementsValidator() *RequirementsValidator {
	return &RequirementsValidator{
		versionChecker: NewVersionChecker(),
		run:            utils.CommandExec.RunShellCommand,
		diskSpace:      getDiskSpaceInfo,
	}
}

// ValidationResult represents the result of a system requirement validation
type ValidationResult struct {
	Requirement string
	Status      ValidationStatus
	Message     string
	Suggestion  string
	// ErrorDetail, when non-empty on a failed result, replaces Requirement in
	// the error returned by CheckApplicationRequirements so callers receive
	// actionable recovery text directly in the error.
	ErrorDetail string
}

// ValidationStatus represents the status of a validation
type ValidationStatus int

const (
	ValidationPassed ValidationStatus = iota
	ValidationFailed
	ValidationWarning
	ValidationSkipped
)

// String returns the string representation of ValidationStatus
func (vs ValidationStatus) String() string {
	switch vs {
	case ValidationPassed:
		return "PASSED"
	case ValidationFailed:
		return "FAILED"
	case ValidationWarning:
		return "WARNING"
	case ValidationSkipped:
		return "SKIPPED"
	default:
		return "UNKNOWN"
	}
}

// ValidateRequirements validates all system requirements for an application
func (rv *RequirementsValidator) ValidateRequirements(appName string, requirements types.SystemRequirements) ([]ValidationResult, error) {
	return rv.ValidateRequirementsContext(context.Background(), appName, requirements)
}

// ValidateRequirementsContext validates requirements with caller cancellation.
func (rv *RequirementsValidator) ValidateRequirementsContext(ctx context.Context, appName string, requirements types.SystemRequirements) ([]ValidationResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := requirements.Validate(); err != nil {
		return nil, err
	}
	log.Info("Validating system requirements", "app", appName)

	// Pre-allocate results slice with estimated capacity
	results := make([]ValidationResult, 0, 20)

	// Validate memory requirements
	if requirements.MinMemoryMB > 0 {
		result := rv.validateMemoryRequirement(requirements.MinMemoryMB)
		results = append(results, result)
	}

	// Validate disk space requirements
	if requirements.MinDiskSpaceMB > 0 {
		result := rv.validateDiskSpaceRequirement(requirements.MinDiskSpaceMB)
		results = append(results, result)
	}

	// Validate version requirements
	versionChecks := map[string]string{
		"Docker":         requirements.DockerVersion,
		"Docker Compose": requirements.DockerComposeVersion,
		"Go":             requirements.GoVersion,
		"Node.js":        requirements.NodeVersion,
		"Python":         requirements.PythonVersion,
		"Ruby":           requirements.RubyVersion,
		"Java":           requirements.JavaVersion,
		"Git":            requirements.GitVersion,
		"kubectl":        requirements.KubectlVersion,
	}

	for tool, requiredVersion := range versionChecks {
		if requiredVersion != "" {
			result := rv.validateVersionRequirement(tool, requiredVersion)
			results = append(results, result)
		}
	}

	// Validate required commands
	for _, command := range requirements.RequiredCommands {
		result := rv.validateCommandRequirement(command)
		results = append(results, result)
	}

	// Validate required services
	for _, service := range requirements.RequiredServices {
		result := rv.validateServiceRequirement(service)
		results = append(results, result)
	}

	// Validate required ports
	for _, port := range requirements.RequiredPorts {
		result := rv.validatePortRequirement(ctx, port)
		results = append(results, result)
	}

	// Validate required environment variables
	for _, envVar := range requirements.RequiredEnvVars {
		result := rv.validateEnvVarRequirement(envVar)
		results = append(results, result)
	}

	// Validate conflicting Debian/APT packages
	if len(requirements.ConflictingPackages) > 0 {
		result := rv.validateConflictingPackages(requirements.ConflictingPackages)
		results = append(results, result)
	}

	log.Info("System requirements validation completed", "app", appName, "total_checks", len(results))
	return results, nil
}

// validateMemoryRequirement checks if system has enough memory
func (rv *RequirementsValidator) validateMemoryRequirement(minMemoryMB int) ValidationResult {
	log.Debug("Validating memory requirement", "required_mb", minMemoryMB)

	// Read memory info from /proc/meminfo on Linux
	output, err := rv.run("grep '^MemTotal:' /proc/meminfo")
	if err != nil {
		return ValidationResult{
			Requirement: fmt.Sprintf("Memory >= %d MB", minMemoryMB),
			Status:      ValidationWarning,
			Message:     "Could not determine system memory",
			Suggestion:  "Manually verify system has sufficient memory",
		}
	}

	// Parse MemTotal: 16384000 kB
	parts := strings.Fields(output)
	if len(parts) < 2 {
		return ValidationResult{
			Requirement: fmt.Sprintf("Memory >= %d MB", minMemoryMB),
			Status:      ValidationWarning,
			Message:     "Could not parse memory information",
			Suggestion:  "Manually verify system has sufficient memory",
		}
	}

	memoryKB, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil {
		return ValidationResult{
			Requirement: fmt.Sprintf("Memory >= %d MB", minMemoryMB),
			Status:      ValidationWarning,
			Message:     "Could not parse memory value",
			Suggestion:  "Manually verify system has sufficient memory",
		}
	}

	memoryMB := int(memoryKB / 1024)

	if memoryMB >= minMemoryMB {
		return ValidationResult{
			Requirement: fmt.Sprintf("Memory >= %d MB", minMemoryMB),
			Status:      ValidationPassed,
			Message:     fmt.Sprintf("System has %d MB memory", memoryMB),
		}
	}

	return ValidationResult{
		Requirement: fmt.Sprintf("Memory >= %d MB", minMemoryMB),
		Status:      ValidationFailed,
		Message:     fmt.Sprintf("System has only %d MB memory, requires %d MB", memoryMB, minMemoryMB),
		Suggestion:  "Add more RAM to the system or consider using a lighter alternative",
	}
}

// validateDiskSpaceRequirement checks if system has enough disk space
func (rv *RequirementsValidator) validateDiskSpaceRequirement(minDiskSpaceMB int) ValidationResult {
	log.Debug("Validating disk space requirement", "required_mb", minDiskSpaceMB)

	// Get disk usage for current directory using platform-specific implementation
	availableMBFromSyscall, err := rv.diskSpace(".")
	if err == nil {
		// Use syscall result if successful
		if availableMBFromSyscall >= minDiskSpaceMB {
			return ValidationResult{
				Requirement: fmt.Sprintf("Disk space >= %d MB", minDiskSpaceMB),
				Status:      ValidationPassed,
				Message:     fmt.Sprintf("Available disk space: %d MB", availableMBFromSyscall),
			}
		}

		return ValidationResult{
			Requirement: fmt.Sprintf("Disk space >= %d MB", minDiskSpaceMB),
			Status:      ValidationFailed,
			Message:     fmt.Sprintf("Insufficient disk space. Available: %d MB, Required: %d MB", availableMBFromSyscall, minDiskSpaceMB),
			Suggestion:  fmt.Sprintf("Free up at least %d MB of disk space", minDiskSpaceMB-availableMBFromSyscall),
		}
	}

	// Calculate available space in MB - use df command for safer cross-platform approach
	output, err := rv.run("df -m . | tail -1 | awk '{print $4}'")
	if err != nil {
		return ValidationResult{
			Requirement: fmt.Sprintf("Disk space >= %d MB", minDiskSpaceMB),
			Status:      ValidationWarning,
			Message:     "Could not determine available disk space using df command",
			Suggestion:  "Manually verify sufficient disk space is available",
		}
	}

	availableMB, err := strconv.Atoi(strings.TrimSpace(output))
	if err != nil {
		return ValidationResult{
			Requirement: fmt.Sprintf("Disk space >= %d MB", minDiskSpaceMB),
			Status:      ValidationWarning,
			Message:     "Could not parse disk space information",
			Suggestion:  "Manually verify sufficient disk space is available",
		}
	}

	if availableMB >= minDiskSpaceMB {
		return ValidationResult{
			Requirement: fmt.Sprintf("Disk space >= %d MB", minDiskSpaceMB),
			Status:      ValidationPassed,
			Message:     fmt.Sprintf("System has %d MB available disk space", availableMB),
		}
	}

	return ValidationResult{
		Requirement: fmt.Sprintf("Disk space >= %d MB", minDiskSpaceMB),
		Status:      ValidationFailed,
		Message:     fmt.Sprintf("System has only %d MB available, requires %d MB", availableMB, minDiskSpaceMB),
		Suggestion:  "Free up disk space or install to a different location",
	}
}

// validateVersionRequirement checks if a tool meets version requirements
func (rv *RequirementsValidator) validateVersionRequirement(tool, requiredVersion string) ValidationResult {
	log.Debug("Validating version requirement", "tool", tool, "required", requiredVersion)

	var meets bool
	var installedVersion string
	var err error

	switch tool {
	case "Docker":
		meets, installedVersion, err = rv.versionChecker.CheckDockerVersion(requiredVersion)
	case "Docker Compose":
		meets, installedVersion, err = rv.versionChecker.CheckDockerComposeVersion(requiredVersion)
	case "Go":
		meets, installedVersion, err = rv.versionChecker.CheckGoVersion(requiredVersion)
	case "Node.js":
		meets, installedVersion, err = rv.versionChecker.CheckNodeVersion(requiredVersion)
	case "Python":
		meets, installedVersion, err = rv.versionChecker.CheckPythonVersion(requiredVersion)
	case "Git":
		meets, installedVersion, err = rv.versionChecker.CheckGitVersion(requiredVersion)
	default:
		return ValidationResult{
			Requirement: fmt.Sprintf("%s %s", tool, requiredVersion),
			Status:      ValidationSkipped,
			Message:     fmt.Sprintf("Version checking not implemented for %s", tool),
			Suggestion:  fmt.Sprintf("Manually verify %s version %s is installed", tool, requiredVersion),
		}
	}

	if err != nil {
		suggestion := fmt.Sprintf("Install %s version %s or newer", tool, requiredVersion)
		if strings.Contains(err.Error(), "not found") {
			return ValidationResult{
				Requirement: fmt.Sprintf("%s %s", tool, requiredVersion),
				Status:      ValidationFailed,
				Message:     fmt.Sprintf("%s is not installed", tool),
				Suggestion:  suggestion,
			}
		}

		return ValidationResult{
			Requirement: fmt.Sprintf("%s %s", tool, requiredVersion),
			Status:      ValidationWarning,
			Message:     fmt.Sprintf("Could not check %s version: %v", tool, err),
			Suggestion:  suggestion,
		}
	}

	if meets {
		return ValidationResult{
			Requirement: fmt.Sprintf("%s %s", tool, requiredVersion),
			Status:      ValidationPassed,
			Message:     fmt.Sprintf("%s version %s meets requirement", tool, installedVersion),
		}
	}

	return ValidationResult{
		Requirement: fmt.Sprintf("%s %s", tool, requiredVersion),
		Status:      ValidationFailed,
		Message:     fmt.Sprintf("%s version %s does not meet requirement %s", tool, installedVersion, requiredVersion),
		Suggestion:  fmt.Sprintf("Update %s to version %s or newer", tool, requiredVersion),
	}
}

// validateCommandRequirement checks if a command is available
func (rv *RequirementsValidator) validateCommandRequirement(command string) ValidationResult {
	log.Debug("Validating command requirement", "command", command)

	_, err := rv.run(fmt.Sprintf("command -v %s", quoteRequirement(command)))
	if err != nil {
		return ValidationResult{
			Requirement: fmt.Sprintf("Command '%s' available", command),
			Status:      ValidationFailed,
			Message:     fmt.Sprintf("Command '%s' not found", command),
			Suggestion:  fmt.Sprintf("Install package containing '%s' command", command),
		}
	}

	return ValidationResult{
		Requirement: fmt.Sprintf("Command '%s' available", command),
		Status:      ValidationPassed,
		Message:     fmt.Sprintf("Command '%s' is available", command),
	}
}

// validateServiceRequirement checks if a service is running
func (rv *RequirementsValidator) validateServiceRequirement(service string) ValidationResult {
	log.Debug("Validating service requirement", "service", service)

	// SysV service treats leading dashes as options, even when shell-quoted.
	if strings.HasPrefix(service, "-") {
		return ValidationResult{
			Requirement: fmt.Sprintf("Service '%s' running", service),
			Status:      ValidationFailed,
			Message:     "Service name must not be an option",
			Suggestion:  "Configure a service name without a leading dash",
		}
	}

	// Try systemctl first (systemd systems)
	_, err := rv.run(fmt.Sprintf("systemctl is-active -- %s", quoteRequirement(service)))
	if err == nil {
		return ValidationResult{
			Requirement: fmt.Sprintf("Service '%s' running", service),
			Status:      ValidationPassed,
			Message:     fmt.Sprintf("Service '%s' is active", service),
		}
	}

	// Try service command (SysV systems)
	_, err = rv.run(fmt.Sprintf("service %s status", quoteRequirement(service)))
	if err == nil {
		return ValidationResult{
			Requirement: fmt.Sprintf("Service '%s' running", service),
			Status:      ValidationPassed,
			Message:     fmt.Sprintf("Service '%s' is running", service),
		}
	}

	return ValidationResult{
		Requirement: fmt.Sprintf("Service '%s' running", service),
		Status:      ValidationFailed,
		Message:     fmt.Sprintf("Service '%s' is not running", service),
		Suggestion:  fmt.Sprintf("Start service with: sudo systemctl start %s", service),
	}
}

// validatePortRequirement checks if a port is available
func (rv *RequirementsValidator) validatePortRequirement(ctx context.Context, port int) ValidationResult {
	log.Debug("Validating port requirement", "port", port)

	// Create a context with timeout for the network operation
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	// Use ListenConfig for proper context support
	lc := &net.ListenConfig{}
	listener, err := lc.Listen(ctx, "tcp", fmt.Sprintf(":%d", port))
	if err != nil {
		return ValidationResult{
			Requirement: fmt.Sprintf("Port %d available", port),
			Status:      ValidationFailed,
			Message:     fmt.Sprintf("Port %d is in use or not accessible", port),
			Suggestion:  fmt.Sprintf("Stop service using port %d or choose a different port", port),
		}
	}

	// Close the listener and handle potential error
	if closeErr := listener.Close(); closeErr != nil {
		log.Warn("Failed to close port test listener", "port", port, "error", closeErr)
	}

	return ValidationResult{
		Requirement: fmt.Sprintf("Port %d available", port),
		Status:      ValidationPassed,
		Message:     fmt.Sprintf("Port %d is available", port),
	}
}

// validateEnvVarRequirement checks if an environment variable is set
func (rv *RequirementsValidator) validateEnvVarRequirement(envVar string) ValidationResult {
	log.Debug("Validating environment variable requirement", "env_var", envVar)

	value := os.Getenv(envVar)
	if value == "" {
		return ValidationResult{
			Requirement: fmt.Sprintf("Environment variable '%s' set", envVar),
			Status:      ValidationFailed,
			Message:     fmt.Sprintf("Environment variable '%s' is not set", envVar),
			Suggestion:  fmt.Sprintf("Set environment variable: export %s=<value>", envVar),
		}
	}

	return ValidationResult{
		Requirement: fmt.Sprintf("Environment variable '%s' set", envVar),
		Status:      ValidationPassed,
		Message:     fmt.Sprintf("Environment variable '%s' is set", envVar),
	}
}

type exitCoder interface {
	ExitCode() int
}

// validateConflictingPackages checks Debian/Ubuntu package state via dpkg-query
// so APT installs fail cleanly before changing anything instead of silently
// removing distribution packages such as containerd or runc.
func (rv *RequirementsValidator) validateConflictingPackages(packages []string) ValidationResult {
	log.Debug("Validating conflicting packages", "packages", packages)

	if _, err := rv.run("command -v dpkg-query"); err != nil {
		return ValidationResult{
			Requirement: "No conflicting packages",
			Status:      ValidationSkipped,
			Message:     "dpkg-query is not available on this host",
		}
	}

	var installed []string
	for _, pkg := range packages {
		output, err := rv.run(fmt.Sprintf("dpkg-query -W -f='${db:Status-Status}\\n' %s", quoteRequirement(pkg)))
		if err != nil {
			var ec exitCoder
			if errors.As(err, &ec) {
				switch ec.ExitCode() {
				case 1:
					// dpkg-query exits 1 when the package is not known to dpkg.
					continue
				case 127:
					return ValidationResult{
						Requirement: "No conflicting packages",
						Status:      ValidationSkipped,
						Message:     "dpkg-query is not available on this host",
					}
				default:
					reason := strings.TrimSpace(output)
					if reason == "" {
						reason = err.Error()
					}
					return ValidationResult{
						Requirement: "Conflicting packages check",
						Status:      ValidationFailed,
						Message:     fmt.Sprintf("dpkg-query failed for %s: %s", pkg, reason),
						ErrorDetail: fmt.Sprintf("could not check conflicting package %s: %s", pkg, reason),
					}
				}
			}
			lower := strings.ToLower(output + "\n" + err.Error())
			if strings.Contains(lower, "no packages found matching") || strings.Contains(lower, "no such package") {
				continue
			}
			reason := strings.TrimSpace(output)
			if reason == "" {
				reason = err.Error()
			}
			return ValidationResult{
				Requirement: "Conflicting packages check",
				Status:      ValidationFailed,
				Message:     fmt.Sprintf("dpkg-query failed for %s: %s", pkg, reason),
				ErrorDetail: fmt.Sprintf("could not check conflicting package %s: %s", pkg, reason),
			}
		}

		if dpkgStatusInstalled(output) && !slices.Contains(installed, pkg) {
			installed = append(installed, pkg)
		}
	}

	if len(installed) == 0 {
		return ValidationResult{
			Requirement: "No conflicting packages",
			Status:      ValidationPassed,
			Message:     "No conflicting packages installed",
		}
	}

	list := strings.Join(installed, ", ")
	removeCmd := fmt.Sprintf("sudo apt-get remove %s", strings.Join(installed, " "))
	verb, pronoun := "conflict", "them"
	if len(installed) == 1 {
		verb, pronoun = "conflicts", "it"
	}
	msg := fmt.Sprintf("%s %s with this install; nothing was changed", list, verb)
	suggestion := fmt.Sprintf("Remove %s with `%s`, then run this again", pronoun, removeCmd)
	return ValidationResult{
		Requirement: "No conflicting packages",
		Status:      ValidationFailed,
		Message:     msg,
		Suggestion:  suggestion,
		ErrorDetail: msg + ". " + suggestion,
	}
}

// dpkgStatusInstalled reports whether dpkg-query's db:Status-Status output
// shows any state other than not-installed or config-files.
func dpkgStatusInstalled(output string) bool {
	seenLine := false
	for _, raw := range strings.Split(output, "\n") {
		state := strings.TrimSpace(raw)
		if state == "" {
			continue
		}
		seenLine = true
		if state != "not-installed" && state != "config-files" {
			return true
		}
	}
	return !seenLine
}

// HasFailures checks if any validation results have failures
func (rv *RequirementsValidator) HasFailures(results []ValidationResult) bool {
	for _, result := range results {
		if result.Status == ValidationFailed {
			return true
		}
	}
	return false
}

// GetFailures returns only the failed validation results
func (rv *RequirementsValidator) GetFailures(results []ValidationResult) []ValidationResult {
	var failures []ValidationResult
	for _, result := range results {
		if result.Status == ValidationFailed {
			failures = append(failures, result)
		}
	}
	return failures
}

// GetWarnings returns only the warning validation results
func (rv *RequirementsValidator) GetWarnings(results []ValidationResult) []ValidationResult {
	var warnings []ValidationResult
	for _, result := range results {
		if result.Status == ValidationWarning {
			warnings = append(warnings, result)
		}
	}
	return warnings
}

// quoteRequirement treats configured command and service names as literal arguments.
func quoteRequirement(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}

// NewRequirementsValidatorWithProbes allows deterministic, read-only probes.
func NewRequirementsValidatorWithProbes(run func(string) (string, error), disk func(string) (int, error)) *RequirementsValidator {
	return &RequirementsValidator{run: run, diskSpace: disk, versionChecker: &VersionChecker{run: run}}
}

// ErrRequirementsFailed marks an install that stopped at its system
// requirements, before it changed anything.
var ErrRequirementsFailed = errors.New("system requirements failed")

type requirementsError string

func (e requirementsError) Error() string        { return string(e) }
func (e requirementsError) Is(target error) bool { return target == ErrRequirementsFailed }

// CheckApplicationRequirements reports every result and blocks only hard failures.
// Callers must invoke this before hooks, source setup, or package installation.
func CheckApplicationRequirements(ctx context.Context, name string, requirements types.SystemRequirements, report func(string)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	run := func(command string) (string, error) {
		probeCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		return utils.CommandExec.RunCommand(probeCtx, "sh", "-c", command)
	}
	validator := NewRequirementsValidatorWithProbes(run, getDiskSpaceInfo)
	results, err := validator.ValidateRequirementsContext(ctx, name, requirements)
	if err != nil {
		return fmt.Errorf("%s system requirements: %w", name, err)
	}
	if report == nil {
		report = func(message string) { fmt.Fprintln(os.Stderr, message) }
	}
	var failures []string
	for _, result := range results {
		message := fmt.Sprintf("%s: %s %s: %s", name, result.Status, result.Requirement, result.Message)
		if result.Suggestion != "" {
			message += "; " + result.Suggestion
		}
		report(message)
		if result.Status == ValidationFailed {
			if result.ErrorDetail != "" {
				failures = append(failures, result.ErrorDetail)
			} else {
				failures = append(failures, result.Requirement)
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(failures) > 0 {
		return requirementsError(fmt.Sprintf("%s system requirements failed: %s", name, strings.Join(failures, ", ")))
	}
	return nil
}
