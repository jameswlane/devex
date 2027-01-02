package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/rpm"
)

func (p *RpmPlugin) checkSingleInstalled(ctx context.Context, pkg string) (bool, error) {
	// rpm prints "package X is not installed" as a translated notice on
	// stdout, so pin the C locale and inspect stdout to recognise it. A
	// failed database open prints the same notice, plus "error:" on stderr.
	var stdout, stderr bytes.Buffer
	err := p.runWithIO(ctx, sdk.CommandIsInstalled, io.MultiWriter(os.Stdout, &stdout), io.MultiWriter(os.Stderr, &stderr), []string{"LC_ALL=C"}, "--query", pkg)
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if err != nil {
		if rpmPackageAbsent(pkg, err, stdout.String(), stderr.String()) {
			return false, nil
		}
		return false, fmt.Errorf("failed to check installation status of %s: %w", pkg, err)
	}
	return true, nil
}

func (p *RpmPlugin) handleIsInstalled(ctx context.Context, _ *sdk.CommandContext, items []RpmItem, _ RpmSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if _, err := collectRPMItems(items); err != nil {
		return nil, err
	}
	if !p.IsAvailable() {
		return nil, fmt.Errorf("rpm is not available on this system; this plugin requires an RPM-based distribution")
	}

	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		allInstalled, err := p.allInstalled(ctx, item, nil)
		if err != nil {
			return results, err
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

// Query by the configured package names even after the original file disappears.
// Without names, ensure-installed reads the private copies as their owner.
func (p *RpmPlugin) allInstalled(ctx context.Context, item RpmItem, staged []string) (bool, error) {
	packages, resolve := staged, verifiedName
	if staged == nil {
		packages = item.queryPackages()
		resolve = p.packageName
	}
	for _, pkg := range packages {
		if strings.TrimSpace(pkg) == "" || strings.HasPrefix(pkg, "-") {
			return false, fmt.Errorf("invalid package name: %q", sdk.ShownOperand(pkg))
		}
		name, err := resolve(ctx, pkg)
		if err != nil {
			return false, err
		}
		installed, err := p.checkSingleInstalled(ctx, name)
		if err != nil || !installed {
			return false, err
		}
	}
	return true, nil
}

func verifiedName(ctx context.Context, file string) (string, error) {
	output, _, err := sdk.RunQuery(ctx, "rpm", nameQuery(file)...)
	if err != nil {
		return "", err
	}
	return parseName(file, output)
}

func rpmPackageAbsent(pkg string, err error, stdout, stderr string) bool {
	var exitErr *exec.ExitError
	return errors.As(err, &exitErr) && exitErr.ExitCode() == 1 && strings.Contains(stdout, "package "+pkg+" is not installed") && !strings.Contains(stderr, "error:")
}

// Query and removal use the NAME tag, never the path or a guessed filename.
func (p *RpmPlugin) packageName(ctx context.Context, pkg string) (string, error) {
	if !rpm.IsFile(pkg) {
		return pkg, nil
	}
	if err := rpm.ValidateLocal(pkg); err != nil {
		return "", fmt.Errorf("%w; set uninstall_command to the package name", err)
	}
	var out bytes.Buffer
	if err := p.runWithIO(ctx, sdk.CommandIsInstalled, &out, io.Discard, []string{"LC_ALL=C"}, nameQuery(pkg)...); err != nil {
		return "", fmt.Errorf("cannot read the RPM package name from %s: %w; set uninstall_command to the package name", pkg, err)
	}
	return parseName(pkg, out.String())
}

func nameQuery(file string) []string {
	return []string{"--query", "--package", "--nomanifest", "--noglob", "--queryformat", "%{NAME}", file}
}

func parseName(pkg, output string) (string, error) {
	name := strings.TrimSpace(output)
	if name == "" || strings.HasPrefix(name, "-") || strings.ContainsAny(name, " \t\r\n") {
		return "", fmt.Errorf("invalid RPM NAME tag for %s", pkg)
	}
	return name, nil
}
