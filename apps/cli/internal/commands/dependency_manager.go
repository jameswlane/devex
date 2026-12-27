package commands

import (
	"cmp"
	"context"
	"fmt"
	"os/exec"
	"path"
	"slices"
	"strings"
	"unicode"

	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// DependencyManager handles dependency analysis and management for uninstall operations
type DependencyManager struct {
	packageManager string
}

// NewDependencyManager creates a new dependency manager instance
func NewDependencyManager(_ types.Repository) *DependencyManager {
	p := platform.DetectPlatform()
	pm := detectPackageManager(&p)

	return &DependencyManager{
		packageManager: pm,
	}
}

// detectPackageManager prefers the current distribution, then its parents.
// PATH only breaks a miss when the platform cannot identify a provider.
func detectPackageManager(p *platform.DetectionResult) string {
	candidates := providers.WithRole("system-packages")
	slices.SortStableFunc(candidates, func(a, b string) int {
		left, _ := providers.Lookup(a)
		right, _ := providers.Lookup(b)
		return cmp.Compare(left.Priority, right.Priority)
	})
	for _, id := range append([]string{p.Distribution}, p.DistributionLike...) {
		for _, name := range candidates {
			provider, _ := providers.Lookup(name)
			if provider.CatalogKnown && provider.Catalog.Dependents && slices.Contains(provider.Distributions, id) {
				return name
			}
		}
	}
	for _, name := range candidates {
		policy := providers.Policy(name)
		if !policy.Known || !policy.Dependents {
			continue
		}
		// The provider's detect executables, not its name: xbps is
		// xbps-install, nixpkgs is nix-env.
		provider, _ := providers.Lookup(name)
		for _, executable := range provider.Executables() {
			if _, err := exec.LookPath(executable); err == nil {
				return name
			}
		}
	}
	return ""
}

// dependencyProvider falls back to the system manager only for providers
// sharing the system package database.
func (dm *DependencyManager) dependencyProvider(method string) (string, bool) {
	policy := providers.Policy(method)
	if policy.Dependents {
		return method, true
	}
	if system := providers.Policy(dm.packageManager).Resource; system != "" && system != policy.Resource {
		return "", policy.Resource != "" // yum on an apt host: nothing can answer
	}
	return dm.packageManager, policy.Resource != ""
}

// GetDependents returns installed packages that depend on packageName.
func (dm *DependencyManager) GetDependents(ctx context.Context, manager, packageName string) ([]string, error) {
	if manager == "" {
		return nil, fmt.Errorf("no system provider for dependency checks")
	}
	names, err := installers.PackageQuery(ctx, manager, sdk.CommandDependents, packageName)
	for i, name := range names {
		names[i] = strings.TrimSpace(strings.TrimPrefix(name, "|"))
	}
	return names, err
}

// IsSystemPackage checks if a package is a critical system package
func (dm *DependencyManager) IsSystemPackage(packageName string) bool {
	if criticalPackage(packageName) {
		return true
	}
	for _, pattern := range providers.Policy(dm.packageManager).Protect {
		if matched, _ := path.Match(pattern, packageName); matched {
			return true
		}
	}
	return false
}

func criticalPackage(packageName string) bool {
	// List of critical system packages that should never be removed
	criticalPackages := []string{
		"kernel", "linux", "systemd", "init", "bash", "sh", "coreutils",
		"glibc", "libc", "gcc", "binutils", "make", "sudo", "openssh",
		"grub", "grub2", "bootloader", "udev", "dbus", "networkmanager",
		"systemd-sysv", "sysvinit", "util-linux", "procps", "findutils",
		"initramfs", "mkinitcpio", "libgcc", "libselinux", "selinux",
		"policycoreutils", "archlinux", "libsystemd", "libudev",
		"diffutils", "grep", "gawk", "sed", "tar", "gzip", "bzip2",
	}

	words := strings.FieldsFunc(strings.ToLower(packageName), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	for _, critical := range criticalPackages {
		parts := strings.Split(critical, "-")
		for i := 0; i+len(parts) <= len(words); i++ {
			if slices.EqualFunc(words[i:i+len(parts)], parts, criticalWord) {
				return true
			}
		}
	}
	return false
}

func criticalWord(word, critical string) bool {
	suffix, ok := strings.CutPrefix(word, critical)
	return ok && strings.TrimLeftFunc(suffix, unicode.IsDigit) == ""
}
