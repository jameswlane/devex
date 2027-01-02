package main

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path"
	"regexp"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/rpm"
)

var rpmPackageName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9+_.:-]*$`)

// queryFailure wraps err from a native query, adding its captured stderr so
// the diagnostic is not lost.
func queryFailure(context string, err error) error {
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		if stderr := strings.TrimSpace(string(exitErr.Stderr)); stderr != "" {
			return fmt.Errorf("%s: %s: %w", context, stderr, err)
		}
	}
	return fmt.Errorf("%s: %w", context, err)
}

// absent reports whether err is RPM's plain "not installed" result: exit
// status 1 with nothing on stderr.
func absent(err error) bool {
	var exitErr *exec.ExitError
	return errors.As(err, &exitErr) && exitErr.ExitCode() == 1 && len(exitErr.Stderr) == 0
}

// rpmIsInstalled reports whether the package is installed. For a URL that does
// not name its package it answers no: rpm would download the file to find out.
func rpmIsInstalled(ctx context.Context, pkg string) (bool, error) {
	if pkg = rpm.PackageOf(pkg); strings.Contains(pkg, "://") {
		return false, nil
	}
	args := []string{"-q", "--", pkg}
	relation := versionRelation.FindStringSubmatch(pkg)
	if relation != nil {
		args = []string{"-q", "--queryformat", `%{EPOCHNUM}:%{VERSION}-%{RELEASE}\n`, "--", relation[1]}
	}
	output, err := sdk.ExecCommandOutputWithContext(ctx, "rpm", args...)
	if err == nil {
		if relation == nil {
			return true, nil
		}
		return anySatisfies(ctx, strings.Fields(output), relation[2], relation[3])
	}
	if absent(err) {
		return false, nil
	}
	return false, queryFailure(fmt.Sprintf("RPM query failed for %q", pkg), err)
}

func (p *YumPlugin) handleIsInstalled(ctx context.Context, _ *sdk.CommandContext, items []YumItem, _ YumSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	packages, err := collectPackages(items)
	if err != nil {
		return nil, err
	}
	for _, pkg := range packages {
		if !validPackage(pkg) {
			return nil, fmt.Errorf("invalid RPM package name %q", sdk.ShownOperand(pkg))
		}
	}
	if _, err := p.backend(); err != nil {
		return nil, err
	}

	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		allInstalled := true
		for _, pkg := range item.effectivePackages() {
			installed, err := rpmIsInstalled(ctx, pkg)
			if err != nil {
				return results, err
			}
			if !installed {
				allInstalled = false
			}
		}
		status := sdk.StatusInstalled
		if !allInstalled {
			status = sdk.StatusNotInstalled
		}
		results = append(results, sdk.Result{
			Item:   item.itemID(),
			Status: status,
		})
	}
	return results, nil
}

// requireInstalledMatch checks the local RPM database for spec the way
// "yum remove" resolves it: a name glob such as "git*" against installed
// packages, otherwise the exact name, then a provided capability.
func requireInstalledMatch(ctx context.Context, spec string) error {
	if strings.HasPrefix(spec, "-") {
		return fmt.Errorf("cannot remove package %q: package specifications must not start with '-'", sdk.ShownOperand(spec))
	}
	if versionRelation.MatchString(spec) {
		installed, err := rpmIsInstalled(ctx, spec)
		if err != nil {
			return fmt.Errorf("cannot remove package %q: %w", spec, err)
		}
		if installed {
			return nil
		}
		return fmt.Errorf("cannot remove package %q: no installed package matches", spec)
	}
	// rpm would read the file and find its package, but yum remove does not: it
	// removes nothing and still exits 0.
	if spec = rpm.PackageOf(spec); rpm.IsFile(spec) {
		return fmt.Errorf("cannot remove package %q: use the name of the package in this file", sdk.ShownOperand(spec))
	}
	failure := fmt.Sprintf("cannot remove package %q: RPM query failed", spec)
	if strings.ContainsAny(spec, "*?[") {
		// Match globs here: RPM 4.11's "rpm -qa <pattern>" treats "?" as a
		// regular-expression operator, unlike YUM.
		output, err := sdk.ExecCommandOutputWithContext(ctx, "rpm", "-qa", "--queryformat", "%{EPOCH} %{NAME} %{VERSION} %{RELEASE} %{ARCH}\\n")
		if err != nil {
			return queryFailure(failure, err)
		}
		pattern := fnmatchToPath(spec)
		if _, err := path.Match(pattern, ""); err != nil {
			return fmt.Errorf("cannot remove package %q: invalid glob: %w", spec, err)
		}
		for _, line := range strings.Split(output, "\n") {
			fields := strings.Fields(line)
			if len(fields) != 5 {
				continue
			}
			epoch, name, version, release, arch := fields[0], fields[1], fields[2], fields[3], fields[4]
			if epoch == "(none)" {
				epoch = "0"
			}
			nvr := name + "-" + version + "-" + release
			for _, candidate := range []string{
				name,
				name + "." + arch,
				name + "-" + version,
				nvr,
				nvr + "." + arch,
				epoch + ":" + nvr + "." + arch,
				name + "-" + epoch + ":" + version + "-" + release + "." + arch,
			} {
				if matched, _ := path.Match(pattern, candidate); matched {
					return nil
				}
			}
		}
		return fmt.Errorf("cannot remove package %q: no installed package matches", spec)
	}
	for _, selector := range [][]string{{"-q", "--", spec}, {"-q", "--whatprovides", "--", spec}} {
		_, err := sdk.ExecCommandOutputWithContext(ctx, "rpm", selector...)
		if err == nil {
			return nil
		}
		if !absent(err) {
			return queryFailure(failure, err)
		}
	}
	return fmt.Errorf("cannot remove package %q: no installed package matches", spec)
}

// fnmatchToPath rewrites the fnmatch negated class "[!...]" that YUM and DNF
// accept into the "[^...]" form path.Match understands.
func fnmatchToPath(spec string) string {
	var b strings.Builder
	inClass := false
	for i := 0; i < len(spec); i++ {
		c := spec[i]
		switch {
		case !inClass && c == '\\' && i+1 < len(spec):
			b.WriteByte(c)
			i++
			c = spec[i]
		case !inClass && c == '[':
			inClass = true
			b.WriteByte(c)
			if i+1 < len(spec) && spec[i+1] == '!' {
				b.WriteByte('^')
				i++
			}
			continue
		case inClass && c == ']':
			inClass = false
		}
		b.WriteByte(c)
	}
	return b.String()
}
