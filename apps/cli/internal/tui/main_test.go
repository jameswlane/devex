package tui

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
)

var hostBuildEnv []string

// TestMain isolates the whole test binary, including plain `go test` functions
// that don't run the Ginkgo suite hooks: installs record audit events, and the
// state path otherwise resolves to the real user's home. When
// DEVEX_TEST_ARG_PRINTER_FILE is set, the test binary acts as a portable
// stand-in executable that records and prints its exact argv.
func TestMain(m *testing.M) {
	if logFile := os.Getenv("DEVEX_TEST_ARG_PRINTER_FILE"); logFile != "" {
		runArgPrinter(logFile)
		return
	}
	hostBuildEnv = append([]string(nil), os.Environ()...)
	dir, err := os.MkdirTemp("", "devex-tui-test-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	testhelper.ApplyProfileEnv(dir)
	_ = os.Setenv("XDG_STATE_HOME", filepath.Join(dir, "state"))
	_ = os.Setenv("DEVEX_STATE_DIR", "")
	viper.Set(state.DBPathConfigKey, filepath.Join(dir, "state.db"))
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

func runArgPrinter(logFile string) {
	args := os.Args[1:]
	line, err := json.Marshal(args)
	if err == nil {
		fmt.Println(string(line))
		if root, rootErr := os.OpenRoot(filepath.Dir(logFile)); rootErr == nil {
			f, openErr := root.OpenFile(filepath.Base(logFile), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
			if openErr == nil {
				_, _ = f.Write(append(line, '\n'))
				_ = f.Close()
			}
			_ = root.Close()
		}
	}
	if os.Getenv("DEVEX_TEST_DOCKER_MISSING") == "1" && len(args) >= 2 && args[0] == "container" && args[1] == "inspect" {
		fmt.Fprintln(os.Stderr, "Error: No such container")
		os.Exit(1)
	}
	if codeStr := os.Getenv("DEVEX_TEST_ARG_PRINTER_EXIT"); codeStr != "" {
		if code, convErr := strconv.Atoi(codeStr); convErr == nil {
			os.Exit(code)
		}
	}
	os.Exit(0)
}
