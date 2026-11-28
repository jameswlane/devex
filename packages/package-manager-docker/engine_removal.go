package main

import (
	"context"
	"fmt"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// handleRemoveEngine removes the Docker Engine packages ensure-installed
// installs. Images, containers and volumes in /var/lib/docker and
// /var/lib/containerd stay; `devex uninstall docker --remove-docker-data`
// deletes them. Docker's repository and key stay too, as they do after
// removing any other app from its vendor's repository.
func (d *DockerInstaller) handleRemoveEngine(ctx context.Context, _ []string) error {
	family, err := d.dockerDistroFamily()
	if err != nil {
		return err
	}
	var name string
	var args []string
	switch family {
	case "apt":
		name, args = "apt-get", append([]string{"remove", "-y"}, dockerEnginePackages...)
	case "dnf":
		name, args = "dnf", append([]string{"remove", "-y"}, dockerEnginePackages...)
	case "pacman":
		name, args = "pacman", append([]string{"-R", "--noconfirm"}, dockerArchPackages...)
	default:
		name, args = "zypper", append([]string{"--non-interactive", "remove"}, dockerSUSEPackages...)
	}
	d.logger.Printf("Removing Docker Engine packages...\n")
	if err := sdk.ExecCommandWithContext(ctx, true, name, args...); err != nil {
		return fmt.Errorf("failed to remove Docker Engine packages: %w", err)
	}
	d.logger.Success("Docker Engine removed; its data in /var/lib/docker and /var/lib/containerd was kept")
	return nil
}
