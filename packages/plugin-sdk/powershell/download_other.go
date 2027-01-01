//go:build !windows

package powershell

// Downloaded reports false on platforms without Windows zone identifiers.
func Downloaded(string) (bool, error) { return false, nil }
