package trybox

import (
	_ "embed"
	"fmt"
	"slices"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/platform"
)

//go:embed zypper-setup.sh
var zypperSetupScript string

const aptRetriesConfig = "Acquire::Retries \"5\";\nAcquire::http::Timeout \"20\";\nAcquire::https::Timeout \"20\";\n"

var (
	aptPackages = []string{
		"ca-certificates",
		"curl",
		"git",
		"gzip",
		"procps",
		"sudo",
		"tar",
		"unzip",
		"xz-utils",
	}
	dnfPackages = []string{
		"ca-certificates",
		"curl",
		"git",
		"gzip",
		"procps-ng",
		"sudo",
		"tar",
		"unzip",
		"xz",
		"shadow-utils",
	}
	zypperPackages = []string{
		"ca-certificates",
		"curl",
		"git",
		"gzip",
		"procps",
		"sudo",
		"tar",
		"unzip",
		"xz",
		"shadow",
	}
	pacmanPackages = []string{
		"ca-certificates",
		"curl",
		"git",
		"gzip",
		"procps-ng",
		"sudo",
		"tar",
		"unzip",
		"xz",
	}
)

var (
	bothArchs = []string{"amd64", "arm64"}
	amd64Only = []string{"amd64"}
)

var supportedImages = []Image{
	{
		Ref:           "docker.io/library/ubuntu:24.04",
		Name:          "Ubuntu 24.04",
		Distribution:  "ubuntu",
		Version:       "24.04",
		Architectures: bothArchs,
		Packages:      aptPackages,
	},
	{
		Ref:           "docker.io/library/ubuntu:26.04",
		Name:          "Ubuntu 26.04",
		Distribution:  "ubuntu",
		Version:       "26.04",
		Architectures: bothArchs,
		Packages:      aptPackages,
	},
	{
		Ref:           "docker.io/library/debian:12",
		Name:          "Debian 12",
		Distribution:  "debian",
		Version:       "12",
		Architectures: bothArchs,
		Packages:      aptPackages,
	},
	{
		Ref:           "docker.io/library/debian:13",
		Name:          "Debian 13",
		Distribution:  "debian",
		Version:       "13",
		Architectures: bothArchs,
		Packages:      aptPackages,
	},
	{
		Ref:           "docker.io/library/fedora:44",
		Name:          "Fedora 44",
		Distribution:  "fedora",
		Version:       "44",
		Architectures: bothArchs,
		Packages:      dnfPackages,
	},
	{
		Ref:           "docker.io/library/fedora:45",
		Name:          "Fedora 45",
		Distribution:  "fedora",
		Version:       "45",
		Architectures: bothArchs,
		Packages:      dnfPackages,
	},
	{
		Ref:           "quay.io/centos/centos:stream9",
		Name:          "CentOS Stream 9",
		Distribution:  "centos",
		Version:       "9",
		Architectures: bothArchs,
		Packages:      dnfPackages,
	},
	{
		Ref:           "quay.io/centos/centos:stream10",
		Name:          "CentOS Stream 10",
		Distribution:  "centos",
		Version:       "10",
		Architectures: bothArchs,
		Packages:      dnfPackages,
	},
	{
		Ref:           "docker.io/opensuse/leap:16.0",
		Name:          "openSUSE Leap 16.0",
		Distribution:  "opensuse-leap",
		Version:       "16.0",
		Architectures: bothArchs,
		Packages:      zypperPackages,
	},
	{
		Ref:           "docker.io/opensuse/leap:16.1",
		Name:          "openSUSE Leap 16.1",
		Distribution:  "opensuse-leap",
		Version:       "16.1",
		Architectures: bothArchs,
		Packages:      zypperPackages,
	},
	{
		Ref:           "docker.io/opensuse/tumbleweed:latest",
		Name:          "openSUSE Tumbleweed",
		Distribution:  "opensuse-tumbleweed",
		Version:       "",
		Architectures: bothArchs,
		Packages:      zypperPackages,
	},
	{
		Ref:           "docker.io/library/archlinux:base",
		Name:          "Arch Linux",
		Distribution:  "arch",
		Version:       "",
		Architectures: amd64Only,
		Packages:      pacmanPackages,
	},
}

// cloneImage returns a copy with independent slice backing arrays.
func cloneImage(img Image) Image {
	img.Architectures = slices.Clone(img.Architectures)
	img.Packages = slices.Clone(img.Packages)
	return img
}

// supportedSystemsText lists every supported system for error messages.
func supportedSystemsText() string {
	return "Ubuntu 24.04/26.04, Debian 12/13, Fedora 44/45, CentOS Stream 9/10, openSUSE Leap 16.0/16.1, openSUSE Tumbleweed, Arch Linux (amd64 only), plus Ubuntu/Debian derivatives of those releases and RHEL/Rocky/AlmaLinux 9/10"
}

func imageFor(computer platform.DetectionResult) (Choice, error) {
	if !strings.EqualFold(strings.TrimSpace(computer.OS), "linux") {
		return Choice{}, fmt.Errorf("devex try only supports Linux containers, not %q; supported systems: %s", computer.OS, supportedSystemsText())
	}
	if strings.EqualFold(strings.TrimSpace(computer.Libc), platform.LibcMusl) {
		return Choice{}, fmt.Errorf("musl-based Linux (%s) is not supported by devex try; supported systems: %s", formatSystemName(computer), supportedSystemsText())
	}

	distro := strings.ToLower(strings.TrimSpace(computer.Distribution))
	version := strings.TrimSpace(computer.Version)
	arch := strings.ToLower(strings.TrimSpace(computer.Architecture))

	img, standIn, ok := matchImage(computer, distro, version)
	if !ok {
		return Choice{}, fmt.Errorf("%s is not supported by devex try; supported systems: %s", formatSystemName(computer), supportedSystemsText())
	}
	if !slices.Contains(img.Architectures, arch) {
		return Choice{}, fmt.Errorf("%s is not available for %s (supported architectures: %s); supported systems: %s",
			img.Name, archOrUnknown(arch), strings.Join(img.Architectures, ", "), supportedSystemsText())
	}

	system := img.Name
	if standIn {
		system = formatSystemName(computer)
	}
	return Choice{
		Image:   cloneImage(img),
		System:  system,
		StandIn: standIn,
	}, nil
}

func matchImage(computer platform.DetectionResult, distro, version string) (Image, bool, bool) {
	if img, ok := findDirectImage(distro, version); ok {
		return img, false, true
	}

	// Direct distributions with an unlisted release must not fall back to a
	// parent image (for example, Ubuntu 22.04 must not stand in as Debian 12).
	if isDirectDistro(distro) {
		return Image{}, false, false
	}

	// Enterprise Linux 9.x and 10.x use CentOS Stream 9/10 as stand-ins.
	if distro == "rhel" || distro == "rocky" || distro == "almalinux" {
		if major := majorVersion(version); major == "9" || major == "10" {
			if img, ok := findDirectImage("centos", major); ok {
				return img, true, true
			}
		}
		return Image{}, false, false
	}

	// Kali tracks Debian testing and must never match a Debian stable image.
	if distro == "kali" {
		return Image{}, false, false
	}

	// Ubuntu-based derivatives (Linux Mint, Pop!_OS, KDE neon, ...).
	if parentUbuntu := strings.TrimSpace(computer.ParentVersion("ubuntu")); parentUbuntu != "" {
		if img, ok := findDirectImage("ubuntu", parentUbuntu); ok {
			return img, true, true
		}
		return Image{}, false, false
	}
	if hasDistroLike(computer.DistributionLike, "ubuntu") {
		return Image{}, false, false
	}

	// Debian-based derivatives (LMDE, Raspbian, ...).
	if parentDebian := strings.TrimSpace(computer.ParentVersion("debian")); parentDebian != "" {
		if img, ok := findDirectImage("debian", parentDebian); ok {
			return img, true, true
		}
	}

	return Image{}, false, false
}

func findDirectImage(distro, version string) (Image, bool) {
	for _, img := range supportedImages {
		if img.Distribution != distro {
			continue
		}
		if img.Version == "" || img.Version == version {
			return img, true
		}
	}
	return Image{}, false
}

func isDirectDistro(distro string) bool {
	for _, img := range supportedImages {
		if img.Distribution == distro {
			return true
		}
	}
	return false
}

func hasDistroLike(likes []string, target string) bool {
	for _, like := range likes {
		if strings.EqualFold(strings.TrimSpace(like), target) {
			return true
		}
	}
	return false
}

func majorVersion(version string) string {
	major, _, _ := strings.Cut(strings.TrimSpace(version), ".")
	if major == "" {
		return ""
	}
	for i := 0; i < len(major); i++ {
		if major[i] < '0' || major[i] > '9' {
			return ""
		}
	}
	return major
}

func archOrUnknown(arch string) string {
	if arch == "" {
		return "unknown architecture"
	}
	return arch
}

var displayDistroNames = map[string]string{
	"almalinux":           "AlmaLinux",
	"alpine":              "Alpine Linux",
	"arch":                "Arch Linux",
	"centos":              "CentOS Stream",
	"debian":              "Debian",
	"elementary":          "elementary OS",
	"fedora":              "Fedora",
	"kali":                "Kali Linux",
	"linuxmint":           "Linux Mint",
	"manjaro":             "Manjaro",
	"neon":                "KDE neon",
	"opensuse-leap":       "openSUSE Leap",
	"opensuse-tumbleweed": "openSUSE Tumbleweed",
	"pop":                 "Pop!_OS",
	"raspbian":            "Raspbian",
	"rhel":                "RHEL",
	"rocky":               "Rocky Linux",
	"ubuntu":              "Ubuntu",
	"zorin":               "Zorin OS",
}

func formatSystemName(computer platform.DetectionResult) string {
	distro := strings.ToLower(strings.TrimSpace(computer.Distribution))
	version := strings.TrimSpace(computer.Version)
	name, ok := displayDistroNames[distro]
	if !ok {
		if distro == "" || distro == "unknown" {
			return "this Linux system"
		}
		name = distro
	}
	if version != "" && !strings.EqualFold(version, "unknown") {
		return name + " " + version
	}
	return name
}
