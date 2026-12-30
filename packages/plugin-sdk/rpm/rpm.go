// Package rpm holds what the DNF and YUM plugins share.
package rpm

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

var (
	file = regexp.MustCompile(`^[^-].*(?:://|\.rpm$)`)
	// fileName matches a file that is named after its package:
	// name-version-release.arch.rpm.
	fileName = regexp.MustCompile(`(?:^|/)([^-/?#][^/?#]*-[^-/?#]+-[^-/?#]+\.\w+)\.rpm(?:[?#].*)?$`)

	// installedFrom finds the ID of the repository each installed package came
	// from. DNF 5 writes "From repository", older versions "From repo". An ID in
	// angle brackets is "<unknown>", for a package that rpm installed.
	installedFrom = regexp.MustCompile(`(?m)^From repo(?:sitory)?\s*:\s*([^\s<]\S*)`)

	// officialRepository matches the repository IDs of Fedora, CentOS, RHEL, its
	// rebuilds, Oracle Linux and Amazon Linux. Packages of an OS image name the
	// installer or an image build instead.
	officialRepository = regexp.MustCompile(`^(?:` +
		`(?:fedora|updates|rawhide)(?:-modular|-testing|-archive|-cisco-openh264)*` +
		`|(?:c?[0-9][0-9.]*-)?(?:base|os|updates|extras|centosplus|fasttrack|cr)|baseos|appstream|extras-common` +
		`|crb|powertools|plus|devel|security|ha|highavailability|resilientstorage|nfv|rt|sap|saphana` +
		`|(?:rhel|centos|ubi|rhui|codeready-builder|amzn|amazonlinux|ol[0-9]+)(?:[-_].*|[0-9].*)?` +
		`|anaconda|[0-9a-f]{32}` +
		`)(?:-debuginfo|-debug|-source)?$`)
)

// IsFile reports whether a package request is the path or URL of an RPM file.
func IsFile(request string) bool { return file.MatchString(request) }

// PackageOf returns the package in an RPM file that is named after it, such as
// git-2.47.3-1.el9.x86_64, and any other request unchanged.
func PackageOf(request string) string {
	if decoded, err := url.PathUnescape(request); err == nil {
		if m := fileName.FindStringSubmatch(decoded); m != nil {
			return m[1]
		}
	}
	return request
}

// RepositoryIssues reads the output of "dnf info" or "yum info" and says when
// the installed package came from a repository that isn't the distribution's.
func RepositoryIssues(name, info string) []string {
	for _, match := range installedFrom.FindAllStringSubmatch(info, -1) {
		switch id := strings.ToLower(match[1]); {
		case strings.Contains(id, "epel"):
			return []string{fmt.Sprintf("Package %s installed from EPEL (third-party repository)", name)}
		case !officialRepository.MatchString(id):
			return []string{fmt.Sprintf("Package %s may be from non-official repository", name)}
		}
	}
	return nil
}
