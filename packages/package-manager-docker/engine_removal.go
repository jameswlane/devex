package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// handleRemoveEngine removes Docker Engine packages. Repository sources and
// keyrings on Debian/Ubuntu are managed by package-manager-apt, not this
// plugin. Images, containers and volumes in /var/lib/docker and
// /var/lib/containerd stay; `devex uninstall --app Docker --remove-docker-data`
// deletes them.
func (d *DockerInstaller) handleRemoveEngine(ctx context.Context, cc *sdk.CommandContext, items []DockerItem, _ DockerSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) > 0 {
		return nil, fmt.Errorf("remove-engine takes no arguments")
	}
	family, err := d.dockerDistroFamily()
	if err != nil {
		return nil, err
	}
	var name string
	var args, packages []string
	switch family {
	case "apt":
		name, args, packages = "apt-get", []string{"remove", "-y"}, dockerEnginePackages
	case "dnf":
		name, args, packages = "dnf", []string{"remove", "-y"}, dockerEnginePackages
	case "pacman":
		name, args, packages = "pacman", []string{"-R", "--noconfirm"}, dockerArchPackages
	default:
		name, args, packages = "zypper", []string{"--non-interactive", "remove"}, dockerSUSEPackages
	}

	var installed []string
	for _, pkg := range packages {
		present, err := packageInstalled(ctx, family, pkg)
		if err != nil {
			return nil, err
		}
		if present {
			installed = append(installed, pkg)
		}
	}
	if (len(installed) == 0 || installed[0] != packages[0]) && d.commandExistsInSystemDirs("dockerd") {
		return nil, fmt.Errorf("dockerd is installed, but %s, the Docker Engine package DevEx installs, is not; "+
			"it may come from your distribution's own package (such as docker.io or moby-engine) or a manual install. "+
			"Remove it with the tool that installed it, then delete /var/lib/docker and /var/lib/containerd yourself if you no longer need them",
			packages[0])
	}
	if len(installed) == 0 {
		d.logger.Success("Docker Engine is not installed; nothing to remove")
		return []sdk.Result{{Item: "docker-engine", Status: sdk.StatusNotInstalled}}, nil
	}

	if cc != nil && cc.Options.DryRun {
		return []sdk.Result{{Item: "docker-engine", Status: sdk.StatusPlanned}}, nil
	}

	d.logger.Printf("Removing Docker Engine packages...\n")
	if err := sdk.ExecCommandWithContext(ctx, true, name, slices.Concat(args, installed)...); err != nil {
		return nil, fmt.Errorf("failed to remove Docker Engine packages: %w", err)
	}
	d.logger.Success("Docker packages removed; Docker data in /var/lib/docker and /var/lib/containerd was kept")
	return []sdk.Result{{
		Item:   "docker-engine",
		Status: sdk.StatusRemoved,
		Changes: []sdk.Change{{
			Kind:   "package",
			Action: "removed",
			Name:   strings.Join(installed, " "),
		}},
	}}, nil
}

// dpkgPackageStatus returns dpkg's Status-Status field for pkg, or "" when dpkg
// has no record of the package (exit code 1).
func dpkgPackageStatus(ctx context.Context, pkg string) (string, error) {
	status, err := sdk.ExecCommandOutputWithContext(ctx, "dpkg-query", "-W", "-f=${db:Status-Status}", pkg)
	if err == nil {
		return strings.TrimSpace(status), nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		return "", nil
	}
	return "", packageQueryError("dpkg-query", pkg, err)
}

// dpkgStatusPresent reports whether a dpkg Status-Status value represents a
// package that still has files or state to remove (everything except absent,
// not-installed, and residual config-files).
func dpkgStatusPresent(status string) bool {
	switch status {
	case "", "not-installed", "config-files":
		return false
	default:
		return true
	}
}

// dpkgStatusBroken reports whether a dpkg Status-Status value indicates a
// partially installed or interrupted package state.
func dpkgStatusBroken(status string) bool {
	switch status {
	case "", "installed", "not-installed", "config-files":
		return false
	default:
		return true
	}
}

// packageInstalled reports whether the system package manager has pkg
// installed. Each query runs without elevation and only reads the package
// database. rpm exits 1 both when a package is absent and when the RPM
// database cannot be opened, so rpm distinguishes absence by empty stderr.
func packageInstalled(ctx context.Context, family, pkg string) (bool, error) {
	switch family {
	case "apt":
		status, err := dpkgPackageStatus(ctx, pkg)
		if err != nil {
			return false, err
		}
		return dpkgStatusPresent(status), nil
	case "pacman":
		cmd := sdk.NewCommandContext(ctx, "pacman", "-Q", pkg)
		cmd.Env = append(os.Environ(), "LC_ALL=C")
		_, err := cmd.Output()
		if err == nil {
			return true, nil
		}
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 && pacmanReportsOnlyAbsence(string(exitErr.Stderr), pkg) {
			return false, nil
		}
		return false, packageQueryError("pacman", pkg, err)
	default:
		_, err := sdk.ExecCommandOutputWithContext(ctx, "rpm", "-q", "--quiet", pkg)
		if err == nil {
			return true, nil
		}
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 && len(exitErr.Stderr) == 0 {
			return false, nil
		}
		return false, packageQueryError("rpm", pkg, err)
	}
}

// pacmanReportsOnlyAbsence reports whether the only error in pacman's stderr
// is that pkg was not found. pacman skips a damaged database entry with an
// error of its own and then reports that package as not found; warnings are
// harmless.
func pacmanReportsOnlyAbsence(stderr, pkg string) bool {
	notFound := fmt.Sprintf("error: package '%s' was not found", pkg)
	absent := false
	for _, line := range strings.Split(stderr, "\n") {
		if !strings.HasPrefix(line, "error:") {
			continue
		}
		if line != notFound {
			return false
		}
		absent = true
	}
	return absent
}

func packageQueryError(tool, pkg string, err error) error {
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		if stderr := strings.TrimSpace(string(exitErr.Stderr)); stderr != "" {
			return fmt.Errorf("could not check whether %s is installed: %s: %s: %w", pkg, tool, stderr, err)
		}
	}
	return fmt.Errorf("could not check whether %s is installed: %s: %w", pkg, tool, err)
}
