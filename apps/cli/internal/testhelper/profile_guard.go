package testhelper

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/onsi/ginkgo/v2"
)

// GuardProfile detects specs that write outside their isolated profile. Call it
// once per test process before RunSpecs, after resolving the temporary directory.
func GuardProfile(t *testing.T) {
	t.Helper()
	// Builds in specs must still find the developer's Go caches after HOME changes.
	out, err := exec.CommandContext(t.Context(), "go", "env", "-json", "GOPATH", "GOCACHE", "GOMODCACHE").Output()
	if err != nil {
		t.Fatalf("read go env: %v", err)
	}
	var env map[string]string
	if err := json.Unmarshal(out, &env); err != nil {
		t.Fatal(err)
	}

	root, err := os.MkdirTemp("", "devex-profile-guard-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	for key, value := range env {
		setProcessEnv(t, key, value)
	}
	for _, entry := range ProfileEnv(root) {
		key, _, _ := strings.Cut(entry, "=")
		dir := filepath.Join(root, key)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		setProcessEnv(t, key, dir)
	}

	// Cleanups run last in, first out. Registering the check before the spec's
	// own cleanups catches their writes and lets them close files first, which
	// Windows needs before it can delete them.
	ginkgo.BeforeEach(func() {
		ginkgo.DeferCleanup(func() {
			writes, err := profileWrites(root)
			if err != nil {
				ginkgo.Fail(fmt.Sprintf("scan profile guard: %v", err))
			}
			if len(writes) > 0 {
				// Clear the findings before failing so later specs aren't blamed.
				for _, path := range writes {
					_ = os.RemoveAll(filepath.Join(root, path))
				}
				ginkgo.Fail("unexpected writes to the inherited profile:\n" + strings.Join(writes, "\n"))
			}
		})
	})
}

// setProcessEnv is t.Setenv for suites that call t.Parallel, which forbids it.
// It restores the value for the plain Test functions that run after the suite.
func setProcessEnv(t *testing.T, key, value string) {
	t.Helper()
	previous, existed := os.LookupEnv(key)
	if err := os.Setenv(key, value); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if existed {
			_ = os.Setenv(key, previous)
		} else {
			_ = os.Unsetenv(key)
		}
	})
}

func profileWrites(root string) ([]string, error) {
	// Only skip these tools at their own profile locations. A plugin named
	// mise or go inside a DevEx directory must still trip the guard.
	ignored := []string{
		// Go telemetry under os.UserConfigDir on Unix, macOS and Windows.
		"XDG_CONFIG_HOME/go", "HOME/.config/go", "HOME/Library/Application Support/go", "APPDATA/go",
		// mise shims can initialize their own configuration, data, state and cache.
		"XDG_CONFIG_HOME/mise", "XDG_DATA_HOME/mise", "XDG_STATE_HOME/mise", "XDG_CACHE_HOME/mise",
		"HOME/.config/mise", "HOME/.local/share/mise", "HOME/.local/state/mise", "HOME/.cache/mise",
		"APPDATA/mise", "LOCALAPPDATA/mise",
		// PowerShell caches during Windows platform detection.
		"APPDATA/Microsoft", "LOCALAPPDATA/Microsoft",
	}
	var writes []string
	err := fs.WalkDir(os.DirFS(root), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if !strings.Contains(path, "/") { // The canary and its pre-created roots.
				return nil
			}
			for _, tool := range ignored {
				if path == tool {
					return fs.SkipDir
				}
				if strings.HasPrefix(tool, path+"/") {
					return nil // An empty parent is harmless, but inspect its children.
				}
			}
		}
		writes = append(writes, path)
		return nil
	})
	return writes, err
}
