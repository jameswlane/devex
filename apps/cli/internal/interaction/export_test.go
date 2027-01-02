package interaction

import "os"

// SetTerminalFileCheckForTest replaces the terminal check used by HasTerminal.
func SetTerminalFileCheckForTest(check func(*os.File) bool) func() {
	previous := isTerminalFile
	isTerminalFile = check
	return func() { isTerminalFile = previous }
}
