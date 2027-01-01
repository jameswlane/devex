package main

import (
	"fmt"
	"io"

	"golang.org/x/sys/windows"
)

// lockFile keeps path open so that other programs, such as the installer
// itself, can read it, and none can change, replace or delete it until Close.
func lockFile(path string) (io.Closer, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}
	handle, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}
	return fileLock(handle), nil
}

type fileLock windows.Handle

func (l fileLock) Close() error { return windows.CloseHandle(windows.Handle(l)) }
