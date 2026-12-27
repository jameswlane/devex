package testhelper

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// ProfileEnv returns environment entries that point every per-user directory
// root at home: HOME for Unix, plus USERPROFILE, APPDATA and LOCALAPPDATA,
// which Windows uses instead of HOME and XDG_*. It also blanks inherited XDG and
// DevEx directory overrides, which take precedence over HOME. Append them to a
// child process environment so specs never touch the real user profile.
func ProfileEnv(home string) []string {
	return []string{
		"HOME=" + home,
		"USERPROFILE=" + home,
		"APPDATA=" + filepath.Join(home, "AppData", "Roaming"),
		"LOCALAPPDATA=" + filepath.Join(home, "AppData", "Local"),
		"XDG_CONFIG_HOME=", "DEVEX_CONFIG_DIR=",
		"XDG_DATA_HOME=", "DEVEX_DATA_DIR=",
		"XDG_STATE_HOME=", "DEVEX_STATE_DIR=",
		"XDG_CACHE_HOME=", "DEVEX_CACHE_DIR=",
	}
}

// SetProfileEnv points the test process's per-user directory environment
// variables at home using tb.Setenv, so specs never touch the real user profile
// on Unix or Windows.
func SetProfileEnv(tb interface{ Setenv(key, value string) }, home string) {
	for _, entry := range ProfileEnv(home) {
		key, value, ok := strings.Cut(entry, "=")
		if ok {
			tb.Setenv(key, value)
		}
	}
}

// ApplyProfileEnv sets the ProfileEnv variables directly with os.Setenv (for
// TestMain hooks where testing.TB is unavailable).
func ApplyProfileEnv(home string) {
	for _, entry := range ProfileEnv(home) {
		key, value, ok := strings.Cut(entry, "=")
		if ok {
			_ = os.Setenv(key, value)
		}
	}
}

// ClearTemplateInputs removes inherited template answers for the current spec.
func ClearTemplateInputs(tb interface {
	Setenv(key, value string)
	Fatalf(format string, args ...any)
}) {
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		// Environment lookups on Windows are case-insensitive.
		if runtime.GOOS == "windows" {
			key = strings.ToUpper(key)
		}
		if !strings.HasPrefix(key, "DEVEX_INPUT_") {
			continue
		}
		// Register restoration first. ResolveInputs uses LookupEnv, so even
		// an empty value would override the template default.
		tb.Setenv(key, "")
		if err := os.Unsetenv(key); err != nil {
			tb.Fatalf("unset %s: %v", key, err)
		}
	}
}
