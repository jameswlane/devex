package winprereq

// GitForTest is a Git that looks up commands with lookPath and then in dirs.
func GitForTest(lookPath func(file string) (string, error), dirs func() []string) *Git {
	return &Git{lookPath: lookPath, dirs: dirs}
}

var InstallResult = installResult
