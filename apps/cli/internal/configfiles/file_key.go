package configfiles

import (
	"path/filepath"
	"runtime"
	"strings"
)

// FileKey identifies a destination, so that two spellings of it compare equal.
func FileKey(path string) string {
	if expanded, err := Expand(path); err == nil {
		path = expanded
	}
	path = filepath.Clean(path)
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		return strings.ToLower(path)
	}
	return path
}
