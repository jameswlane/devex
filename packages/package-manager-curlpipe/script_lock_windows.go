package main

import (
	"fmt"
	"io"

	"golang.org/x/sys/windows"
)

// lockScriptFile opens path for reading with FILE_SHARE_READ only so
// verification and powershell.exe can read the file while other processes
// cannot overwrite, truncate, delete, or rename it until Close runs.
func lockScriptFile(path string) (io.Closer, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, fmt.Errorf("lock script %s: %w", path, err)
	}
	handle, err := windows.CreateFile(
		name,
		windows.GENERIC_READ,
		windows.FILE_SHARE_READ,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	if err != nil {
		return nil, fmt.Errorf("lock script %s: %w", path, err)
	}
	return scriptFileLock{handle: handle}, nil
}

type scriptFileLock struct {
	handle windows.Handle
}

func (l scriptFileLock) Close() error {
	return windows.CloseHandle(l.handle)
}
