package commands

import (
	"cmp"
	"context"
	"fmt"
	"os/exec"
	"path"
	"slices"
	"strings"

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

// GetDependents returns installed packages that depend on packageName.
func (dm *DependencyManager) GetDependents(ctx context.Context, packageName string) ([]string, error) {
	if dm.packageManager == "" {
		return nil, fmt.Errorf("no system provider for dependency checks")
	}
	return installers.PackageQuery(ctx, dm.packageManager, sdk.CommandDependents, packageName)
}

// IsSystemPackage checks if a package is a critical system package
func (dm *DependencyManager) IsSystemPackage(packageName string) bool {
	// List of critical system packages that should never be removed
	criticalPackages := []string{
		"kernel", "linux", "systemd", "init", "bash", "sh", "coreutils",
		"glibc", "libc", "gcc", "binutils", "make", "sudo", "openssh",
		"grub", "grub2", "bootloader", "udev", "dbus", "networkmanager",
		"systemd-sysv", "sysvinit", "util-linux", "procps", "findutils",
		"diffutils", "grep", "gawk", "sed", "tar", "gzip", "bzip2",
	}

	packageLower := strings.ToLower(packageName)
	for _, critical := range criticalPackages {
		if strings.Contains(packageLower, critical) {
			return true
		}
	}

	for _, pattern := range providers.Policy(dm.packageManager).Protect {
		if matched, _ := path.Match(pattern, packageName); matched {
			return true
		}
	}
	return false
}
