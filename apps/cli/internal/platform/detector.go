package platform

import (
	"bufio"
	"cmp"
	"context"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jameswlane/devex/apps/cli/internal/providers"
)

// Platform represents the detected platform information
type Platform struct {
	OS               string   `json:"os"`                          // windows, darwin, linux
	Distribution     string   `json:"distribution"`                // ubuntu, fedora, arch, etc. (Linux only)
	DistributionLike []string `json:"distribution_like,omitempty"` // os-release ID_LIKE: distributions this one is based on
	DesktopEnv       string   `json:"desktop_environment"`         // gnome, kde, xfce, etc.
	Version          string   `json:"version"`                     // OS/distro version
	Architecture     string   `json:"architecture"`                // amd64, arm64, etc.
	PackageManagers  []string `json:"package_managers"`            // apt, yum, pacman, brew, choco, etc.
}

// Detector handles platform detection with caching
type Detector struct {
	mu             sync.RWMutex
	cachedPlatform *Platform
}

// NewDetector creates a new platform detector
func NewDetector() *Detector {
	return &Detector{}
}

// DetectPlatform detects the current platform and available package managers with caching
func (d *Detector) DetectPlatform() (*Platform, error) {
	return d.DetectPlatformContext(context.Background())
}
func (d *Detector) DetectPlatformContext(ctx context.Context) (*Platform, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Check if we already have cached platform info
	d.mu.RLock()
	if d.cachedPlatform != nil {
		cached := *d.cachedPlatform // Return a copy to prevent mutation
		d.mu.RUnlock()
		return &cached, nil
	}
	d.mu.RUnlock()

	// Acquire write lock for detection
	d.mu.Lock()
	defer d.mu.Unlock()

	// Double-check in case another goroutine populated the cache
	if d.cachedPlatform != nil {
		cached := *d.cachedPlatform
		return &cached, nil
	}

	// Perform actual detection
	platform := &Platform{
		OS:           runtime.GOOS,
		Architecture: runtime.GOARCH,
	}

	switch platform.OS {
	case "linux":
		if err := d.detectLinuxDistro(platform); err != nil {
			return nil, fmt.Errorf("failed to detect Linux distro: %w", err)
		}
	case "darwin":
		if err := d.detectMacOSVersionContext(ctx, platform); err != nil {
			return nil, fmt.Errorf("failed to detect macOS version: %w", err)
		}
	case "windows":
		if err := d.detectWindowsVersionContext(ctx, platform); err != nil {
			return nil, fmt.Errorf("failed to detect Windows version: %w", err)
		}
	}

	// Detect desktop environment (Linux only for now)
	if platform.OS == "linux" {
		d.detectDesktopEnvironmentContext(ctx, platform)
	}

	// Detect available package managers
	d.detectPackageManagers(platform)

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Cache the result
	d.cachedPlatform = platform

	return platform, nil
}

// detectLinuxDistro detects the Linux distribution
func (d *Detector) detectLinuxDistro(platform *Platform) error {
	// Try /etc/os-release first (most modern distributions)
	if osRelease, err := d.parseOSRelease(); err == nil {
		platform.Distribution = osRelease["ID"]
		platform.DistributionLike = strings.Fields(osRelease["ID_LIKE"])
		platform.Version = osRelease["VERSION_ID"]
		return nil
	}

	// Fallback methods for older systems
	distroChecks := map[string]string{
		"ubuntu":   "/etc/debian_version",
		"debian":   "/etc/debian_version",
		"fedora":   "/etc/fedora-release",
		"centos":   "/etc/centos-release",
		"rhel":     "/etc/redhat-release",
		"arch":     "/etc/arch-release",
		"opensuse": "/etc/SuSE-release",
	}

	for distro, file := range distroChecks {
		if _, err := os.Stat(file); err == nil {
			platform.Distribution = distro
			break
		}
	}

	if platform.Distribution == "" {
		platform.Distribution = "unknown"
	}

	return nil
}

// parseOSRelease parses /etc/os-release file
func (d *Detector) parseOSRelease() (map[string]string, error) {
	file, err := os.Open("/etc/os-release")
	if err != nil {
		return nil, err
	}
	defer file.Close()

	result := make(map[string]string)
	scanner := bufio.NewScanner(file)

	for scanner.Scan() {
		line := scanner.Text()
		if strings.Contains(line, "=") {
			parts := strings.SplitN(line, "=", 2)
			key := parts[0]
			value := unquoteOSReleaseValue(parts[1])
			result[key] = value
		}
	}

	return result, scanner.Err()
}

// unquoteOSReleaseValue removes one pair of matching double or single quotes,
// both of which os-release(5) permits.
func unquoteOSReleaseValue(value string) string {
	if len(value) >= 2 && (value[0] == '"' || value[0] == '\'') && value[len(value)-1] == value[0] {
		return value[1 : len(value)-1]
	}
	return value
}

// detectMacOSVersion detects macOS version
func (d *Detector) detectMacOSVersion(platform *Platform) error {
	return d.detectMacOSVersionContext(context.Background(), platform)
}
func (d *Detector) detectMacOSVersionContext(parent context.Context, platform *Platform) error {
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()

	// sw_vers ships at a fixed path; MCP clients and launchd often start DevEx
	// with a PATH that does not include /usr/bin.
	cmd := exec.CommandContext(ctx, "/usr/bin/sw_vers", "-productVersion")
	output, err := cmd.Output()
	if err != nil {
		return err
	}

	platform.Version = strings.TrimSpace(string(output))
	platform.Distribution = "macos"
	return nil
}

// detectWindowsVersion detects Windows version
func (d *Detector) detectWindowsVersion(platform *Platform) error {
	return d.detectWindowsVersionContext(context.Background(), platform)
}

func (d *Detector) detectWindowsVersionViaShell(parent context.Context, platform *Platform) error {
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, "powershell", "-Command", "(Get-CimInstance Win32_OperatingSystem).Version")
	output, err := cmd.Output()
	if err != nil {
		// Fallback to older method
		cmd = exec.CommandContext(ctx, "cmd", "/c", "ver")
		output, err = cmd.Output()
		if err != nil {
			return err
		}
	}

	platform.Version = strings.TrimSpace(string(output))
	platform.Distribution = "windows"
	return nil
}

// detectDesktopEnvironment detects the desktop environment on Linux
func (d *Detector) detectDesktopEnvironment(platform *Platform) {
	d.detectDesktopEnvironmentContext(context.Background(), platform)
}
func (d *Detector) detectDesktopEnvironmentContext(parent context.Context, platform *Platform) {
	// Check common environment variables
	envVars := []string{
		"XDG_CURRENT_DESKTOP",
		"DESKTOP_SESSION",
		"GDMSESSION",
		"KDE_SESSION_VERSION",
	}

	for _, envVar := range envVars {
		if value := os.Getenv(envVar); value != "" {
			desktop := strings.ToLower(value)
			// Normalize common desktop environment names
			switch {
			case strings.Contains(desktop, "gnome"):
				platform.DesktopEnv = "gnome"
				return
			case strings.Contains(desktop, "kde") || strings.Contains(desktop, "plasma"):
				platform.DesktopEnv = "kde"
				return
			case strings.Contains(desktop, "xfce"):
				platform.DesktopEnv = "xfce"
				return
			case strings.Contains(desktop, "mate"):
				platform.DesktopEnv = "mate"
				return
			case strings.Contains(desktop, "cinnamon"):
				platform.DesktopEnv = "cinnamon"
				return
			case strings.Contains(desktop, "lxde"):
				platform.DesktopEnv = "lxde"
				return
			case strings.Contains(desktop, "unity"):
				platform.DesktopEnv = "unity"
				return
			}
		}
	}

	// Fallback to process detection
	processes := []string{"gnome-session", "kded4", "kded5", "xfce4-session", "mate-session"}
	for _, proc := range processes {
		if d.processExistsContext(parent, proc) {
			switch proc {
			case "gnome-session":
				platform.DesktopEnv = "gnome"
			case "kded4", "kded5":
				platform.DesktopEnv = "kde"
			case "xfce4-session":
				platform.DesktopEnv = "xfce"
			case "mate-session":
				platform.DesktopEnv = "mate"
			}
			return
		}
	}

	// Default to unknown if we can't detect
	platform.DesktopEnv = "unknown"
}

// processExists checks if a process is currently running
func (d *Detector) processExists(name string) bool {
	return d.processExistsContext(context.Background(), name)
}
func (d *Detector) processExistsContext(parent context.Context, name string) bool {
	// Validate process name to prevent command injection
	if !isValidProcessName(name) {
		return false
	}

	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, "pgrep", name)
	err := cmd.Run()
	return err == nil
}

// isValidProcessName validates process names to prevent command injection
func isValidProcessName(name string) bool {
	// Allow only alphanumeric characters, hyphens, underscores, and dots
	// This covers legitimate process names while preventing injection
	matched, _ := regexp.MatchString(`^[a-zA-Z0-9_.-]+$`, name)
	return matched && len(name) > 0 && len(name) < 64
}

// detectPackageManagers records the providers this platform supports whose
// tool is on PATH. A manifest's detect list names the tool's executables
// (xbps-install for xbps); without one, the provider's name is the executable.
func (d *Detector) detectPackageManagers(platform *Platform) {
	platform.PackageManagers = nil
	for _, name := range providers.Names() {
		provider, ok := providers.Lookup(name)
		if ok && platform.supportsProvider(provider) && slices.ContainsFunc(provider.Executables(), d.commandExists) {
			platform.PackageManagers = append(platform.PackageManagers, name)
		}
	}
}

func (p *Platform) supportsProvider(provider providers.Provider) bool {
	family := p.OS
	if family == "darwin" {
		family = providers.MacOS
	}
	// Installed-only manifests omit platforms. A local plugin can run on this host.
	local := provider.InstalledOnly && len(provider.Platforms) == 0 && p.OS == runtime.GOOS
	if !local && !provider.Supports(family) {
		return false
	}
	if family != providers.Linux || len(provider.Distributions) == 0 {
		return true
	}
	// Derivatives such as Linux Mint (ID=linuxmint, ID_LIKE="ubuntu debian")
	// match the distributions they are based on.
	return slices.ContainsFunc(append([]string{p.Distribution}, p.DistributionLike...), func(id string) bool {
		return slices.Contains(provider.Distributions, strings.ToLower(id))
	})
}

// commandExists checks if a command exists in PATH
func (d *Detector) commandExists(cmd string) bool {
	// Validate command name to prevent path traversal
	if !isValidCommandName(cmd) {
		return false
	}

	_, err := exec.LookPath(cmd)
	return err == nil
}

// isValidCommandName validates command names to prevent path traversal and injection
func isValidCommandName(cmd string) bool {
	// Allow only alphanumeric characters, hyphens, underscores, and dots
	// No path separators or special characters
	matched, _ := regexp.MatchString(`^[a-zA-Z0-9_.-]+$`, cmd)
	return matched && len(cmd) > 0 && len(cmd) < 64 && !strings.Contains(cmd, "/") && !strings.Contains(cmd, "\\")
}

// GetRequiredPlugins returns the list of plugins needed for this platform
func (p *Platform) GetRequiredPlugins() []string {
	var plugins []string

	for _, provider := range p.getPrimaryPackageManagers() {
		plugins = append(plugins, provider.Plugin)
	}

	// Add OS-specific plugins (only if they exist)
	switch p.OS {
	case "linux":
		// TODO: Add system-setup when it exists in registry
		// plugins = append(plugins, "system-setup")

		// Skip distro-specific plugins for now - they don't exist yet
		// TODO: Add distro plugins when they're implemented
		// if p.Distribution != "unknown" && p.Distribution != "" {
		//     plugins = append(plugins, fmt.Sprintf("distro-%s", p.Distribution))
		// }

		// Add desktop environment plugin if detected (these do exist)
		if p.DesktopEnv != "unknown" && p.DesktopEnv != "" {
			plugins = append(plugins, fmt.Sprintf("desktop-%s", p.DesktopEnv))
		}
	case "darwin":
		// TODO: Add system-setup for macOS when it exists in registry
		// plugins = append(plugins, "system-setup")
		// TODO: Add macOS desktop plugins when implemented
		// plugins = append(plugins, "desktop-macos")
	case "windows":
		// TODO: Add system-setup for Windows when it exists in registry
		// plugins = append(plugins, "system-setup")
		// TODO: Add Windows desktop plugins when implemented
		// plugins = append(plugins, "desktop-windows")
	}

	// Add essential tool plugins
	plugins = append(plugins, "tool-shell")
	plugins = append(plugins, "tool-git")

	return plugins
}

// getPrimaryPackageManagers selects system providers whose tools were detected.
// WithRole returns names in lexical order, which breaks priority ties.
func (p *Platform) getPrimaryPackageManagers() []providers.Provider {
	var selected []providers.Provider
	for _, name := range providers.WithRole("system-packages") {
		provider, ok := providers.Lookup(name)
		if ok && p.supportsProvider(provider) && slices.Contains(p.PackageManagers, name) {
			selected = append(selected, provider)
		}
	}
	slices.SortStableFunc(selected, func(a, b providers.Provider) int { return cmp.Compare(a.Priority, b.Priority) })
	chosen := selected[:0]
	for _, candidate := range selected {
		if !slices.ContainsFunc(chosen, func(other providers.Provider) bool {
			return slices.Contains(other.Conflicts, candidate.Plugin) || slices.Contains(candidate.Conflicts, other.Plugin)
		}) {
			chosen = append(chosen, candidate)
		}
	}
	return chosen
}

// String describes the detected platform.
func (p *Platform) String() string {
	if p.OS == "linux" {
		return fmt.Sprintf("%s %s (%s %s)", p.Distribution, p.Version, p.OS, p.Architecture)
	}
	return fmt.Sprintf("%s %s (%s)", p.OS, p.Version, p.Architecture)
}
