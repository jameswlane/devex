package platform

import (
	"maps"
	"os"
	"runtime"
	"slices"
	"strings"
)

// RuntimeProvider interface for runtime information
type RuntimeProvider interface {
	GOOS() string
	GOARCH() string
}

// DefaultRuntimeProvider implements RuntimeProvider using the actual runtime
type DefaultRuntimeProvider struct{}

func (d DefaultRuntimeProvider) GOOS() string   { return runtime.GOOS }
func (d DefaultRuntimeProvider) GOARCH() string { return runtime.GOARCH }

// FileSystemProvider interface for file system operations
type FileSystemProvider interface {
	ReadFile(filename string) ([]byte, error)
	Stat(name string) (os.FileInfo, error)
}

// DefaultFileSystemProvider implements FileSystemProvider using os package
type DefaultFileSystemProvider struct{}

func (d DefaultFileSystemProvider) ReadFile(filename string) ([]byte, error) {
	return os.ReadFile(filename)
}

func (d DefaultFileSystemProvider) Stat(name string) (os.FileInfo, error) {
	return os.Stat(name)
}

// DetectionResult represents the result of platform detection
type DetectionResult struct {
	DistributionLike []string
	OS               string
	DesktopEnv       string
	Distribution     string
	Version          string
	// UbuntuRelease is the Ubuntu release the host is based on (from
	// UBUNTU_CODENAME), or "" when unknown.
	UbuntuRelease string
	// DebianRelease is the Debian major release the host is based on (from
	// /etc/debian_version), or "" when unknown.
	DebianRelease string
	Architecture  string
	// Libc is the Linux C library: "glibc", "musl", or "" when unknown or
	// not Linux.
	Libc string
}

// PlatformDetector handles platform detection with configurable dependencies
type PlatformDetector struct {
	runtime RuntimeProvider
	fs      FileSystemProvider
}

// NewPlatformDetector creates a new platform detector with default providers
func NewPlatformDetector() *PlatformDetector {
	return &PlatformDetector{
		runtime: DefaultRuntimeProvider{},
		fs:      DefaultFileSystemProvider{},
	}
}

// NewPlatformDetectorWithProviders creates a platform detector with custom providers
func NewPlatformDetectorWithProviders(runtime RuntimeProvider, fs FileSystemProvider) *PlatformDetector {
	return &PlatformDetector{
		runtime: runtime,
		fs:      fs,
	}
}

// DetectPlatform detects the current platform information
func DetectPlatform() DetectionResult {
	detector := NewPlatformDetector()
	return detector.Detect()
}

// Detect performs platform detection using the configured providers
func (pd *PlatformDetector) Detect() DetectionResult {
	return DetectionResult{
		OS:               pd.runtime.GOOS(),
		DesktopEnv:       pd.detectDesktopEnvironment(),
		Distribution:     pd.detectDistribution(),
		DistributionLike: pd.detectDistributionLike(),
		Version:          pd.detectVersion(),
		UbuntuRelease:    pd.detectUbuntuRelease(),
		DebianRelease:    pd.detectDebianRelease(),
		Architecture:     pd.runtime.GOARCH(),
		Libc:             pd.detectLibc(),
	}
}

// Linux C library names reported by DetectionResult.Libc.
const (
	LibcGlibc = "glibc"
	LibcMusl  = "musl"
)

// detectLibc reports the Linux C library from /usr/bin/ldd, as the
// detect-libc npm package does: musl's ldd runs the musl loader and glibc's
// names the GNU C Library. A glibc host with Debian's musl package keeps
// glibc's ldd.
func (pd *PlatformDetector) detectLibc() string {
	if pd.runtime.GOOS() != "linux" {
		return ""
	}
	data, err := pd.fs.ReadFile("/usr/bin/ldd")
	if err != nil {
		return ""
	}
	content := string(data)
	switch {
	case strings.Contains(content, "musl"):
		return LibcMusl
	case strings.Contains(content, "GNU C Library"), strings.Contains(content, "glibc"):
		return LibcGlibc
	default:
		return ""
	}
}

// detectDesktopEnvironment detects the desktop environment on Linux
func (pd *PlatformDetector) detectDesktopEnvironment() string {
	if pd.runtime.GOOS() != "linux" {
		return pd.runtime.GOOS() // "darwin" or "windows"
	}

	if desktop := sessionDesktop(); desktop != "" {
		return desktop
	}
	// Check environment variables for desktop environment
	if os.Getenv("GNOME_DESKTOP_SESSION_ID") != "" ||
		strings.Contains(os.Getenv("XDG_CURRENT_DESKTOP"), "GNOME") {
		return "gnome"
	}

	if os.Getenv("KDE_FULL_SESSION") != "" ||
		strings.Contains(os.Getenv("XDG_CURRENT_DESKTOP"), "KDE") {
		return "kde"
	}

	if strings.Contains(os.Getenv("XDG_CURRENT_DESKTOP"), "XFCE") {
		return "xfce"
	}

	if strings.Contains(os.Getenv("XDG_CURRENT_DESKTOP"), "Unity") {
		return "unity"
	}

	return "unknown"
}

// Prefer the first recognized session in e.g. Budgie:GNOME. Names can have a
// suffix, such as plasmawayland or budgie-desktop. Display-manager session IDs
// such as "default" don't count.
// Platform detection runs before the plugin index is available.
func sessionDesktop() string {
	for _, key := range []string{"XDG_CURRENT_DESKTOP", "DESKTOP_SESSION"} {
		for value := range strings.SplitSeq(strings.ToLower(os.Getenv(key)), ":") {
			name := strings.TrimPrefix(value, "x-")
			if strings.HasPrefix(name, "plasma") {
				return "kde"
			}
			for _, desktop := range []string{"budgie", "cinnamon", "cosmic", "gnome", "kde", "lxde", "lxqt", "mate", "pantheon", "unity", "xfce"} {
				if strings.HasPrefix(name, desktop) {
					return desktop
				}
			}
		}
	}
	return ""
}

// detectDistribution detects the Linux distribution
func (pd *PlatformDetector) detectDistribution() string {
	if pd.runtime.GOOS() != "linux" {
		return ""
	}

	// Try to read /etc/os-release
	if data, err := pd.fs.ReadFile("/etc/os-release"); err == nil {
		content := string(data)
		for _, line := range strings.Split(content, "\n") {
			if strings.HasPrefix(line, "ID=") {
				return unquoteOSReleaseValue(strings.TrimPrefix(line, "ID="))
			}
		}
	}

	// Fallback to checking specific files
	for file, distro := range releaseFileIDs {
		if _, err := pd.fs.Stat(file); err == nil {
			return distro
		}
	}

	return "unknown"
}

// detectVersion detects the OS version
func (pd *PlatformDetector) detectVersion() string {
	if pd.runtime.GOOS() != "linux" {
		return ""
	}

	// Try to read version from /etc/os-release
	if data, err := pd.fs.ReadFile("/etc/os-release"); err == nil {
		content := string(data)
		for _, line := range strings.Split(content, "\n") {
			if strings.HasPrefix(line, "VERSION_ID=") {
				return unquoteOSReleaseValue(strings.TrimPrefix(line, "VERSION_ID="))
			}
		}
	}

	return "unknown"
}

// IsSupportedPlatform checks if the current platform is supported
func IsSupportedPlatform() bool {
	detector := NewPlatformDetector()
	return detector.IsSupported()
}

// IsSupported checks if the platform is supported
func (pd *PlatformDetector) IsSupported() bool {
	switch pd.runtime.GOOS() {
	case "linux", "darwin", "windows":
		return true
	default:
		return false
	}
}

// detectDistributionLike reads the ordered parent distributions from os-release.
func (pd *PlatformDetector) detectDistributionLike() []string {
	if pd.runtime.GOOS() != "linux" {
		return nil
	}
	data, err := pd.fs.ReadFile("/etc/os-release")
	if err != nil {
		return nil
	}
	for _, line := range strings.Split(string(data), "\n") {
		if value, ok := strings.CutPrefix(strings.TrimSpace(line), "ID_LIKE="); ok {
			return strings.Fields(unquoteOSReleaseValue(value))
		}
	}
	return nil
}

var releaseFileIDs = map[string]string{
	"/etc/ubuntu-release":      "ubuntu",
	"/etc/debian_version":      "debian",
	"/etc/redhat-release":      "rhel",
	"/etc/centos-release":      "centos",
	"/etc/fedora-release":      "fedora",
	"/etc/arch-release":        "arch",
	"/etc/manjaro-release":     "manjaro",
	"/etc/endeavouros-release": "endeavouros",
	"/etc/arcolinux-release":   "arcolinux",
	"/etc/garuda-release":      "garuda",
	"/etc/SUSE-release":        "opensuse",
	"/etc/SuSE-release":        "opensuse",
	"/usr/lib/os-release":      "opensuse", // Modern openSUSE systems
}

// ReleaseFileIDs lists the distribution IDs that fallback detection recognizes.
func ReleaseFileIDs() []string { return slices.Collect(maps.Values(releaseFileIDs)) }
