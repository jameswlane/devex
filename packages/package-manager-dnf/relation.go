package main

import (
	"cmp"
	"context"
	"fmt"
	"regexp"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/rpm"
)

var (
	// versionRelation matches a package name with a version relation, such as
	// "git >= 2.40" or "git>=1:2.40-1.el9".
	versionRelation = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9+_.:-]*?)\s*(<=|>=|==|=|<|>)\s*((?:[0-9]+:)?[A-Za-z0-9._+~^]+(?:-[A-Za-z0-9._+~^]+)?)$`)
	installedEVR    = regexp.MustCompile(`^[0-9]+:[A-Za-z0-9._+~^]+-[A-Za-z0-9._+~^]+$`)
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

// bareName returns the package a request names, without a version relation or
// the rest of an RPM file's path.
func bareName(pkg string) string {
	if m := versionRelation.FindStringSubmatch(pkg); m != nil {
		return m[1]
	}
	return rpm.PackageOf(pkg)
}

// queryName returns the package name to ask about, without its version
// relation. RPM would download a web address, so those are refused.
func queryName(pkg string) (string, error) {
	name := bareName(pkg)
	if strings.Contains(name, "://") {
		return "", fmt.Errorf("cannot query %q: use the package name", sdk.ShownURL(name))
	}
	return name, nil
}

// byName runs query for the requested package without its version relation.
func byName(query func(context.Context, string) ([]string, error)) func(context.Context, string) ([]string, error) {
	return func(ctx context.Context, pkg string) ([]string, error) {
		name, err := queryName(pkg)
		if err != nil {
			return nil, err
		}
		return query(ctx, name)
	}
}

func validPackage(pkg string) bool {
	return rpmPackageName.MatchString(pkg) || versionRelation.MatchString(pkg) || rpm.IsFile(pkg)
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
