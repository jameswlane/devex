package main

// HandleErrorForTest exercises the process exit boundary from the external BDD suite.
var (
	HandleErrorForTest = handleError
	MainForTest        = main
)

// SetHandBackForTest replaces the home ownership hand-back hook for specs and
// returns a restore function.
func SetHandBackForTest(fn func() error) func() {
	previous := handBackHome
	handBackHome = fn
	return func() { handBackHome = previous }
}
