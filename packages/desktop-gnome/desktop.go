package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// DesktopManager handles core GNOME desktop configuration.
type DesktopManager struct{}

// NewDesktopManager creates a new desktop manager instance.
func NewDesktopManager() *DesktopManager {
	return &DesktopManager{}
}

// Configure applies comprehensive GNOME configuration.
func (dm *DesktopManager) Configure(ctx context.Context) ([]sdk.Change, error) {
	fmt.Println("Configuring GNOME desktop environment...")

	configs := dm.getDefaultConfigurations()

	var batch settingsBatch
	var changes []sdk.Change
	for _, config := range configs {
		if err := batch.record(setGSettingWithContext(ctx, config.schema, config.key, config.value)); err != nil {
			fmt.Printf("Warning: Failed to set %s.%s: %v\n", config.schema, config.key, err)
		} else {
			fmt.Printf("✓ Set %s.%s to %s\n", config.schema, config.key, config.value)
			changes = append(changes, sdk.Change{
				Kind:   "gsetting",
				Action: "set",
				Name:   config.schema + "." + config.key,
				Detail: map[string]any{"value": config.value},
			})
		}
	}
	if err := batch.err(ctx, "gnome configuration"); err != nil {
		return nil, err
	}

	fmt.Println("GNOME configuration complete!")
	return changes, nil
}

// ValidateBackground checks that a wallpaper path is provided and exists.
func (dm *DesktopManager) ValidateBackground(wallpaperPath string) error {
	if wallpaperPath == "" {
		return fmt.Errorf("please provide a path to the wallpaper image")
	}
	if _, err := os.Stat(wallpaperPath); err != nil {
		return fmt.Errorf("wallpaper file not found: %s", wallpaperPath)
	}
	return nil
}

// SetBackground sets the desktop wallpaper.
func (dm *DesktopManager) SetBackground(ctx context.Context, wallpaperPath string) error {
	if err := dm.ValidateBackground(wallpaperPath); err != nil {
		return err
	}

	absPath, err := filepath.Abs(wallpaperPath)
	if err != nil {
		return fmt.Errorf("failed to get absolute path: %w", err)
	}

	uri := fmt.Sprintf("file://%s", absPath)
	if err := setGSettingWithContext(ctx, "org.gnome.desktop.background", "picture-uri", uri); err != nil {
		return fmt.Errorf("failed to set wallpaper: %w", err)
	}

	if err := setGSettingWithContext(ctx, "org.gnome.desktop.background", "picture-uri-dark", uri); err != nil {
		fmt.Printf("Warning: Failed to set dark mode wallpaper: %v\n", err)
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("wallpaper was only partly applied: %w", err)
	}

	fmt.Printf("✓ Wallpaper set to: %s\n", wallpaperPath)
	return nil
}

// dockExtensionHint says how to install Dash to Dock. install-extensions needs a
// declaration file and the hash of its accepted plan, so it can't run alone.
const dockExtensionHint = "To install it, declare it in extensions.json, review the plan from " +
	"'devex plugin run desktop-gnome describe install-extensions --extensions=extensions.json', then run " +
	"'devex plugin run desktop-gnome install-extensions --extensions=extensions.json --expected-plan=HASH'. " +
	"The file format and the hash are explained at " +
	"https://github.com/jameswlane/devex/tree/main/packages/desktop-gnome#shell-extension-management"

// ConfigureDock configures the GNOME dock.
func (dm *DesktopManager) ConfigureDock(ctx context.Context) ([]sdk.Change, error) {
	fmt.Println("Configuring GNOME dock...")

	dashToDockConfigs := dm.getDashToDockConfigurations()

	var batch settingsBatch
	var changes []sdk.Change
	for _, config := range dashToDockConfigs {
		if batch.record(setGSettingWithContext(ctx, config.schema, config.key, config.value)) == nil {
			fmt.Printf("✓ Set %s to %s\n", config.key, config.value)
			changes = append(changes, sdk.Change{
				Kind:   "gsetting",
				Action: "set",
				Name:   config.schema + "." + config.key,
				Detail: map[string]any{"value": config.value},
			})
		}
	}

	if err := batch.err(ctx, "gnome dock configuration"); err != nil {
		if ctx.Err() != nil {
			return nil, err
		}
		return nil, fmt.Errorf("%w; the Dash to Dock extension may not be installed. %s", err, dockExtensionHint)
	}
	if batch.failed > 0 {
		fmt.Println("Note: Some dock settings failed. The Dash to Dock extension may not be installed.")
		fmt.Println(dockExtensionHint)
	}

	fmt.Println("Dock configuration complete!")
	return changes, nil
}

// gsettingConfig represents a GSetting configuration.
type gsettingConfig struct {
	schema string
	key    string
	value  string
}

// getDefaultConfigurations returns the default GNOME configurations.
func (dm *DesktopManager) getDefaultConfigurations() []gsettingConfig {
	return []gsettingConfig{
		{"org.gnome.desktop.wm.preferences", "button-layout", "close,minimize,maximize:appmenu"},
		{"org.gnome.desktop.interface", "enable-hot-corners", "true"},
		{"org.gnome.desktop.interface", "clock-show-weekday", "true"},
		{"org.gnome.desktop.peripherals.touchpad", "natural-scroll", "true"},
		{"org.gnome.desktop.peripherals.touchpad", "tap-to-click", "true"},
		{"org.gnome.desktop.interface", "show-battery-percentage", "true"},
		{"org.gnome.desktop.interface", "locate-pointer", "true"},
		{"org.gnome.desktop.interface", "color-scheme", "prefer-dark"},
	}
}

// getDashToDockConfigurations returns Dash-to-Dock specific configurations.
func (dm *DesktopManager) getDashToDockConfigurations() []gsettingConfig {
	return []gsettingConfig{
		{"org.gnome.shell.extensions.dash-to-dock", "dock-position", "BOTTOM"},
		{"org.gnome.shell.extensions.dash-to-dock", "dash-max-icon-size", "48"},
		{"org.gnome.shell.extensions.dash-to-dock", "click-action", "minimize"},
		{"org.gnome.shell.extensions.dash-to-dock", "show-trash", "true"},
		{"org.gnome.shell.extensions.dash-to-dock", "show-mounts", "true"},
		{"org.gnome.shell.extensions.dash-to-dock", "show-apps-at-top", "true"},
		{"org.gnome.shell.extensions.dash-to-dock", "animate", "true"},
		{"org.gnome.shell.extensions.dash-to-dock", "autohide", "true"},
		{"org.gnome.shell.extensions.dash-to-dock", "intellihide", "false"},
	}
}

// configurePlan is the exact ordered native argv for configure.
func (dm *DesktopManager) configurePlan() [][]string {
	settings := dm.getDefaultConfigurations()
	commands := make([][]string, 0, len(settings))
	for _, setting := range settings {
		commands = append(commands, []string{"gsettings", "set", setting.schema, setting.key, setting.value})
	}
	return commands
}

// Describe needs neither a desktop session nor any installed native tools.
func (dm *DesktopManager) Describe() ([]byte, error) {
	data, err := json.Marshal(dm.configurePlan())
	if err != nil {
		return nil, err
	}
	return data, nil
}

// A caller that previewed settings can refuse a stale or incompatible plan.
func (dm *DesktopManager) checkAcceptedPlan(expectedPlan string, hasExpected bool) error {
	if !hasExpected && expectedPlan == "" {
		return nil
	}
	data, err := json.Marshal(dm.configurePlan())
	if err != nil {
		return err
	}
	expected := fmt.Sprintf("%x", sha256.Sum256(data))
	if expectedPlan != expected {
		return fmt.Errorf("desktop settings plan changed; preview and confirm again")
	}
	return nil
}
