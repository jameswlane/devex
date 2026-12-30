package main

import (
	"fmt"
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
