package utils

import "os"

// RequiredDependenciesHintWith exposes requiredDependenciesHint to the external test package.
var RequiredDependenciesHintWith = requiredDependenciesHint

var RequiredDependenciesForOS = requiredDependencies

// RestoreContent exposes restoreContent with an identity snapshot of path, as
// the hook scope guard takes it before a hook runs.
func RestoreContent(path string, data []byte, snapshot func() error) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	id := identityOf(path, info)
	if err := snapshot(); err != nil {
		return err
	}
	return restoreContent(path, data, info.Mode(), ownershipOf(info), id)
}
