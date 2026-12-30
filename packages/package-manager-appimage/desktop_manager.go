package main

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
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

	if err := writeEntry(desktopDir, binaryName+".desktop", content); err != nil {
		return fmt.Errorf("failed to write desktop file: %w", err)
	}

	p.logger.Debug(fmt.Sprintf("Created desktop entry: %s", desktopFile))
	return nil
}

// writeEntry writes a new file and renames it to name. A link with that name is
// replaced, never followed to a file somewhere else.
func writeEntry(dir, name, content string) error {
	folder, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = folder.Close() }()
	temporary := "." + name + ".devex-tmp-" + rand.Text()
	defer func() { _ = folder.Remove(temporary) }()
	if err := folder.WriteFile(temporary, []byte(content), 0o644); err != nil {
		return err
	}
	return folder.Rename(temporary, name)
}

// desktopEntryDirs lists the folders that can hold the user's menu entries. New
// entries go into the first. The default folder is always listed, because older
// versions wrote there with XDG_DATA_HOME set too. Root behind sudo can still
// have the user's XDG_DATA_HOME, so it uses only its own default folder.
func desktopEntryDirs() []string {
	fallback := filepath.Join(os.Getenv("HOME"), ".local", "share", "applications")
	dataHome := os.Getenv("XDG_DATA_HOME")
	if user, err := sdk.InvokingUser(); user != nil || err != nil {
		dataHome = ""
	}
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
	group := ""
	for line := range strings.Lines(string(entry)) {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") {
			group = line
		}
		// Other groups hold extra actions, which can start any program.
		program, ok := strings.CutPrefix(line, "Exec=")
		if !ok || group != "[Desktop Entry]" {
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
