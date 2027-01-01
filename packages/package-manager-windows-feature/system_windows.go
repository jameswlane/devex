package main

import "golang.org/x/sys/windows"

// systemDirectory asks Windows, because an administrator's terminal can have
// inherited another SystemRoot from an ordinary program.
func systemDirectory() string {
	directory, err := windows.GetSystemDirectory()
	if err != nil {
		return `C:\Windows\System32`
	}
	return directory
}
