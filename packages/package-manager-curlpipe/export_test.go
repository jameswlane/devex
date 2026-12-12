package main

// SetTargetOS overrides the OS checked by script execution and binary lookup
// helpers, returning a cleanup that restores the previous value.
func SetTargetOS(goos string) func() {
	previous := targetOS
	targetOS = goos
	return func() { targetOS = previous }
}
