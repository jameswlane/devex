package main

import (
	"path/filepath"

	"golang.org/x/sys/windows"
)

func installerDirectory() (string, error) {
	root, err := windows.KnownFolderPath(windows.FOLDERID_ProgramFilesX86, 0)
	if err != nil {
		return "", err
	}
	return filepath.Join(root, "Microsoft Visual Studio", "Installer"), nil
}
