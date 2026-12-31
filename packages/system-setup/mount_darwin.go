//go:build darwin

package main

import (
	"fmt"
	"syscall"
)

// mountPoint returns the mount point of the volume that holds path.
func mountPoint(path string) (string, error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(path, &stat); err != nil {
		return "", err
	}
	name := make([]byte, 0, len(stat.Mntonname))
	for _, c := range stat.Mntonname {
		if c == 0 {
			break
		}
		name = append(name, byte(c)) //nolint:gosec // G115: macOS stores the bytes of the path as int8
	}
	if len(name) == 0 {
		return "", fmt.Errorf("statfs returned no mount point for %s", path)
	}
	return string(name), nil
}
