package platform

import "strings"

var ubuntuCodenameReleases = map[string]string{
	"trusty":    "14.04",
	"utopic":    "14.10",
	"vivid":     "15.04",
	"wily":      "15.10",
	"xenial":    "16.04",
	"yakkety":   "16.10",
	"zesty":     "17.04",
	"artful":    "17.10",
	"bionic":    "18.04",
	"cosmic":    "18.10",
	"disco":     "19.04",
	"eoan":      "19.10",
	"focal":     "20.04",
	"groovy":    "20.10",
	"hirsute":   "21.04",
	"impish":    "21.10",
	"jammy":     "22.04",
	"kinetic":   "22.10",
	"lunar":     "23.04",
	"mantic":    "23.10",
	"noble":     "24.04",
	"oracular":  "24.10",
	"plucky":    "25.04",
	"questing":  "25.10",
	"resolute":  "26.04",
	"stonking":  "26.10",
	"tenacious": "27.04",
}

var debianCodenameReleases = map[string]string{
	"buster":   "10",
	"bullseye": "11",
	"bookworm": "12",
	"trixie":   "13",
	"forky":    "14",
}

// ReleaseForCodename maps a Debian or Ubuntu release codename to its
// distribution ("debian" or "ubuntu") and version ("13", "24.04").
func ReleaseForCodename(codename string) (distribution, version string, ok bool) {
	key := strings.ToLower(strings.TrimSpace(codename))
	if v, found := debianCodenameReleases[key]; found {
		return "debian", v, true
	}
	if v, found := ubuntuCodenameReleases[key]; found {
		return "ubuntu", v, true
	}
	return "", "", false
}

// IsKnownRelease reports whether version is a known release number for
// distribution ("debian" major version such as "13", or "ubuntu" YY.MM such as
// "24.04").
func IsKnownRelease(distribution, version string) bool {
	var releases map[string]string
	switch strings.ToLower(strings.TrimSpace(distribution)) {
	case "debian":
		releases = debianCodenameReleases
	case "ubuntu":
		releases = ubuntuCodenameReleases
	default:
		return false
	}
	for _, v := range releases {
		if v == version {
			return true
		}
	}
	return false
}

func (pd *PlatformDetector) detectUbuntuRelease() string {
	if pd.runtime.GOOS() != "linux" {
		return ""
	}
	data, err := pd.fs.ReadFile("/etc/os-release")
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		if value, ok := strings.CutPrefix(strings.TrimSpace(line), "UBUNTU_CODENAME="); ok {
			return ubuntuCodenameReleases[unquoteOSReleaseValue(value)]
		}
	}
	return ""
}

// detectDebianRelease extracts the leading major version from
// /etc/debian_version ("13.8" -> "13") so it matches Debian's VERSION_ID.
// Non-numeric files such as "trixie/sid" and "kali-rolling" yield "".
func (pd *PlatformDetector) detectDebianRelease() string {
	if pd.runtime.GOOS() != "linux" {
		return ""
	}
	data, err := pd.fs.ReadFile("/etc/debian_version")
	if err != nil {
		return ""
	}
	s := strings.TrimSpace(string(data))
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i == 0 || (i < len(s) && s[i] != '.') {
		return ""
	}
	return s[:i]
}

// ParentVersion returns the release of ID_LIKE parent `parent` (lowercase)
// that the host is based on, or "" when unknown.
func (d DetectionResult) ParentVersion(parent string) string {
	distro := strings.ToLower(strings.TrimSpace(d.Distribution))
	if distro == "amzn" {
		return "" // Amazon Linux numbers its releases independently of its parents
	}
	switch parent {
	case "ubuntu":
		if d.UbuntuRelease != "" {
			return d.UbuntuRelease
		}
		if distro == "pop" || distro == "neon" {
			return d.Version
		}
		return ""
	case "debian":
		if d.DebianRelease != "" {
			return d.DebianRelease
		}
		// Raspbian uses Debian's numbers; Kali tracks Debian testing and its
		// year-based versions sort after every Debian release.
		if distro == "raspbian" || distro == "kali" {
			return d.Version
		}
		return ""
	case "fedora":
		// Enterprise Linux numbers its releases independently of Fedora.
		if distro == "rhel" || distro == "ol" {
			return ""
		}
		for _, like := range d.DistributionLike {
			if strings.EqualFold(strings.TrimSpace(like), "rhel") {
				return ""
			}
		}
		return d.Version
	default:
		return d.Version
	}
}
