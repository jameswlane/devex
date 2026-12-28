package main

// SetTargetOS overrides the OS checked by script execution and binary lookup
// helpers, returning a cleanup that restores the previous value.
func SetTargetOS(goos string) func() {
	previous := targetOS
	targetOS = goos
	return func() { targetOS = previous }
}

// SetUserPath replaces the saved Windows user PATH reader, returning a cleanup
// that restores it.
func SetUserPath(read func() (string, error)) func() {
	previous := readUserPath
	readUserPath = read
	return func() { readUserPath = previous }
}

// UserPathRecord returns the file that lists the PATH entries item added.
var UserPathRecord = userPathRecord
