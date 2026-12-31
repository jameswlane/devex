package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/settingsfile"
)

func (p *LXQtPlugin) handleSetBackground(ctx context.Context, cc *sdk.CommandContext, items []LXQtItem, settings LXQtSettings) ([]sdk.Result, error) {
	if err := oneValue(cc, len(items), "image", "wallpaper", firstNonEmpty(settings.Wallpaper, settings.Path)); err != nil {
		return nil, err
	}
	if err := p.requireLXQt(); err != nil {
		return nil, err
	}
	input := firstNonEmpty(settings.Wallpaper, settings.Path, itemPath(items))
	if input == "" {
		return nil, errors.New("please provide a path to the wallpaper image")
	}
	path, err := filepath.Abs(input)
	if err != nil {
		return nil, err
	}
	if err = checkImage(path); err != nil {
		return nil, err
	}
	if !sdk.CommandExists("pcmanfm-qt") {
		return nil, errors.New("pcmanfm-qt is not installed, cannot set LXQt wallpaper")
	}
	changes, err := setWallpaper(ctx, path, cc.Options.DryRun)
	if err != nil {
		return nil, fmt.Errorf("failed to set wallpaper: %w", err)
	}
	if cc.Options.DryRun {
		return planned(input, configPath(desktopFile)), nil
	}
	fmt.Printf("✓ Wallpaper set to: %s\n", path)
	return []sdk.Result{{Item: input, Status: settingsfile.Status(changes), Changes: changes}}, nil
}

func checkImage(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("wallpaper file not found: %w", err)
	}
	if !info.Mode().IsRegular() || strings.ContainsAny(path, "\n\r") {
		return errors.New("expected a local wallpaper image file")
	}
	file, err := os.DirFS(filepath.Dir(path)).Open(filepath.Base(path))
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	var head [512]byte
	n, err := file.Read(head[:])
	if err != nil || !strings.HasPrefix(http.DetectContentType(head[:n]), "image/") {
		return fmt.Errorf("unsupported wallpaper image: %s", path)
	}
	return nil
}

const desktop = "Desktop"

func wallpaperMode(old string) string {
	switch mode := iniValue(old, desktop, "WallpaperMode"); mode {
	case "fit", "tile", "zoom", "center", "stretch":
		return mode
	default:
		return "stretch"
	}
}

func setWallpaper(ctx context.Context, path string, dryRun bool) ([]sdk.Change, error) {
	profile := configPath(desktopFile)
	original, err := readText(profile)
	old := original
	if errors.Is(err, fs.ErrNotExist) {
		old, err = systemSetting(desktopFile)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	interval := iniValue(old, desktop, "SlideShowInterval")
	if iniValue(old, desktop, "PerScreenWallpaper") == "true" || interval != "" && interval != "0" {
		return nil, errors.New("turn off per-screen wallpapers and slideshows in PCManFM-Qt first")
	}
	mode := wallpaperMode(old)
	running, err := desktopRunning()
	if err != nil {
		return nil, err
	}
	if dryRun || matchesWallpaper(old, path, mode) {
		return nil, nil
	}
	if running {
		return liveWallpaper(ctx, profile, path, mode, original)
	}
	wanted := setINIValue(setINIValue(old, desktop, "WallpaperMode", mode), desktop, "Wallpaper", qtString(path))
	changes, err := editFile(desktopFile, func(current string) string {
		if current != original {
			return current
		}
		return wanted
	})
	if err != nil {
		return nil, err
	}
	return changes, verifyWallpaper(profile, path, mode)
}

func matchesWallpaper(data, path, mode string) bool {
	return iniValue(data, desktop, "Wallpaper") == path && iniValue(data, desktop, "WallpaperMode") == mode
}

func verifyWallpaper(profile, path, mode string) error {
	data, err := readText(profile)
	if err != nil {
		return fmt.Errorf("pcmanfm-qt did not save the wallpaper in %s: %w", profile, err)
	}
	if !matchesWallpaper(data, path, mode) {
		return fmt.Errorf("pcmanfm-qt did not save the requested wallpaper in %s", profile)
	}
	return nil
}

// The running desktop owns this file and writes its cached settings on exit.
// Save the original before asking it to change that cache.
func liveWallpaper(ctx context.Context, profile, path, mode, old string) ([]sdk.Change, error) {
	change := sdk.Change{Kind: "file", Action: "write", Name: profile}
	if _, err := os.Stat(profile); err == nil {
		saved, err := saveProfile(profile, old)
		if err != nil {
			return nil, err
		}
		change.Detail = map[string]any{"backup": saved}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/pcmanfm-qt", "--profile=lxqt", "--set-wallpaper", path, "--wallpaper-mode", mode)
	cmd.Path, cmd.Err = exec.LookPath("pcmanfm-qt")
	if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
		cmd.Env = append(os.Environ(), "QT_QPA_PLATFORM=offscreen")
	}
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("pcmanfm-qt: %w", errors.Join(err, ctx.Err()))
	}
	if err := verifyWallpaper(profile, path, mode); err != nil {
		return nil, err
	}
	return []sdk.Change{change}, nil
}

func saveProfile(path, old string) (string, error) {
	dir, name := filepath.Split(path)
	saved, err := settingsfile.NewBackup(dir, name+".devex-backup-", "")
	if err != nil {
		return "", err
	}
	root, err := os.OpenRoot(dir)
	if err == nil {
		err = root.WriteFile(filepath.Base(saved), []byte(old), 0o600)
		_ = root.Close()
	}
	if err != nil {
		_ = os.Remove(saved)
		return "", err
	}
	fmt.Printf("  Previous %s saved as: %s\n", name, saved)
	return saved, nil
}
