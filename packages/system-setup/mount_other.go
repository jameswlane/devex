//go:build !darwin

package main

import "fmt"

// mountPoint is only needed for Spotlight, which exists on macOS only.
func mountPoint(path string) (string, error) {
	return "", fmt.Errorf("finding the volume of %s is only supported on macOS", path)
}
