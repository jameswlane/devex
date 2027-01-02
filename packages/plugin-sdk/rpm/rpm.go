// Package rpm holds what the plugins for RPM-based systems share.
package rpm

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var (
	file = regexp.MustCompile(`(?i)^[^-].*(?:://|\.rpm$)`)
	// fileName matches a file that is named after its package:
	// name-version-release.arch.rpm.
	fileName = regexp.MustCompile(`(?:^|/)([^-/?#][^/?#]*-[^-/?#]+-[^-/?#]+\.\w+)\.rpm(?:[?#].*)?$`)

	// installedFrom finds the ID of the repository each installed package came
	// from. DNF 5 writes "From repository", older versions "From repo". An ID in
	// angle brackets is "<unknown>", for a package that rpm installed.
	installedFrom = regexp.MustCompile(`(?m)^From repo(?:sitory)?\s*:\s*([^\s<]\S*)`)

	// onlyNoMatch matches the messages of "info" when it read every repository
	// and the package is in none of them. DNF 5 says so after its progress.
	onlyNoMatch = regexp.MustCompile(`^(?:Updating and loading repositories:\s+Repositories loaded\.\s+)?` +
		`(?:Error: No matching Packages to list|No matches found\.)\s*$`)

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
	source := request
	if strings.Contains(request, "://") {
		source = sdk.ShownURL(request)
	}
	if decoded, err := url.PathUnescape(source); err == nil {
		if m := fileName.FindStringSubmatch(decoded); m != nil {
			return m[1]
		}
	}
	return request
}

// RepositoryIssues reads the output of "dnf info" or "yum info" and says when
// an installed package came from neither the distribution nor the repository
// the application names.
func RepositoryIssues(name, info string, declared ...string) []string {
	for _, match := range installedFrom.FindAllStringSubmatch(info, -1) {
		if slices.Contains(declared, match[1]) {
			continue
		}
		switch id := strings.ToLower(match[1]); {
		case strings.Contains(id, "epel"):
			return []string{fmt.Sprintf("Package %s installed from EPEL (third-party repository)", name)}
		case !officialRepository.MatchString(id):
			return []string{fmt.Sprintf("Package %s may be from non-official repository", name)}
		}
	}
	return nil
}

// RepositoryStatus runs "dnf info" or "yum info", given as command, and says
// when an installed package came from an unexpected repository.
func RepositoryStatus(ctx context.Context, name, command string, args []string, declared string) ([]string, error) {
	info, stderr, err := sdk.RunQuery(ctx, command, append(args, "info", name)...)
	if sdk.ExitStatus(err) == 1 && onlyNoMatch.MatchString(strings.TrimSpace(stderr)) {
		return []string{fmt.Sprintf("Package %s is not installed and not in an enabled repository", name)}, nil
	}
	if err != nil {
		return nil, err
	}
	return RepositoryIssues(name, info, declared), nil
}

// PackageInfo returns what RPM records about an installed package.
func PackageInfo(ctx context.Context, name string) ([]string, error) {
	info, _, err := sdk.RunQuery(ctx, "rpm", "-qi", name)
	if err != nil {
		return nil, err
	}
	return []string{info}, nil
}

// Dependents returns the installed packages that require name, according to
// RPM. It is for when the package manager could not say, which cause explains.
func Dependents(ctx context.Context, name string, cause error) ([]string, error) {
	output, _, err := sdk.RunQuery(ctx, "rpm", "-q", "--whatrequires", name, "--qf", `%{NAME}\n`)
	none := strings.Contains(output, "no package requires")
	if err != nil && !none {
		return nil, errors.Join(cause, err)
	}
	if none {
		return nil, nil
	}
	return UniqueLines(output), nil
}

// UniqueLines returns each line of output once, without blank ones.
func UniqueLines(output string) []string {
	var lines []string
	seen := make(map[string]bool)
	for line := range strings.Lines(output) {
		if line = strings.TrimSpace(line); line != "" && !seen[line] {
			seen[line] = true
			lines = append(lines, line)
		}
	}
	return lines
}
