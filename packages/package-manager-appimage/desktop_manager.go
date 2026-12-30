package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// createDesktopEntry creates a .desktop file for GUI AppImages
func (p *AppimagePlugin) createDesktopEntry(binaryName, binaryPath string) error {
	desktopDir := desktopEntryDirs()[0]

	if err := os.MkdirAll(desktopDir, 0o755); err != nil {
		return fmt.Errorf("failed to create applications directory: %w", err)
	}

	desktopFile := filepath.Join(desktopDir, binaryName+".desktop")
	if _, err := os.Lstat(desktopFile); err == nil {
		own, err := startsProgram(desktopFile, binaryPath)
		if err != nil {
			return fmt.Errorf("failed to read the existing desktop file: %w", err)
		}
		if !own {
			return fmt.Errorf("%s belongs to another application and was not changed", desktopFile)
		}
	}
	content := fmt.Sprintf(`[Desktop Entry]
Version=1.0
Type=Application
Name=%s
Comment=AppImage application
Exec=%s
Icon=application-x-executable
Categories=Utility;
Terminal=false
`, binaryName, desktopExec(binaryPath))

	if err := os.WriteFile(desktopFile, []byte(content), 0o644); err != nil {
		return fmt.Errorf("failed to write desktop file: %w", err)
	}

	p.logger.Debug(fmt.Sprintf("Created desktop entry: %s", desktopFile))
	return nil
}

// desktopEntryDirs lists the folders that can hold the user's menu entries. New
// entries go into the first. The default folder is always listed, because older
// versions wrote there with XDG_DATA_HOME set too.
func desktopEntryDirs() []string {
	fallback := filepath.Join(os.Getenv("HOME"), ".local", "share", "applications")
	dataHome := os.Getenv("XDG_DATA_HOME")
	if !filepath.IsAbs(dataHome) || filepath.Join(dataHome, "applications") == fallback {
		return []string{fallback}
	}
	return []string{filepath.Join(dataHome, "applications"), fallback}
}

// startsProgram reports whether the menu entry in file starts the program at
// path. Another application can have an entry with the same name.
func startsProgram(file, path string) (bool, error) {
	if info, err := os.Stat(file); err == nil && info.IsDir() {
		return false, nil
	}
	entry, err := fs.ReadFile(os.DirFS(filepath.Dir(file)), filepath.Base(file))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	for line := range strings.Lines(string(entry)) {
		program, ok := strings.CutPrefix(strings.TrimSpace(line), "Exec=")
		if !ok {
			continue
		}
		// Older versions wrote the path without quotes. A user may add arguments.
		for _, own := range []string{desktopExec(path), path} {
			if program == own || strings.HasPrefix(program, own+" ") {
				return true, nil
			}
		}
	}
	return false, nil
}

// desktopExec writes path as the program of an Exec line, quoted when it has a
// character the desktop entry format reserves.
func desktopExec(path string) string {
	path = strings.ReplaceAll(path, "%", "%%")
	if !strings.ContainsAny(path, " \t\n\"'\\><~|&;$*?#()`") {
		return path
	}
	// The value is unescaped once as a string and once as a quoted argument.
	quoted := strings.NewReplacer(`\`, `\\\\`, `"`, `\\"`, "`", "\\\\`", `$`, `\\$`).Replace(path)
	return `"` + quoted + `"`
}
