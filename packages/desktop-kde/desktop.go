package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// DesktopManager handles core KDE desktop configuration
type DesktopManager struct{}

// NewDesktopManager creates a new desktop manager instance
func NewDesktopManager() *DesktopManager {
	return &DesktopManager{}
}

// Configure applies comprehensive KDE configuration.
func (dm *DesktopManager) Configure(ctx context.Context) ([]sdk.Change, error) {
	fmt.Println("Configuring KDE Plasma desktop environment...")

	if !sdk.CommandExists("kwriteconfig5") {
		return nil, fmt.Errorf("kwriteconfig5 not found. Please ensure KDE Plasma is properly installed")
	}

	configs := dm.getDefaultConfigurations()

	var batch settingsBatch
	var changes []sdk.Change
	for _, config := range configs {
		if err := batch.record(dm.setKDEConfig(ctx, config)); err != nil {
			fmt.Printf("Warning: Failed to set %s.%s: %v\n", config.Group, config.Key, err)
		} else {
			fmt.Printf("✓ Set %s.%s to %s\n", config.Group, config.Key, config.Value)
			changes = append(changes, sdk.Change{
				Kind:   "kconfig",
				Action: "set",
				Name:   fmt.Sprintf("%s:%s.%s", config.File, config.Group, config.Key),
				Detail: map[string]any{"value": config.Value},
			})
		}
	}
	if err := batch.err(ctx, "kde configuration"); err != nil {
		return nil, err
	}

	fmt.Println("KDE Plasma configuration complete!")
	fmt.Println("You may need to restart Plasma or log out for all changes to take effect.")
	return changes, nil
}

// ValidateBackground checks wallpaper input without making native calls.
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

	// Get absolute path
	absPath, err := filepath.Abs(wallpaperPath)
	if err != nil {
		return fmt.Errorf("failed to get absolute path: %w", err)
	}

	// Set wallpaper using plasma-apply-wallpaperimage if available
	if sdk.CommandExists("plasma-apply-wallpaperimage") {
		if err := executeCommand(ctx, "plasma-apply-wallpaperimage", absPath); err != nil {
			return fmt.Errorf("failed to set wallpaper: %w", err)
		}
	} else {
		// Fallback to kwriteconfig5
		if err := dm.setWallpaperFallback(ctx, absPath); err != nil {
			return fmt.Errorf("failed to set wallpaper: %w", err)
		}
	}

	fmt.Printf("✓ Wallpaper set to: %s\n", wallpaperPath)
	return nil
}

// ConfigurePanel configures the KDE Plasma panel.
func (dm *DesktopManager) ConfigurePanel(ctx context.Context) ([]sdk.Change, error) {
	fmt.Println("Configuring KDE Plasma panel...")

	if !sdk.CommandExists("kwriteconfig5") {
		return nil, fmt.Errorf("kwriteconfig5 not found")
	}

	panelConfigs := dm.getPanelConfigurations()

	var batch settingsBatch
	var changes []sdk.Change
	for _, config := range panelConfigs {
		if err := batch.record(dm.setKDEConfig(ctx, config)); err != nil {
			fmt.Printf("Warning: Failed to set %s: %v\n", config.Desc, err)
		} else {
			fmt.Printf("✓ Set %s\n", config.Desc)
			changes = append(changes, sdk.Change{
				Kind:   "kconfig",
				Action: "set",
				Name:   fmt.Sprintf("%s:%s.%s", config.File, config.Group, config.Key),
				Detail: map[string]any{"value": config.Value},
			})
		}
	}
	if err := batch.err(ctx, "kde panel configuration"); err != nil {
		return nil, err
	}

	fmt.Println("Panel configuration complete!")
	fmt.Println("You may need to restart Plasma for all changes to take effect.")
	return changes, nil
}

// RestartPlasma restarts the Plasma Shell with proper error recovery.
func (dm *DesktopManager) RestartPlasma(ctx context.Context) error {
	fmt.Println("Restarting KDE Plasma Shell...")

	// Check if plasmashell is running first
	running, err := dm.isProcessRunning(ctx, "plasmashell")
	if err != nil {
		fmt.Printf("Warning: Could not check if plasmashell is running: %v\n", err)
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	if !running {
		fmt.Println("plasmashell is not running, starting it...")
		return dm.startPlasmaShell(ctx)
	}

	// Kill plasmashell with timeout
	if err := dm.killProcessWithTimeout(ctx, "plasmashell", 10*time.Second); err != nil {
		return fmt.Errorf("failed to stop plasmashell: %w", err)
	}

	// Wait for process to fully terminate
	dm.waitForEnd(ctx, "plasmashell", 2*time.Second)

	// Start plasmashell with proper process management
	if err := dm.startPlasmaShell(ctx); err != nil {
		return fmt.Errorf("failed to restart plasmashell: %w", err)
	}

	fmt.Println("✓ Plasma Shell restarted successfully!")
	return nil
}

// waitForEnd gives a process the time d to end. After a stop signal it returns
// once the process is gone, or after half a second: the CLI kills a stopped
// plugin after two seconds, and the new shell has to be up by then.
func (dm *DesktopManager) waitForEnd(ctx context.Context, processName string, d time.Duration) {
	select {
	case <-time.After(d):
		return
	case <-ctx.Done():
	}

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 500*time.Millisecond)
	defer cancel()
	for {
		if running, err := dm.isProcessRunning(ctx, processName); err != nil || !running {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// getDefaultConfigurations returns the default KDE configurations
func (dm *DesktopManager) getDefaultConfigurations() []KDEConfig {
	return []KDEConfig{
		// Desktop effects
		{
			File:  "kwinrc",
			Group: "Compositing",
			Key:   "Enabled",
			Value: "true",
			Desc:  "Enable desktop compositing",
		},
		{
			File:  "kwinrc",
			Group: "Compositing",
			Key:   "AnimationSpeed",
			Value: "3",
			Desc:  "Animation speed (normal)",
		},
		// Window behavior
		{
			File:  "kwinrc",
			Group: "Windows",
			Key:   "FocusPolicy",
			Value: "ClickToFocus",
			Desc:  "Click to focus windows",
		},
		{
			File:  "kwinrc",
			Group: "Windows",
			Key:   "AutoRaise",
			Value: "false",
			Desc:  "Disable auto-raise",
		},
		// Touchpad settings
		{
			File:  "kcminputrc",
			Group: "Mouse",
			Key:   "ReverseScrollPolarity",
			Value: "true",
			Desc:  "Natural scrolling",
		},
		// Desktop settings
		{
			File:  "kdeglobals",
			Group: "KDE",
			Key:   "SingleClick",
			Value: "false",
			Desc:  "Double-click to open files",
		},
		// Panel settings
		{
			File:  "plasmashellrc",
			Group: "PlasmaViews",
			Key:   "panelVisibility",
			Value: "0",
			Desc:  "Always visible panel",
		},
	}
}

// getPanelConfigurations returns panel-specific configurations
func (dm *DesktopManager) getPanelConfigurations() []KDEConfig {
	return []KDEConfig{
		{
			File:  "plasmashellrc",
			Group: "PlasmaViews",
			Key:   "panelVisibility",
			Value: "0",
			Desc:  "Panel always visible",
		},
		{
			File:  "plasmarc",
			Group: "Theme",
			Key:   "name",
			Value: "default",
			Desc:  "Default plasma theme",
		},
		{
			File:  "kdeglobals",
			Group: "Icons",
			Key:   "Theme",
			Value: "breeze",
			Desc:  "Breeze icon theme",
		},
	}
}

// setKDEConfig sets a KDE configuration using kwriteconfig5
func (dm *DesktopManager) setKDEConfig(ctx context.Context, config KDEConfig) error {
	cmd := exec.CommandContext(ctx, "kwriteconfig5",
		"--file", config.File,
		"--group", config.Group,
		"--key", config.Key,
		config.Value)

	return cmd.Run()
}

// setWallpaperFallback sets wallpaper using kwriteconfig5 fallback method
func (dm *DesktopManager) setWallpaperFallback(ctx context.Context, wallpaperPath string) error {
	// This is a simplified fallback - actual KDE wallpaper setting is complex
	// involving desktop containments and activities
	config := KDEConfig{
		File:  "plasma-org.kde.plasma.desktop-appletsrc",
		Group: "Containments",
		Key:   "wallpaper",
		Value: wallpaperPath,
		Desc:  "Desktop wallpaper",
	}

	return dm.setKDEConfig(ctx, config)
}

// isProcessRunning checks if a process is currently running. The options
// narrow down which processes pgrep considers.
func (dm *DesktopManager) isProcessRunning(ctx context.Context, processName string, options ...string) (bool, error) {
	cmd := sdk.NewCommandContext(ctx, "pgrep", append(options, processName)...)
	err := cmd.Run()
	if err == nil {
		return true, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		// pgrep returns 1 when no processes found
		return false, nil
	}
	return false, err
}

// killProcessWithTimeout kills a process with a timeout and fallback to
// SIGKILL. A stop signal only shortens the wait in between, because a restart
// that ends here would leave the user without a shell.
func (dm *DesktopManager) killProcessWithTimeout(ctx context.Context, processName string, timeout time.Duration) error {
	// Create context with timeout
	ctxTimeout, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	defer cancel()

	// First try gentle termination with SIGTERM
	cmd := exec.CommandContext(ctxTimeout, "killall", "-TERM", processName)
	if err := cmd.Run(); err != nil {
		// If gentle kill fails, try SIGKILL as fallback
		cmd = exec.CommandContext(ctxTimeout, "killall", "-KILL", processName)
		return cmd.Run()
	}

	// Wait a bit for graceful shutdown
	dm.waitForEnd(ctx, processName, 1*time.Second)

	// Check if process is still running
	running, err := dm.isProcessRunning(ctxTimeout, processName)
	if err != nil {
		return err
	}
	if running {
		// Process still running, force kill
		cmd = exec.CommandContext(ctxTimeout, "killall", "-KILL", processName)
		return cmd.Run()
	}

	return nil
}

// startPlasmaShell starts a plasma shell that outlives this plugin, and fails
// when that shell ends right away.
func (dm *DesktopManager) startPlasmaShell(ctx context.Context) error {
	// The context ends with the plugin, or with a stop signal.
	ctx = context.WithoutCancel(ctx)
	if _, err := exec.LookPath("plasmashell"); err != nil {
		return fmt.Errorf("failed to start plasmashell: %w", err)
	}
	cmd := sdk.NewCommandContext(ctx, "plasmashell")
	// In its own session, a Ctrl+C or a closed terminal doesn't reach the shell.
	// setsid replaces itself with the shell, so Wait still sees the shell end.
	if _, err := exec.LookPath("setsid"); err == nil {
		cmd = sdk.NewCommandContext(ctx, "setsid", "plasmashell")
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("failed to start plasmashell: %w", err)
	}

	// Waiting also reaps a shell that ended, which pgrep would still find.
	ended := make(chan error, 1)
	go func() { ended <- cmd.Wait() }()
	settled := time.After(1 * time.Second)
	var endErr error
	select {
	case endErr = <-ended:
		<-settled
	case <-settled:
		return nil
	}

	// Another shell of this user may be running all the same: one that was
	// there already, or, when OpenGL doesn't work, the one with software
	// rendering that plasmashell starts before it ends with an error.
	running, err := dm.isProcessRunning(ctx, "plasmashell", "-u", strconv.Itoa(os.Getuid()))
	if err != nil {
		return fmt.Errorf("failed to verify plasmashell started: %w", err)
	}
	if !running && endErr != nil {
		return fmt.Errorf("plasmashell failed to start properly: %w", endErr)
	}
	if !running {
		return fmt.Errorf("plasmashell failed to start properly")
	}

	return nil
}

// configurePlan is the exact ordered native argv for configure.
func (dm *DesktopManager) configurePlan() [][]string {
	settings := dm.getDefaultConfigurations()
	commands := make([][]string, 0, len(settings))
	for _, setting := range settings {
		commands = append(commands, []string{"kwriteconfig5", "--file", setting.File, "--group", setting.Group, "--key", setting.Key, setting.Value})
	}
	return commands
}

// Describe needs neither a desktop session nor any installed native tools.
func (dm *DesktopManager) Describe() (json.RawMessage, error) {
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
