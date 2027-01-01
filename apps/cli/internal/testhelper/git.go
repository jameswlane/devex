package testhelper

// GitArgs returns the arguments of a git command that a spec runs in the
// temporary repository dir. A commit otherwise starts git's maintenance in the
// background, which can still write to dir while the spec deletes it.
func GitArgs(dir string, args ...string) []string {
	return append([]string{"-C", dir, "-c", "maintenance.auto=false"}, args...)
}
