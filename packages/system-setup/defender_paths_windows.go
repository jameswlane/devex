package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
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

// windowsAccounts reads the accounts from the registry. The downloads and temp
// folders of another account are only there for an administrator, and only while
// that account is signed in.
func windowsAccounts() []windowsAccount {
	const profiles = `SOFTWARE\Microsoft\Windows NT\CurrentVersion\ProfileList`
	list, err := registry.OpenKey(registry.LOCAL_MACHINE, profiles, registry.ENUMERATE_SUB_KEYS)
	if err != nil {
		return nil
	}
	defer func() { _ = list.Close() }()
	ids, _ := list.ReadSubKeyNames(-1)
	var accounts []windowsAccount
	for _, id := range ids {
		home := readRegistry(registry.LOCAL_MACHINE, profiles+`\`+id, "ProfileImagePath")
		if len(home) == 0 {
			continue
		}
		accounts = append(accounts, windowsAccount{
			home: home[0],
			downloads: readRegistry(registry.USERS, id+`\Software\Microsoft\Windows\CurrentVersion\Explorer\User Shell Folders`,
				"{374DE290-123F-4565-9164-39C4925E467B}", "{7D83EE9B-2244-4E70-B1F5-5393042AF1E4}"),
			temp: readRegistry(registry.USERS, id+`\Environment`, "TEMP", "TMP"),
		})
	}
	return accounts
}

// readRegistry returns the texts that are there, without expanding variables.
func readRegistry(root registry.Key, path string, names ...string) []string {
	key, err := registry.OpenKey(root, path, registry.QUERY_VALUE)
	if err != nil {
		return nil
	}
	defer func() { _ = key.Close() }()
	var values []string
	for _, name := range names {
		if value, _, err := key.GetStringValue(name); err == nil && value != "" {
			values = append(values, value)
		}
	}
	return values
}
