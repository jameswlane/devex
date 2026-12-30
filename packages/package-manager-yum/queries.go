package main

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// installedFrom finds the ID of the repository each installed package came from.
// DNF 5 writes "From repository", older versions "From repo". An ID in angle
// brackets is "<unknown>", for a package that rpm installed.
var installedFrom = regexp.MustCompile(`(?m)^From repo(?:sitory)?\s*:\s*([^\s<]\S*)`)

// officialRepository matches the repository IDs of Fedora, CentOS, RHEL, its
// rebuilds, Oracle Linux and Amazon Linux. Packages of an OS image name the
// installer or an image build instead.
var officialRepository = regexp.MustCompile(`^(?:` +
	`(?:fedora|updates|rawhide)(?:-modular|-testing|-archive|-cisco-openh264)*` +
	`|(?:c?[0-9][0-9.]*-)?(?:base|os|updates|extras|centosplus|fasttrack|cr)|baseos|appstream|extras-common` +
	`|crb|powertools|plus|devel|security|ha|highavailability|resilientstorage|nfv|rt|sap|saphana` +
	`|(?:rhel|centos|ubi|rhui|codeready-builder|amzn|amazonlinux|ol[0-9]+)(?:[-_].*|[0-9].*)?` +
	`|anaconda|[0-9a-f]{32}` +
	`)(?:-debuginfo|-debug|-source)?$`)

func repositoryStatus(ctx context.Context, packageName string) ([]string, error) {
	var issues []string

	cmd := sdk.NewCommandContext(ctx, "yum", "info", packageName)
	output, err := cmd.Output()
	if err != nil {
		issues = append(issues, fmt.Sprintf("Failed to check %s repository status for %s", "YUM", packageName))
		return issues, nil
	}

	for _, match := range installedFrom.FindAllStringSubmatch(string(output), -1) {
		switch id := strings.ToLower(match[1]); {
		case strings.Contains(id, "epel"):
			return append(issues, fmt.Sprintf("Package %s installed from EPEL (third-party repository)", packageName)), nil
		case !officialRepository.MatchString(id):
			return append(issues, fmt.Sprintf("Package %s may be from non-official repository", packageName)), nil
		}
	}

	return issues, nil
}
