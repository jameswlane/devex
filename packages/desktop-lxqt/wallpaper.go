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
	"runtime"
	"strconv"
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
	if cc.Options.DryRun {
		return planned(input, configPath(desktopFile)), nil
	}
	changes, err := setWallpaper(ctx, path)
	if err != nil {
		return nil, fmt.Errorf("failed to set wallpaper: %w", err)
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

func setWallpaper(ctx context.Context, path string) ([]sdk.Change, error) {
	profile := configPath(desktopFile)
	old, err := readText(profile)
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
	if matchesWallpaper(old, path, mode) {
		return nil, nil
	}
	if running {
		return liveWallpaper(ctx, profile, path, mode, old)
	}
	wanted := setINIValue(setINIValue(old, desktop, "WallpaperMode", mode), desktop, "Wallpaper", qtString(path))
	changes, err := editFile(desktopFile, func(current string) string {
		if current != old {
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

// PCManFM-Qt forwards requests to the first instance, even if --profile
// names a different one. Refuse an ambiguous session before changing it.
// Only inspect arguments for this user's instances of the installed binary.
func desktopRunning() (bool, error) {
	if runtime.GOOS != "linux" {
		return false, nil
	}
	return scanProfiles("/proc")
}

func scanProfiles(proc string) (bool, error) {
	running := false
	binary, err := exec.LookPath("pcmanfm-qt")
	if err != nil {
		return false, err
	}
	info, err := os.Stat(binary)
	if err != nil {
		return false, err
	}
	entries, err := os.ReadDir(proc)
	if err != nil {
		return false, fmt.Errorf("cannot check running PCManFM-Qt profiles: %w", err)
	}
	for _, entry := range entries {
		if _, err := strconv.Atoi(entry.Name()); err != nil {
			continue
		}
		dir := filepath.Join(proc, entry.Name())
		exe, err := os.Stat(filepath.Join(dir, "exe"))
		if err != nil || !os.SameFile(info, exe) {
			continue
		}
		args, err := readText(filepath.Join(dir, "cmdline"))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return false, err
		}
		running = true
		if !usesLXQt(strings.Split(args, "\x00")) {
			return false, errors.New("pcmanfm-qt is running with another profile. Close it before changing LXQt desktop settings")
		}
	}
	return running, nil
}

func usesLXQt(args []string) bool {
	for i, arg := range args {
		if name, ok := strings.CutPrefix(arg, "--profile="); ok {
			return name == "lxqt"
		}
		if arg == "--profile" || arg == "-p" {
			return i+1 < len(args) && args[i+1] == "lxqt"
		}
	}
	return false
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
