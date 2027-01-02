package winprereq

import "io"

// GitForTest is a Git that looks up commands with lookPath and then in dirs.
func GitForTest(lookPath func(file string) (string, error), dirs func() []string) *Git {
	return &Git{lookPath: lookPath, dirs: dirs}
}

func UseGitTerminal() func() {
	previous := gitTerminal
	gitTerminal = func(io.Writer) bool { return true }
	return func() { gitTerminal = previous }
}

var InstallResult = installResult
