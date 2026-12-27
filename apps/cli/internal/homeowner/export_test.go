package homeowner

// SetRuntimeDirBaseForTest overrides the base directory checked for
// XDG_RUNTIME_DIR when switching users and returns a restore function.
func SetRuntimeDirBaseForTest(base string) func() {
	previous := runtimeDirBase
	runtimeDirBase = base
	return func() { runtimeDirBase = previous }
}
