package main

import (
	"context"
	"fmt"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// handleRemoveEngine removes the Docker Engine packages ensure-installed
// installs. Images, containers and volumes in /var/lib/docker and
// /var/lib/containerd stay; `devex uninstall docker --remove-docker-data`
// deletes them. Docker's repository and key stay too, as they do after
// removing any other app from its vendor's repository.
//
// It removes only the packages that are installed. When the engine package
// is missing but a Docker daemon is still on the host (such as the
// distribution's docker.io, alone or next to DevEx's add-on packages), it
// fails: the removal would otherwise read as success, and
// --remove-docker-data would then delete that engine's data.
func (d *DockerInstaller) handleRemoveEngine(ctx context.Context, _ []string) error {
	family, err := d.dockerDistroFamily()
	if err != nil {
		return err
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
	// The first package is the engine itself. Without it, a dockerd on PATH
	// belongs to another engine, even when DevEx's add-ons (such as
	// docker-compose-plugin) are installed next to it. A docker CLI alone is
	// not checked: it may be a leftover docker-ce-cli, and it owns no data.
	if (len(installed) == 0 || installed[0] != packages[0]) && sdk.CommandExists("dockerd") {
		return fmt.Errorf("dockerd is installed, but %s, the Docker Engine package DevEx installs, is not; "+
			"it may come from your distribution's own package (such as docker.io or moby-engine) or a manual install. "+
			"Remove it with the tool that installed it, then delete /var/lib/docker and /var/lib/containerd yourself if you no longer need them",
			packages[0])
	}
	if len(installed) == 0 {
		d.logger.Success("Docker Engine is not installed; nothing to remove")
		return nil
	}

	d.logger.Printf("Removing Docker Engine packages...\n")
	if err := sdk.ExecCommandWithContext(ctx, true, name, append(args, installed...)...); err != nil {
		return fmt.Errorf("failed to remove Docker Engine packages: %w", err)
	}
	d.logger.Success("Docker packages removed; Docker data in /var/lib/docker and /var/lib/containerd was kept")
	return nil
}

// packageInstalled reports whether the system package manager has pkg
// installed. Each query runs without elevation and only reads the package
// database.
func packageInstalled(ctx context.Context, family, pkg string) bool {
	switch family {
	case "apt":
		// A removed package whose config files remain reports "config-files".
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
