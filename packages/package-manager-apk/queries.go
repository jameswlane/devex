package main

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// Queries only read the package database, so they run as the current user. A
// user-scope operation would refuse root, the only account in most Alpine
// containers.
func apkQuery(ctx context.Context, args ...string) (string, error) {
	out, err := sdk.ExecCommandOutputWithContext(ctx, "apk", args...)
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	return strings.TrimSpace(out), err
}

func apkInstalledInfo(ctx context.Context, args ...string) (string, bool, error) {
	out, err := apkQuery(ctx, append([]string{"info", "-e"}, args...)...)
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		return "", false, nil
	}
	return out, err == nil, err
}

type apkVersion struct {
	name    string
	version string
}

// A virtual name such as cmd:sh resolves to a real package. Only the final
// version and revision belong to the suffix, even in names like gtk+3.0.
// A group made by "apk add --virtual" has a timestamp and no revision.
var apkVersionLine = regexp.MustCompile(`^([^[:space:]-][^[:space:]]*?)-([0-9][^[:space:]-]*(?:-r[0-9]+)?)$`)

func installedAPKVersion(ctx context.Context, pkg string) (apkVersion, error) {
	out, installed, err := apkInstalledInfo(ctx, "-v", pkg)
	if err != nil {
		return apkVersion{}, fmt.Errorf("failed to query installed version of %s: %w", pkg, err)
	}
	if !installed {
		return apkVersion{}, nil
	}
	match := apkVersionLine.FindStringSubmatch(out)
	if match == nil {
		return apkVersion{}, fmt.Errorf("unexpected apk info output for %s: %q", pkg, out)
	}
	return apkVersion{name: match[1], version: match[2]}, nil
}

func availableAPKVersion(ctx context.Context, installed apkVersion) (string, error) {
	out, err := apkQuery(ctx, "version", "-l", "<", installed.name)
	if err != nil {
		return "", fmt.Errorf("failed to check available version of %s: %w", installed.name, err)
	}
	// The '<' filter leaves just the header when the package is current.
	fields := strings.Fields(out)
	if len(fields) >= 2 && fields[0] == "Installed:" && fields[1] == "Available:" {
		if len(fields) == 2 {
			return "", nil
		}
		// A sixth field is the tag of a tagged repository, such as @edge.
		if (len(fields) == 5 || len(fields) == 6) && fields[2] == installed.name+"-"+installed.version && fields[3] == "<" {
			return fields[4], nil
		}
	}
	return "", fmt.Errorf("unexpected apk version output for %s: %q", installed.name, out)
}

func getApkDependents(ctx context.Context, packageName string) ([]string, error) {
	cmd := sdk.NewCommandContext(ctx, "apk", "info", "--rdepends", packageName)
	output, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("failed to get APK dependents: %w", err)
	}

	var dependents []string
	lines := strings.Split(string(output), "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasSuffix(line, " is required by:") {
			dependents = append(dependents, line)
		}
	}

	return dependents, nil
}
