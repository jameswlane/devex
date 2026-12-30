package main

import (
	"cmp"
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var (
	// versionRelation matches a package name with a version relation, such as
	// "git >= 2.40" or "git>=1:2.40-1.el9".
	versionRelation = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9+_.:-]*?)\s*(<=|>=|==|=|<|>)\s*((?:[0-9]+:)?[A-Za-z0-9._+~^]+(?:-[A-Za-z0-9._+~^]+)?)$`)
	installedEVR    = regexp.MustCompile(`^[0-9]+:[A-Za-z0-9._+~^]+-[A-Za-z0-9._+~^]+$`)
	// rpmFile matches the path or URL of an RPM file, and rpmFileName one that
	// is named after its package: name-version-release.arch.rpm.
	rpmFile     = regexp.MustCompile(`^[^-].*(?:://|\.rpm$)`)
	rpmFileName = regexp.MustCompile(`(?:^|/)([^-/?#][^/?#]*-[^-/?#]+-[^-/?#]+\.\w+)\.rpm(?:[?#].*)?$`)
)

// nativeSpec writes a version relation the way DNF and YUM read it: as one
// argument with spaces around the operator, and "=" instead of "==", which
// DNF 5 no longer matches.
func nativeSpec(pkg string) string {
	m := versionRelation.FindStringSubmatch(pkg)
	if m == nil {
		return pkg
	}
	if m[2] == "==" {
		m[2] = "="
	}
	return m[1] + " " + m[2] + " " + m[3]
}

// bareName drops the version relation from a package request.
func bareName(pkg string) string {
	if m := versionRelation.FindStringSubmatch(pkg); m != nil {
		return m[1]
	}
	return pkg
}

// byName runs query for the requested package without its version relation.
func byName(query func(context.Context, string) ([]string, error)) func(context.Context, string) ([]string, error) {
	return func(ctx context.Context, pkg string) ([]string, error) {
		return query(ctx, bareName(pkg))
	}
}

// packageOf returns the package in an RPM file that is named after it, and any
// other request unchanged.
func packageOf(pkg string) string {
	if decoded, err := url.PathUnescape(pkg); err == nil {
		if m := rpmFileName.FindStringSubmatch(decoded); m != nil {
			return m[1]
		}
	}
	return pkg
}

func validPackage(pkg string) bool {
	return rpmPackageName.MatchString(pkg) || versionRelation.MatchString(pkg) || rpmFile.MatchString(pkg)
}

// anySatisfies reports whether one of the installed epoch:version-release
// values meets the relation.
func anySatisfies(ctx context.Context, installed []string, operator, version string) (bool, error) {
	for _, evr := range installed {
		order, err := compareEVR(ctx, evr, version)
		if err != nil {
			return false, err
		}
		if (order < 0 && strings.HasPrefix(operator, "<")) ||
			(order > 0 && strings.HasPrefix(operator, ">")) ||
			(order == 0 && strings.HasSuffix(operator, "=")) {
			return true, nil
		}
	}
	return false, nil
}

// compareEVR orders an installed epoch:version-release against a requested
// [epoch:]version[-release] as DNF and YUM do: a missing epoch is 0, and a
// missing release matches any. RPM itself compares the version strings.
func compareEVR(ctx context.Context, installed, wanted string) (int, error) {
	if !installedEVR.MatchString(installed) {
		return 0, fmt.Errorf("unexpected RPM version %q", installed)
	}
	epoch, version, release := splitEVR(installed)
	wantEpoch, wantVersion, wantRelease := splitEVR(wanted)
	if order := cmp.Or(cmp.Compare(len(epoch), len(wantEpoch)), strings.Compare(epoch, wantEpoch)); order != 0 {
		return order, nil
	}
	if wantRelease == "" {
		wantRelease = release
	}
	script := fmt.Sprintf(`%%{lua:print(rpm.vercmp("%s","%s").." "..rpm.vercmp("%s","%s"))}`, version, wantVersion, release, wantRelease)
	output, err := sdk.ExecCommandOutputWithContext(ctx, "rpm", "--eval", script)
	if err != nil {
		return 0, fmt.Errorf("compare RPM versions %s and %s: %w", installed, wanted, err)
	}
	var versionOrder, releaseOrder int
	if _, err := fmt.Sscan(output, &versionOrder, &releaseOrder); err != nil {
		return 0, fmt.Errorf("compare RPM versions %s and %s: unexpected output %q", installed, wanted, output)
	}
	return cmp.Or(versionOrder, releaseOrder), nil
}

// splitEVR returns the epoch without leading zeros, so "0" and none are equal.
func splitEVR(evr string) (epoch, version, release string) {
	epoch, version, found := strings.Cut(evr, ":")
	if !found {
		epoch, version = "", evr
	}
	version, release, _ = strings.Cut(version, "-")
	return strings.TrimLeft(epoch, "0"), version, release
}
