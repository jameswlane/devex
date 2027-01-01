package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"

	"golang.org/x/sys/windows"
)

// finalFolder asks Windows for the final path, which resolves links, junctions,
// short names and drives made with subst.
func finalFolder(folder string) (string, error) {
	info, err := os.Stat(folder)
	if errors.Is(err, fs.ErrNotExist) {
		return "", errNoFolder
	}
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%s is not a folder", folder)
	}
	name, err := windows.UTF16PtrFromString(folder)
	if err != nil {
		return "", err
	}
	handle, err := windows.CreateFile(name, 0, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return "", fmt.Errorf("open %s: %w", folder, err)
	}
	defer func() { _ = windows.CloseHandle(handle) }()
	// A Windows path is never longer than this.
	const size = 1 << 15
	buffer := make([]uint16, size)
	n, err := windows.GetFinalPathNameByHandle(handle, &buffer[0], size, 0)
	if err == nil && n > size {
		err = windows.ERROR_INSUFFICIENT_BUFFER
	}
	if err != nil {
		return "", fmt.Errorf("find the real path of %s: %w", folder, err)
	}
	return strings.TrimPrefix(windows.UTF16ToString(buffer[:n]), `\\?\`), nil
}

// downloadsFolder returns the current place of the downloads folder, which the
// user can move.
func downloadsFolder() string {
	folder, err := windows.KnownFolderPath(windows.FOLDERID_Downloads, windows.KF_FLAG_DONT_VERIFY)
	if err != nil {
		return ""
	}
	return folder
}
