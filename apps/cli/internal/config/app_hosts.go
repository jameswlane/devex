package config

import (
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/Masterminds/semver/v3"

	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

type representativeHost struct {
	goos     string
	detected platform.DetectionResult
}

// linuxDistroProfile describes a distribution as its os-release file does.
type linuxDistroProfile struct {
	id             string
	like           []string
	versions       []string
	releases       string   // version range these like values hold for; empty means every release
	versionTargets []string // other target IDs that share this distro's version numbering
	libcs          []string // defaults to glibc when empty
}

var (
	elVersionTargets = []string{"rhel", "centos", "rocky", "almalinux", "ol"}
	bothLibcs        = []string{platform.LibcGlibc, platform.LibcMusl}
	defaultArches    = []string{"amd64", "arm64"}
)

var knownLinuxDistros = []linuxDistroProfile{
	{id: "debian", versions: []string{"12", ""}},
	{id: "ubuntu", like: []string{"debian"}, versions: []string{"24.04"}},
	{id: "linuxmint", like: []string{"ubuntu", "debian"}, versions: []string{"20.3", "21.3", "22"}, releases: ">=17"},
	{id: "linuxmint", like: []string{"debian"}, versions: []string{"6"}, releases: "<17"}, // LMDE
	{id: "pop", like: []string{"ubuntu", "debian"}, versions: []string{"24.04"}, versionTargets: []string{"ubuntu"}},
	{id: "neon", like: []string{"ubuntu", "debian"}, versions: []string{"24.04"}, versionTargets: []string{"ubuntu"}},
	{id: "raspbian", like: []string{"debian"}, versions: []string{"12"}, versionTargets: []string{"debian"}},
	{id: "kali", like: []string{"debian"}, versions: []string{"2025.3"}},
	{id: "fedora", versions: []string{"42"}},
	{id: "rhel", like: []string{"fedora"}, versions: []string{"9"}, releases: "<10", versionTargets: elVersionTargets},
	{id: "rhel", like: []string{"centos", "fedora"}, versions: []string{"10"}, releases: ">=10", versionTargets: elVersionTargets},
	{id: "centos", like: []string{"rhel", "fedora"}, versions: []string{"9"}, versionTargets: elVersionTargets},
	{id: "rocky", like: []string{"rhel", "centos", "fedora"}, versions: []string{"9"}, versionTargets: elVersionTargets},
	{id: "almalinux", like: []string{"rhel", "centos", "fedora"}, versions: []string{"9"}, versionTargets: elVersionTargets},
	{id: "ol", like: []string{"fedora"}, versions: []string{"9"}, versionTargets: elVersionTargets},
	{id: "amzn", like: []string{"centos", "rhel", "fedora"}, versions: []string{"2"}, releases: "~2"},
	{id: "amzn", like: []string{"fedora"}, versions: []string{"2023"}, releases: ">=2023"},
	{id: "arch", versions: []string{""}},
	{id: "manjaro", like: []string{"arch"}, versions: []string{""}},
	{id: "endeavouros", like: []string{"arch"}, versions: []string{""}},
	{id: "cachyos", like: []string{"arch"}, versions: []string{""}},
	{id: "opensuse-leap", like: []string{"suse", "opensuse"}, versions: []string{"15.6"}},
	{id: "opensuse-tumbleweed", like: []string{"opensuse", "suse"}, versions: []string{"20251201"}},
	{id: "sles", like: []string{"suse"}, versions: []string{"15.6"}, releases: "<16"},
	{id: "sles", like: []string{"suse", "opensuse"}, versions: []string{"16.0"}, releases: ">=16"},
	{id: "alpine", versions: []string{"3.22"}, libcs: []string{platform.LibcMusl}},
	{id: "void", versions: []string{""}, libcs: bothLibcs},
	{id: "gentoo", versions: []string{"2.18"}, libcs: bothLibcs},
}

var knownLinuxDistroIDs = func() map[string]bool {
	ids := make(map[string]bool, len(knownLinuxDistros))
	for _, d := range knownLinuxDistros {
		ids[d.id] = true
	}
	return ids
}()

func (d linuxDistroProfile) hasRelease(version string) bool {
	if d.releases == "" {
		return true
	}
	releases, err := semver.NewConstraint(d.releases)
	if err != nil {
		return false
	}
	v, err := semver.NewVersion(version)
	return err == nil && releases.Check(v)
}

var versionNumberPattern = regexp.MustCompile(`\d+(?:\.\d+){0,2}`)

// representativeHosts enumerates, in a fixed order, hosts that cover the
// platform constraints opts declare, plus the current host.
func representativeHosts(opts []types.InstallOption) []representativeHost {
	var has386, hasARM bool
	extraDistroSet := map[string]bool{}
	sampledByTarget := map[string][]string{}

	for _, opt := range opts {
		if strings.TrimSpace(opt.Provider) == "" {
			continue
		}
		for _, raw := range opt.Platforms {
			spec, err := types.ParsePlatformSpec(raw)
			if err != nil {
				continue
			}
			if spec.OSFamily() != "linux" {
				continue
			}
			switch spec.Arch {
			case "386":
				has386 = true
			case "arm":
				hasARM = true
			}
			if spec.Target != "linux" && !knownLinuxDistroIDs[spec.Target] {
				extraDistroSet[spec.Target] = true
			}
			if spec.Version != "" {
				for _, v := range sampleConstraintVersions(spec.Version) {
					if !slices.Contains(sampledByTarget[spec.Target], v) {
						sampledByTarget[spec.Target] = append(sampledByTarget[spec.Target], v)
					}
				}
			}
		}
	}

	for target := range sampledByTarget {
		sort.Strings(sampledByTarget[target])
	}

	linuxArches := append([]string(nil), defaultArches...)
	if has386 {
		linuxArches = append(linuxArches, "386")
	}
	if hasARM {
		linuxArches = append(linuxArches, "arm")
	}

	var hosts []representativeHost
	add := func(goos string, detected platform.DetectionResult) {
		detected.OS = goos
		hosts = append(hosts, representativeHost{goos: goos, detected: detected})
	}

	distros := slices.Clone(knownLinuxDistros)
	for _, id := range sortedKeys(extraDistroSet) {
		distros = append(distros, linuxDistroProfile{id: id, versions: []string{""}, libcs: bothLibcs})
	}
	// A distribution no option names, matched only by "linux" options.
	distros = append(distros, linuxDistroProfile{versions: []string{""}, versionTargets: []string{"linux"}, libcs: bothLibcs})
	for _, distro := range distros {
		versions := slices.Clone(distro.versions)
		for _, target := range append([]string{distro.id}, distro.versionTargets...) {
			for _, v := range sampledByTarget[target] {
				if !slices.Contains(versions, v) && distro.hasRelease(v) {
					versions = append(versions, v)
				}
			}
		}
		libcs := distro.libcs
		if len(libcs) == 0 {
			libcs = []string{platform.LibcGlibc}
		}
		for _, arch := range linuxArches {
			for _, libc := range libcs {
				for _, ver := range versions {
					add("linux", platform.DetectionResult{
						Distribution:     distro.id,
						DistributionLike: distro.like,
						Version:          ver,
						Architecture:     arch,
						Libc:             libc,
					})
				}
			}
		}
	}

	for _, osName := range []string{"macos", "windows"} {
		for _, arch := range defaultArches {
			add(osName, platform.DetectionResult{Architecture: arch})
		}
	}

	// The current host is checked as it is, even if its distribution is not
	// listed here.
	currentOS := types.CatalogOS()
	if currentOS == "darwin" {
		currentOS = "macos"
	}
	add(currentOS, types.CatalogPlatform())

	return hosts
}

// shareHost reports whether at least one representative host matches an install
// option from a and an install option from b.
func shareHost(a, b []types.InstallOption) bool {
	if len(a) == 0 || len(b) == 0 {
		return false
	}
	combined := make([]types.InstallOption, 0, len(a)+len(b))
	combined = append(combined, a...)
	combined = append(combined, b...)
	for _, host := range representativeHosts(combined) {
		if !slices.ContainsFunc(a, func(opt types.InstallOption) bool {
			return opt.MatchesHost(host.goos, host.detected)
		}) {
			continue
		}
		if slices.ContainsFunc(b, func(opt types.InstallOption) bool {
			return opt.MatchesHost(host.goos, host.detected)
		}) {
			return true
		}
	}
	return false
}

// sampleConstraintVersions returns sample versions around every version number
// mentioned in constraint (v, v+patch, v+minor, v+major, and just below v) so
// every interval of >=, <, ~, ^, !=, wildcard, and range constraints is hit.
func sampleConstraintVersions(constraint string) []string {
	matches := versionNumberPattern.FindAllString(constraint, -1)
	if len(matches) == 0 {
		return nil
	}
	var out []string
	add := func(v string) {
		if !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	for _, raw := range matches {
		parts := strings.Split(raw, ".")
		major, err := strconv.ParseUint(parts[0], 10, 64)
		if err != nil {
			continue
		}
		var minor, patch uint64
		if len(parts) >= 2 {
			minor, err = strconv.ParseUint(parts[1], 10, 64)
			if err != nil {
				continue
			}
		}
		if len(parts) >= 3 {
			patch, err = strconv.ParseUint(parts[2], 10, 64)
			if err != nil {
				continue
			}
		}
		add(fmt.Sprintf("%d.%d.%d", major, minor, patch))
		add(fmt.Sprintf("%d.%d.%d", major, minor, patch+1))
		add(fmt.Sprintf("%d.%d.0", major, minor+1))
		add(fmt.Sprintf("%d.0.0", major+1))
		switch {
		case patch > 0:
			add(fmt.Sprintf("%d.%d.%d", major, minor, patch-1))
		case minor > 0:
			add(fmt.Sprintf("%d.%d.0", major, minor-1))
		case major > 0:
			add(fmt.Sprintf("%d.0.0", major-1))
		}
	}
	return out
}
