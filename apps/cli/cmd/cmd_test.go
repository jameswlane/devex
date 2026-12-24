package main_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	_ "modernc.org/sqlite"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	devex "github.com/jameswlane/devex/apps/cli/cmd"
	"github.com/jameswlane/devex/apps/cli/internal/datastore"
	"github.com/jameswlane/devex/apps/cli/internal/datastore/repository"
	"github.com/jameswlane/devex/apps/cli/internal/errors"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var _ = Describe("Main", func() {
	Context("handleError", func() {
		var originalExit func(int)
		var exitCalled bool

		BeforeEach(func() {
			originalExit = devex.Exit
			exitCalled = false
			devex.Exit = func(code int) {
				exitCalled = true
			}
		})

		AfterEach(func() {
			devex.Exit = originalExit // Restore the original Exit function
		})

		It("logs and exits on invalid input error", func() {
			Expect(func() {
				devex.HandleErrorForTest("test", errors.ErrInvalidInput)
			}).ToNot(Panic())
			Expect(exitCalled).To(BeTrue())
		})

		It("preserves a plugin process exit code at the CLI boundary", func() {
			if runtime.GOOS == "windows" {
				Skip("requires a POSIX shell")
			}
			childError := exec.CommandContext(context.Background(), "sh", "-c", "exit 23").Run()
			Expect(childError).To(HaveOccurred())
			code := 0
			devex.Exit = func(value int) { code = value }
			devex.HandleErrorForTest("plugin", childError)
			Expect(code).To(Equal(23))
		})

		It("logs and exits on unexpected error", func() {
			Expect(func() {
				devex.HandleErrorForTest("test", errors.New("unexpected error"))
			}).ToNot(Panic())
			Expect(exitCalled).To(BeTrue())
		})
	})

	Context("CLI error execution", func() {
		It("prints the error message exactly once on stderr and exits nonzero for unknown commands", func() {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()

			goBin, goEnv := isolatedGoRunEnv(GinkgoT().TempDir())
			cmd := exec.CommandContext(ctx, goBin, "run", ".", "notacommand")
			cmd.Dir = "."
			cmd.Env = goEnv
			var stderr bytes.Buffer
			cmd.Stderr = &stderr

			err := cmd.Run()
			Expect(err).To(HaveOccurred())

			stderrOutput := stderr.String()
			Expect(strings.Count(stderrOutput, "Error:")).To(Equal(1), stderrOutput)
			Expect(stderrOutput).To(ContainSubstring(`unknown command "notacommand" for "devex"`))
			Expect(stderrOutput).To(ContainSubstring("Run 'devex --help' for usage."))
			Expect(stderrOutput).NotTo(ContainSubstring("Error executing root command"))
		})
	})
})

// isolatedGoRunEnv returns the parent's go binary and an environment for `go run`
// with a temporary HOME and no debug variables, keeping the parent's Go cache locations.
func isolatedGoRunEnv(home string) (string, []string) {
	out, err := exec.CommandContext(context.Background(), "go", "env", "GOROOT", "GOPATH", "GOCACHE", "GOMODCACHE").Output()
	Expect(err).ToNot(HaveOccurred(), "failed to read go env")
	values := strings.Split(strings.TrimSpace(string(out)), "\n")
	Expect(values).To(HaveLen(4))
	for i := range values {
		values[i] = strings.TrimSpace(values[i])
	}

	overrides := map[string]string{
		"DEVEX_OFFLINE":              "true",
		"DEVEX_DISABLE_UPDATE_CHECK": "true",
		"GOPATH":                     values[1],
		"GOCACHE":                    values[2],
		"GOMODCACHE":                 values[3],
	}
	for _, kv := range testhelper.ProfileEnv(home) {
		key, value, _ := strings.Cut(kv, "=")
		overrides[key] = value
	}
	excluded := map[string]bool{"DEBUG": true, "DEVEX_DEBUG": true, "DEVEX_VERBOSE": true}

	env := make([]string, 0, len(os.Environ())+len(overrides))
	for _, kv := range os.Environ() {
		key, _, _ := strings.Cut(kv, "=")
		upper := strings.ToUpper(key)
		if _, overridden := overrides[upper]; overridden || excluded[upper] {
			continue
		}
		env = append(env, kv)
	}
	for key, value := range overrides {
		env = append(env, key+"="+value)
	}
	return filepath.Join(values[0], "bin", "go"), env
}

// goBuildEnv gives `go build` the parent's per-user directories. Go keeps
// telemetry counters under APPDATA on Windows, and the uploader it starts in the
// background would otherwise keep changing them inside the spec's isolated home.
func goBuildEnv(env []string) []string {
	return append(slices.Clone(env), "APPDATA="+os.Getenv("APPDATA"), "LOCALAPPDATA="+os.Getenv("LOCALAPPDATA"))
}

var _ = Describe("CLI startup regression coverage", Ordered, func() {
	var binary string

	BeforeAll(func(ctx SpecContext) {
		goBin, env := isolatedGoRunEnv(GinkgoT().TempDir())
		binary = testhelper.Executable(GinkgoT().TempDir(), "devex")
		build := exec.CommandContext(ctx, goBin, "build", "-o", binary, "main.go")
		build.Env = goBuildEnv(env)
		output, err := build.CombinedOutput()
		Expect(err).NotTo(HaveOccurred(), string(output))
	})

	It("leaves files in the old ~/.devex directory alone when a command writes state (#1180)", func(ctx SpecContext) {
		if sdk.NewPrivilegeResolver().Elevated {
			Skip("elevated processes resolve the invoking account's home instead of the spec's")
		}
		home := GinkgoT().TempDir()
		_, env := isolatedGoRunEnv(home)
		old := filepath.Join(home, ".devex")
		app := filepath.Join(old, "config", "applications", "development", "git.yaml")
		Expect(os.MkdirAll(filepath.Dir(app), 0700)).To(Succeed())
		Expect(os.WriteFile(app, []byte("name: git\n"), 0600)).To(Succeed())
		cmd := exec.CommandContext(ctx, binary, "status", "--dry-run=false")
		cmd.Env = append(env, "DEVEX_OFFLINE=true", "DEVEX_DISABLE_UPDATE_CHECK=true")
		output, err := cmd.CombinedOutput()
		Expect(err).NotTo(HaveOccurred(), string(output))
		dirs := sdk.ResolvePathsFor(runtime.GOOS, home, func(string) string { return "" })
		Expect(filepath.Join(dirs.State, "datastore.db")).To(BeAnExistingFile(), "status must take the writing startup path")
		Expect(os.ReadFile(app)).To(Equal([]byte("name: git\n")))
		Expect(os.ReadDir(old)).To(HaveLen(1), "startup must not write to the old directory")
	})

	It("previews tracked applications without mutating the datastore", func(ctx SpecContext) {
		home := GinkgoT().TempDir()
		_, env := isolatedGoRunEnv(home)
		state := filepath.Join(home, ".local", "state", "devex")
		if runtime.GOOS == "windows" {
			state = filepath.Join(home, "AppData", "Local", "DevEx")
		}
		Expect(os.MkdirAll(state, 0700)).To(Succeed())
		path := filepath.Join(state, "datastore.db")
		db, err := datastore.NewSQLiteContext(ctx, path)
		Expect(err).NotTo(HaveOccurred())
		repo := repository.NewRepository(db)
		Expect(repo.AddApp("tracked-editor")).To(Succeed())
		definition, err := json.Marshal(types.CrossPlatformApp{Name: "tracked-editor", Install: []types.InstallOption{{Provider: "apt", Config: map[string]any{"packages": []string{"tracked-package"}}}}})
		Expect(err).NotTo(HaveOccurred())
		Expect(repo.Set("installed-app-definition:tracked-editor", string(definition))).To(Succeed())
		Expect(db.Close()).To(Succeed())
		before, err := os.ReadFile(path)
		Expect(err).NotTo(HaveOccurred())
		preview := exec.CommandContext(ctx, binary, "uninstall", "--all", "--dry-run")
		preview.Env = append(env, "DEVEX_OFFLINE=true", "DEVEX_DISABLE_UPDATE_CHECK=true", "DEVEX_STATE_DIR="+state)
		missing, err := preview.CombinedOutput()
		Expect(err).To(HaveOccurred())
		Expect(string(missing)).To(ContainSubstring("devex plugin update package-manager-apt"))
		Expect(string(missing)).NotTo(ContainSubstring("Would uninstall tracked-editor"))
		Expect(os.ReadFile(path)).To(Equal(before))
		_, err = testhelper.SeedProviderIndex(preview.Env)
		Expect(err).NotTo(HaveOccurred())
		for _, args := range [][]string{{"uninstall", "--all", "--dry-run"}, {"uninstall", "--app", "tracked-editor", "--dry-run"}} {
			cmd := exec.CommandContext(ctx, binary, args...)
			cmd.Env = append(env, "DEVEX_OFFLINE=true", "DEVEX_DISABLE_UPDATE_CHECK=true", "DEVEX_STATE_DIR="+state)
			output, err := cmd.CombinedOutput()
			Expect(err).NotTo(HaveOccurred(), string(output))
			Expect(string(output)).To(And(ContainSubstring("tracked-editor"), ContainSubstring("tracked-package")))
			Expect(string(output)).NotTo(ContainSubstring("No applications are currently installed"))
			Expect(os.ReadFile(path)).To(Equal(before))
		}
	})
})

var _ = Describe("Runtime registry catalog", func() {
	It("uses the registry for filtered JSON listings and explicit install resolution", func(ctx SpecContext) {
		// A registry-only application in the registry's snake_case schema; the
		// bundled applications stay in the catalog alongside it.
		fixture := []byte(`{"items":[{"name":"registry-only","description":"Only in the registry","category":"Dependency","default":false,"desktopEnvironments":[],"platforms":{"install":[{"provider":"apt","platforms":["linux"],"apt":{"packages":["registry-only"],"options":{"uninstall_command":"registry-only"}}},{"provider":"brew","platforms":["macos"],"brew":{"packages":["registry-only"],"options":{"uninstall_command":"registry-only"}}},{"provider":"winget","platforms":["windows"],"winget":{"packages":["registry-only"],"options":{"uninstall_command":"registry-only"}}}]}}],"pagination":{"total":1,"count":1,"limit":100,"offset":0,"page":1,"totalPages":1,"hasNext":false,"hasPrevious":false}}`)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(fixture) }))
		defer server.Close()
		home := GinkgoT().TempDir()
		goBin, env := isolatedGoRunEnv(home)
		// This test opts into its local httptest registry explicitly.
		for i, entry := range env {
			if strings.HasPrefix(entry, "DEVEX_OFFLINE=") {
				env[i] = "DEVEX_OFFLINE=false"
			}
		}
		env = append(env, "DEVEX_PLUGIN_REGISTRY_URL="+server.URL, "DEVEX_CACHE_DIR="+filepath.Join(home, "cache"), "DEVEX_DATA_DIR="+filepath.Join(home, "data"), "DEVEX_CONFIG_DIR="+filepath.Join(home, "config"))
		binary := testhelper.Executable(GinkgoT().TempDir(), "devex")
		build := exec.CommandContext(ctx, goBin, "build", "-o", binary, "main.go")
		build.Env = goBuildEnv(env)
		output, err := build.CombinedOutput()
		Expect(err).NotTo(HaveOccurred(), string(output))
		list := exec.CommandContext(ctx, binary, "list", "available", "--search", "registry-only", "--category", "Dependency", "--format", "json", "--skip-plugin-download")
		list.Env = env
		var stderr bytes.Buffer
		list.Stderr = &stderr
		output, err = list.Output()
		Expect(err).NotTo(HaveOccurred(), stderr.String())
		Expect(json.Valid(output)).To(BeTrue(), string(output))
		Expect(string(output)).To(ContainSubstring("registry-only"))
		Expect(stderr.String()).NotTo(ContainSubstring("Application catalog:"))
		verboseList := exec.CommandContext(ctx, binary, "list", "available", "--format", "json", "--skip-plugin-download", "--verbose")
		verboseList.Env = env
		stderr.Reset()
		verboseList.Stderr = &stderr
		output, err = verboseList.Output()
		Expect(err).NotTo(HaveOccurred(), stderr.String())
		Expect(json.Valid(output)).To(BeTrue())
		Expect(stderr.String()).To(ContainSubstring("Application catalog: cache"))
		Expect(stderr.String()).To(ContainSubstring(server.URL))
		Expect(stderr.String()).To(ContainSubstring("cache age:"))
		install := exec.CommandContext(ctx, binary, "install", "registry-only", "--dry-run", "--offline")
		install.Env = env
		output, err = install.CombinedOutput()
		Expect(err).NotTo(HaveOccurred(), string(output))
		Expect(string(output)).To(ContainSubstring("registry-only"))
		Expect(string(output)).NotTo(ContainSubstring("Application catalog:"))
		// Force a stale snapshot and verify its offline fallback reason.
		entries, err := os.ReadDir(filepath.Join(home, "cache"))
		Expect(err).NotTo(HaveOccurred())
		for _, entry := range entries {
			path := filepath.Join(home, "cache", entry.Name())
			data, err := os.ReadFile(path)
			Expect(err).NotTo(HaveOccurred())
			var snapshot map[string]any
			Expect(json.Unmarshal(data, &snapshot)).To(Succeed())
			snapshot["Checked"] = time.Now().Add(-2 * time.Hour).Format(time.RFC3339Nano)
			data, err = json.Marshal(snapshot)
			Expect(err).NotTo(HaveOccurred())
			Expect(os.WriteFile(path, data, 0600)).To(Succeed())
		}
		stale := exec.CommandContext(ctx, binary, "list", "available", "--offline", "--skip-plugin-download")
		stale.Env = env
		output, err = stale.CombinedOutput()
		Expect(err).NotTo(HaveOccurred(), string(output))
		Expect(string(output)).To(ContainSubstring("Application catalog: cache (stale)"))
		Expect(string(output)).To(ContainSubstring("offline mode enabled"))
		Expect(os.RemoveAll(filepath.Join(home, "cache"))).To(Succeed())
		fallback := exec.CommandContext(ctx, binary, "list", "available", "--offline", "--skip-plugin-download")
		fallback.Env = env
		output, err = fallback.CombinedOutput()
		Expect(err).NotTo(HaveOccurred(), string(output))
		Expect(string(output)).To(ContainSubstring("Application catalog: bundled"))
		Expect(string(output)).To(ContainSubstring("offline mode enabled"))
	}, SpecTimeout(30*time.Second))
	It("does not request the catalog for installed listings, status, configuration, version, or help", func(ctx SpecContext) {
		var hits atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1); w.WriteHeader(503) }))
		defer server.Close()
		home := GinkgoT().TempDir()
		goBin, env := isolatedGoRunEnv(home)
		for i, entry := range env {
			if strings.HasPrefix(entry, "DEVEX_OFFLINE=") {
				env[i] = "DEVEX_OFFLINE=false"
			}
		}
		env = append(env, "DEVEX_PLUGIN_REGISTRY_URL="+server.URL, "DEVEX_CACHE_DIR="+filepath.Join(home, "cache"), "DEVEX_DATA_DIR="+filepath.Join(home, "data"), "DEVEX_CONFIG_DIR="+filepath.Join(home, "config"))
		binary := testhelper.Executable(GinkgoT().TempDir(), "devex")
		build := exec.CommandContext(ctx, goBin, "build", "-o", binary, "main.go")
		build.Env = goBuildEnv(env)
		output, err := build.CombinedOutput()
		Expect(err).NotTo(HaveOccurred(), string(output))
		for _, args := range [][]string{
			{"list", "installed", "--skip-plugin-download"},
			{"status", "--skip-plugin-download"},
			{"config", "show", "--skip-plugin-download"},
			{"--version"}, {"--help"}, {"help", "install"}, {"install", "--help"}, {"setup", "--help"},
		} {
			command := exec.CommandContext(ctx, binary, args...)
			command.Env = env
			output, err = command.CombinedOutput()
			Expect(err).NotTo(HaveOccurred(), "args=%v output=%s", args, output)
			Expect(hits.Load()).To(BeZero(), "args=%v", args)
			Expect(string(output)).NotTo(ContainSubstring("Application catalog:"))
		}
	}, SpecTimeout(30*time.Second))

	It("makes no registry requests for undo or status with a populated catalog and a partial cache (#940)", func(ctx SpecContext) {
		var hits atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1); w.WriteHeader(503) }))
		defer server.Close()
		home := GinkgoT().TempDir()
		goBin, env := isolatedGoRunEnv(home)
		for i, entry := range env {
			if strings.HasPrefix(entry, "DEVEX_OFFLINE=") {
				env[i] = "DEVEX_OFFLINE=false"
			}
		}
		env = append(env, "DEVEX_PLUGIN_REGISTRY_URL="+server.URL, "DEVEX_CACHE_DIR="+filepath.Join(home, "cache"), "DEVEX_DATA_DIR="+filepath.Join(home, "data"), "DEVEX_CONFIG_DIR="+filepath.Join(home, "config"), "DEVEX_NO_UPDATE_CHECK=1")
		binary := testhelper.Executable(GinkgoT().TempDir(), "devex")
		build := exec.CommandContext(ctx, goBin, "build", "-o", binary, "main.go")
		build.Env = goBuildEnv(env)
		output, err := build.CombinedOutput()
		Expect(err).NotTo(HaveOccurred(), string(output))
		// A user catalog naming plugin providers makes startup validation look
		// providers up.
		shipped, err := os.ReadFile(filepath.Join("..", "config", "applications", "development", "git.yaml"))
		Expect(err).NotTo(HaveOccurred())
		catalogDir := filepath.Join(home, "config", "config", "applications")
		Expect(os.MkdirAll(catalogDir, 0o750)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(catalogDir, "git.yaml"), shipped, 0o600)).To(Succeed())
		for _, name := range []string{"typescript.yaml"} {
			data, err := os.ReadFile(filepath.Join("..", "config", "applications", "development", name))
			Expect(err).NotTo(HaveOccurred())
			Expect(os.WriteFile(filepath.Join(catalogDir, name), data, 0o600)).To(Succeed())
		}
		// A stale registry index cache that lists apt but not mise, which the
		// catalog uses: unverified, not invalid, for local-only commands.
		cachePath, err := testhelper.SeedProviderIndex(env)
		Expect(err).NotTo(HaveOccurred())
		var cached sdk.PluginRegistry
		data, err := os.ReadFile(cachePath)
		Expect(err).NotTo(HaveOccurred())
		Expect(json.Unmarshal(data, &cached)).To(Succeed())
		Expect(cached.Plugins).To(HaveKey("package-manager-apt"))
		Expect(cached.Plugins).To(HaveKey("package-manager-mise"))
		cached.Plugins = map[string]sdk.PluginMetadata{"package-manager-apt": cached.Plugins["package-manager-apt"]}
		cached.LastUpdated = time.Now().Add(-48 * time.Hour)
		data, err = json.Marshal(cached)
		Expect(err).NotTo(HaveOccurred())
		Expect(os.WriteFile(cachePath, data, 0o600)).To(Succeed())
		for _, args := range [][]string{{"undo", "--list"}, {"status"}, {"status", "--all"}} {
			command := exec.CommandContext(ctx, binary, args...)
			command.Env = env
			output, err = command.CombinedOutput()
			Expect(err).NotTo(HaveOccurred(), "args=%v output=%s", args, output)
			Expect(hits.Load()).To(BeZero(), "args=%v output=%s", args, output)
		}
	}, SpecTimeout(60*time.Second))

})

var _ = Describe("Runtime logging CLI output", func() {
	DescribeTable("preserves JSON stdout with logging flags", func(flags []string) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		goBin, goEnv := isolatedGoRunEnv(GinkgoT().TempDir())
		args := append([]string{"run", ".", "platform", "--format", "json"}, flags...)
		cmd := exec.CommandContext(ctx, goBin, args...)
		cmd.Env = goEnv
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		Expect(cmd.Run()).To(Succeed(), stderr.String())
		Expect(json.Valid(stdout.Bytes())).To(BeTrue(), stdout.String())
	},
		Entry("debug", []string{"--log-level", "debug"}),
		Entry("quiet overrides verbose", []string{"--quiet", "--verbose"}),
	)
	It("keeps invalid log-level errors actionable in quiet mode", func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		goBin, goEnv := isolatedGoRunEnv(GinkgoT().TempDir())
		cmd := exec.CommandContext(ctx, goBin, "run", ".", "paths", "--quiet", "--log-level", "invalid")
		cmd.Env = goEnv
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		Expect(cmd.Run()).NotTo(Succeed())
		Expect(stdout.String()).To(BeEmpty())
		Expect(stderr.String()).To(ContainSubstring("invalid log-level"))
	})
})
