package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// handleEnsureInstalled installs Flatpak system-wide if no items are given,
// or ensures requested Flatpak applications are installed.
func (f *FlatpakInstaller) handleEnsureInstalled(ctx context.Context, cc *sdk.CommandContext, items []FlatpakItem, settings FlatpakSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) > 0 {
		return f.handleInstall(ctx, cc, items, settings)
	}

	f.logger.Printf("Checking if Flatpak is installed...\n")

	installed, err := f.isFlatpakInstalled(ctx)
	if err != nil {
		return nil, err
	}
	if installed {
		f.logger.Success("Flatpak is already installed")
		return []sdk.Result{{Item: "flatpak", Status: sdk.StatusAlreadyInstalled}}, nil
	}

	if cc != nil && cc.Options.DryRun {
		return []sdk.Result{{Item: "flatpak", Status: sdk.StatusPlanned}}, nil
	}

	f.logger.Printf("Installing Flatpak system-wide...\n")

	if err := f.installFlatpakForSystem(ctx, cc != nil && cc.Options.Offline); err != nil {
		return nil, fmt.Errorf("failed to install Flatpak: %w", err)
	}

	if !sdk.CommandExists("flatpak") {
		return nil, fmt.Errorf("flatpak installation verification failed")
	}

	f.logger.Success("Flatpak installed successfully")
	return []sdk.Result{{
		Item:   "flatpak",
		Status: sdk.StatusInstalled,
		Changes: []sdk.Change{{
			Kind:   "package",
			Action: "installed",
			Name:   "flatpak",
		}},
	}}, nil
}

// installFlatpakForSystem installs Flatpak based on the detected system
func (f *FlatpakInstaller) installFlatpakForSystem(ctx context.Context, offline bool) error {
	switch {
	// Try apt-get first (Debian/Ubuntu)
	case sdk.CommandExists("apt-get"):
		f.logger.Printf("Installing Flatpak using apt-get...\n")
		if err := f.installFlatpakDebian(ctx, offline); err != nil {
			return err
		}
	case sdk.CommandExists("dnf"):
		// Try dnf (Fedora/RHEL)
		f.logger.Printf("Installing Flatpak using dnf...\n")
		if err := f.installFlatpakFedora(ctx); err != nil {
			return err
		}
	case sdk.CommandExists("pacman"):
		// Try pacman (Arch Linux)
		f.logger.Printf("Installing Flatpak using pacman...\n")
		if err := f.installFlatpakArch(ctx); err != nil {
			return err
		}
	case sdk.CommandExists("zypper"):
		// Try zypper (openSUSE)
		f.logger.Printf("Installing Flatpak using zypper...\n")
		if err := f.installFlatpakSUSE(ctx); err != nil {
			return err
		}
	default:
		return fmt.Errorf("unsupported system: no supported package manager found")
	}

	return nil
}

// installFlatpakDebian installs Flatpak on Debian/Ubuntu systems
func (f *FlatpakInstaller) installFlatpakDebian(ctx context.Context, offline bool) error {
	if !offline {
		if err := sdk.ExecCommandWithContext(ctx, true, "apt-get", "update"); err != nil {
			f.logger.Warning("Failed to update package lists: %v", err)
		}
	}

	// Install Flatpak
	if err := sdk.ExecCommandWithContext(ctx, true, "apt-get", "install", "-y", "flatpak"); err != nil {
		return fmt.Errorf("failed to install Flatpak via apt-get: %w", err)
	}

	// Install GNOME Software Flatpak plugin if GNOME is detected
	if f.isGnomeDesktop() {
		f.logger.Printf("GNOME desktop detected, installing GNOME Software Flatpak plugin...\n")
		if err := sdk.ExecCommandWithContext(ctx, true, "apt-get", "install", "-y", "gnome-software-plugin-flatpak"); err != nil {
			f.logger.Warning("Failed to install GNOME Software Flatpak plugin: %v", err)
		}
	}

	return nil
}

// installFlatpakFedora installs Flatpak on Fedora/RHEL systems
func (f *FlatpakInstaller) installFlatpakFedora(ctx context.Context) error {
	// Flatpak is usually pre-installed on Fedora, but install if missing
	if err := sdk.ExecCommandWithContext(ctx, true, "dnf", "install", "-y", "flatpak"); err != nil {
		return fmt.Errorf("failed to install Flatpak via dnf: %w", err)
	}

	return nil
}

// installFlatpakArch installs Flatpak on Arch Linux
func (f *FlatpakInstaller) installFlatpakArch(ctx context.Context) error {
	if err := sdk.ExecCommandWithContext(ctx, true, "pacman", "-S", "--noconfirm", "flatpak"); err != nil {
		return fmt.Errorf("failed to install Flatpak via pacman: %w", err)
	}

	return nil
}

// installFlatpakSUSE installs Flatpak on openSUSE systems
func (f *FlatpakInstaller) installFlatpakSUSE(ctx context.Context) error {
	if err := sdk.ExecCommandWithContext(ctx, true, "zypper", "install", "-y", "flatpak"); err != nil {
		return fmt.Errorf("failed to install Flatpak via zypper: %w", err)
	}

	return nil
}

// isGnomeDesktop checks if GNOME desktop environment is running
func (f *FlatpakInstaller) isGnomeDesktop() bool {
	// Check common environment variables for GNOME
	desktopSession := os.Getenv("XDG_CURRENT_DESKTOP")
	gdmSession := os.Getenv("GDMSESSION")

	return strings.Contains(strings.ToLower(desktopSession), "gnome") ||
		strings.Contains(strings.ToLower(gdmSession), "gnome")
}
