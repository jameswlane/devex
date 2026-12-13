package main

import (
	"context"
	"fmt"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// handleRemoveEngine removes Docker Engine packages. Repository sources and
// keyrings on Debian/Ubuntu are managed by package-manager-apt, not this
// plugin. Images, containers and volumes in /var/lib/docker and
// /var/lib/containerd stay; `devex uninstall --app Docker --remove-docker-data`
// deletes them.
func (d *DockerInstaller) handleRemoveEngine(ctx context.Context, cc *sdk.CommandContext, _ []DockerItem, _ DockerSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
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
		if packageInstalled(ctx, family, pkg) {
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
	if err := sdk.ExecCommandWithContext(ctx, true, name, append(args, installed...)...); err != nil {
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

// packageInstalled reports whether the system package manager has pkg
// installed. Each query runs without elevation and only reads the package
// database.
func packageInstalled(ctx context.Context, family, pkg string) bool {
	switch family {
	case "apt":
		status, err := sdk.ExecCommandOutputWithContext(ctx, "dpkg-query", "-W", "-f=${db:Status-Status}", pkg)
		return err == nil && strings.TrimSpace(status) == "installed"
	case "pacman":
		_, err := sdk.ExecCommandOutputWithContext(ctx, "pacman", "-Q", pkg)
		return err == nil
	default:
		_, err := sdk.ExecCommandOutputWithContext(ctx, "rpm", "-q", "--quiet", pkg)
		return err == nil
	}
}
