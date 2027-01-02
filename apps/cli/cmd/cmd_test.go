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
		It("prints the error message exactly once on stderr and exits nonzero for unknown commands", func(ctx SpecContext) {
			cmd := cliCommand(ctx, "notacommand")
			_, cmd.Env = isolatedGoRunEnv(GinkgoT().TempDir())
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

// cliCommand runs the CLI built for this suite.
func cliCommand(ctx context.Context, args ...string) *exec.Cmd {
	GinkgoHelper()
	cmd := exec.CommandContext(ctx, "/devex")
	cmd.Path = devex.CLIBinary()
	cmd.Args = append(cmd.Args, args...)
	return cmd
}

var _ = Describe("CLI startup regression coverage", func() {
	It("leaves files in the old ~/.devex directory alone when a command writes state (#1180)", func(ctx SpecContext) {
		if sdk.NewPrivilegeResolver().Elevated {
			Skip("elevated processes resolve the invoking account's home instead of the spec's")
		}
		home := GinkgoT().TempDir()
		binary := devex.CLIBinary()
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
		binary := devex.CLIBinary()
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
		_, env := isolatedGoRunEnv(home)
		// This test opts into its local httptest registry explicitly.
		for i, entry := range env {
			if strings.HasPrefix(entry, "DEVEX_OFFLINE=") {
				env[i] = "DEVEX_OFFLINE=false"
			}
		}
		env = append(env, "DEVEX_PLUGIN_REGISTRY_URL="+server.URL, "DEVEX_CACHE_DIR="+filepath.Join(home, "cache"), "DEVEX_DATA_DIR="+filepath.Join(home, "data"), "DEVEX_CONFIG_DIR="+filepath.Join(home, "config"))
		binary := devex.CLIBinary()
		list := exec.CommandContext(ctx, binary, "list", "available", "--search", "registry-only", "--category", "Dependency", "--format", "json", "--skip-plugin-download")
		list.Env = env
		var stderr bytes.Buffer
		list.Stderr = &stderr
		output, err := list.Output()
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
		output, _ = install.CombinedOutput()
		want := 0
		if runtime.GOOS == "windows" && sdk.NewPrivilegeResolver().Elevated {
			// winget installs at the user scope, so this app needs a regular terminal.
			want = 3
		}
		Expect(install.ProcessState.ExitCode()).To(Equal(want), string(output))
		Expect(string(output)).To(ContainSubstring("Would install registry-only"))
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
	})
	It("does not request the catalog for installed listings, status, configuration, version, or help", func(ctx SpecContext) {
		var hits atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1); w.WriteHeader(503) }))
		defer server.Close()
		home := GinkgoT().TempDir()
		_, env := isolatedGoRunEnv(home)
		for i, entry := range env {
			if strings.HasPrefix(entry, "DEVEX_OFFLINE=") {
				env[i] = "DEVEX_OFFLINE=false"
			}
		}
		env = append(env, "DEVEX_PLUGIN_REGISTRY_URL="+server.URL, "DEVEX_CACHE_DIR="+filepath.Join(home, "cache"), "DEVEX_DATA_DIR="+filepath.Join(home, "data"), "DEVEX_CONFIG_DIR="+filepath.Join(home, "config"))
		binary := devex.CLIBinary()
		for _, args := range [][]string{
			{"list", "installed", "--skip-plugin-download"},
			{"status", "--skip-plugin-download"},
			{"config", "show", "--skip-plugin-download"},
			{"--version"}, {"--help"}, {"help", "install"}, {"install", "--help"}, {"setup", "--help"},
		} {
			command := exec.CommandContext(ctx, binary, args...)
			command.Env = env
			output, err := command.CombinedOutput()
			Expect(err).NotTo(HaveOccurred(), "args=%v output=%s", args, output)
			Expect(hits.Load()).To(BeZero(), "args=%v", args)
			Expect(string(output)).NotTo(ContainSubstring("Application catalog:"))
		}
	})

	It("makes no registry requests for undo or status with a populated catalog and a partial cache (#940)", func(ctx SpecContext) {
		var hits atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1); w.WriteHeader(503) }))
		defer server.Close()
		home := GinkgoT().TempDir()
		_, env := isolatedGoRunEnv(home)
		for i, entry := range env {
			if strings.HasPrefix(entry, "DEVEX_OFFLINE=") {
				env[i] = "DEVEX_OFFLINE=false"
			}
		}
		env = append(env, "DEVEX_PLUGIN_REGISTRY_URL="+server.URL, "DEVEX_CACHE_DIR="+filepath.Join(home, "cache"), "DEVEX_DATA_DIR="+filepath.Join(home, "data"), "DEVEX_CONFIG_DIR="+filepath.Join(home, "config"), "DEVEX_NO_UPDATE_CHECK=1")
		binary := devex.CLIBinary()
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
			output, err := command.CombinedOutput()
			Expect(err).NotTo(HaveOccurred(), "args=%v output=%s", args, output)
			Expect(hits.Load()).To(BeZero(), "args=%v output=%s", args, output)
		}
	})

})

var _ = Describe("Runtime logging CLI output", func() {
	DescribeTable("preserves JSON stdout with logging flags", func(ctx SpecContext, flags []string) {
		cmd := cliCommand(ctx, append([]string{"platform", "--format", "json"}, flags...)...)
		_, cmd.Env = isolatedGoRunEnv(GinkgoT().TempDir())
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		Expect(cmd.Run()).To(Succeed(), stderr.String())
		Expect(json.Valid(stdout.Bytes())).To(BeTrue(), stdout.String())
	},
		Entry("debug", []string{"--log-level", "debug"}),
		Entry("quiet overrides verbose", []string{"--quiet", "--verbose"}),
	)
	It("keeps invalid log-level errors actionable in quiet mode", func(ctx SpecContext) {
		cmd := cliCommand(ctx, "paths", "--quiet", "--log-level", "invalid")
		_, cmd.Env = isolatedGoRunEnv(GinkgoT().TempDir())
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		Expect(cmd.Run()).NotTo(Succeed())
		Expect(stdout.String()).To(BeEmpty())
		Expect(stderr.String()).To(ContainSubstring("invalid log-level"))
	})

	It("prints no repository log lines during install --dry-run without --verbose (#1723)", func(ctx SpecContext) {
		home := GinkgoT().TempDir()
		_, env := isolatedGoRunEnv(home)
		env = append(env, "NO_COLOR=1")

		wantExit := 0
		if runtime.GOOS == "windows" && sdk.NewPrivilegeResolver().Elevated {
			// winget installs at the user scope, so this app needs a regular terminal.
			wantExit = 3
		}

		cmd := cliCommand(ctx, "install", "ripgrep", "--dry-run")
		cmd.Env = env
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		_ = cmd.Run()

		Expect(cmd.ProcessState.ExitCode()).To(Equal(wantExit), "stdout=%s\nstderr=%s", stdout.String(), stderr.String())
		Expect(stdout.String() + stderr.String()).To(ContainSubstring("Would install ripgrep"))

		errOut := stderr.String()
		for _, noise := range []string{
			"Retrieving system configuration",
			"System configuration retrieved successfully",
			"Retrieving all system configurations",
			"System configurations retrieved successfully",
			"Retrieving app via repository",
			"App not found",
			"Listing all apps from repository",
			"Retrieving all apps from the database",
			"Apps retrieved successfully",
			"Apps listed successfully",
		} {
			Expect(errOut).NotTo(ContainSubstring(noise), errOut)
		}

		verboseCmd := cliCommand(ctx, "install", "ripgrep", "--dry-run", "--verbose")
		verboseCmd.Env = env
		var verboseStdout, verboseStderr bytes.Buffer
		verboseCmd.Stdout, verboseCmd.Stderr = &verboseStdout, &verboseStderr
		_ = verboseCmd.Run()

		Expect(verboseCmd.ProcessState.ExitCode()).To(Equal(wantExit), "stdout=%s\nstderr=%s", verboseStdout.String(), verboseStderr.String())
		Expect(verboseStderr.String()).To(ContainSubstring("Retrieving system configuration"))
		Expect(verboseStderr.String()).To(ContainSubstring("Retrieving app via repository"))
		Expect(verboseStderr.String()).To(ContainSubstring("App not found"))
	})

	It("omits stored application definitions from upgrade, uninstall, and status output (#1750)", func(ctx SpecContext) {
		const marker = "stored-definition-marker-1750"
		home := GinkgoT().TempDir()
		_, env := isolatedGoRunEnv(home)
		stateDir := filepath.Join(home, "state")
		Expect(os.MkdirAll(stateDir, 0o700)).To(Succeed())
		env = append(env, "NO_COLOR=1", "DEVEX_STATE_DIR="+stateDir)
		_, err := testhelper.SeedProviderIndex(env)
		Expect(err).NotTo(HaveOccurred())

		provider := "apt"
		platformName := "linux"
		switch runtime.GOOS {
		case "darwin":
			provider = "macports" // DevEx does not upgrade Homebrew packages
			platformName = "macos"
		case "windows":
			provider = "winget"
			platformName = "windows"
		}

		db, err := datastore.NewSQLiteContext(ctx, filepath.Join(stateDir, "datastore.db"))
		Expect(err).NotTo(HaveOccurred())
		repo := repository.NewRepository(db)
		Expect(repo.AddApp("docker")).To(Succeed())
		definition, err := json.Marshal(types.CrossPlatformApp{
			Name:        "docker",
			Description: marker,
			Category:    "Development Tools",
			Install: []types.InstallOption{{
				Provider:  provider,
				Platforms: []string{platformName},
				Config:    map[string]any{"packages": []string{"docker-ce"}},
			}},
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(repo.Set("installed-app-definition:docker", string(definition))).To(Succeed())
		Expect(db.Close()).To(Succeed())

		run := func(args ...string) (string, string, error) {
			cmd := cliCommand(ctx, args...)
			cmd.Env = env
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			runErr := cmd.Run()
			return stdout.String(), stderr.String(), runErr
		}

		noise := []string{
			marker,
			"Retrieving system configuration",
			"System configuration retrieved successfully",
			"Retrieving all system configurations",
			"System configurations retrieved successfully",
			"Retrieving app via repository",
			"Listing all apps from repository",
		}

		upgradeOut, upgradeErr, err := run("upgrade", "docker", "--dry-run")
		Expect(err).NotTo(HaveOccurred(), "stdout=%s\nstderr=%s", upgradeOut, upgradeErr)
		Expect(upgradeOut + upgradeErr).To(ContainSubstring("Plugin invocation:"))
		for _, line := range noise {
			Expect(upgradeOut+upgradeErr).NotTo(ContainSubstring(line), "stdout=%s\nstderr=%s", upgradeOut, upgradeErr)
		}

		uninstallOut, uninstallErr, err := run("uninstall", "--app", "docker", "--dry-run")
		Expect(err).NotTo(HaveOccurred(), "stdout=%s\nstderr=%s", uninstallOut, uninstallErr)
		Expect(uninstallOut + uninstallErr).To(ContainSubstring("Would uninstall docker"))
		for _, line := range noise {
			Expect(uninstallOut+uninstallErr).NotTo(ContainSubstring(line), "stdout=%s\nstderr=%s", uninstallOut, uninstallErr)
		}

		statusOut, statusErr, _ := run("status")
		for _, line := range noise {
			Expect(statusOut+statusErr).NotTo(ContainSubstring(line), "stdout=%s\nstderr=%s", statusOut, statusErr)
		}

		verboseOut, verboseErr, err := run("upgrade", "docker", "--dry-run", "--verbose")
		Expect(err).NotTo(HaveOccurred(), "stdout=%s\nstderr=%s", verboseOut, verboseErr)
		Expect(verboseErr).To(ContainSubstring("System configuration retrieved successfully"))
		Expect(verboseErr).To(ContainSubstring("installed-app-definition:docker"))
		Expect(verboseOut + verboseErr).NotTo(ContainSubstring(marker))
	})
})

var _ = Describe("Config apply startup", func() {
	It("leaves an empty profile untouched in a dry run and logs a real run to a file", func(ctx SpecContext) {
		if runtime.GOOS != "windows" && sdk.NewPrivilegeResolver().Elevated {
			Skip("an elevated process uses its account home")
		}
		home := GinkgoT().TempDir()
		binary := devex.CLIBinary()
		_, env := isolatedGoRunEnv(home)
		run := func(args ...string) string {
			GinkgoHelper()
			command := exec.CommandContext(ctx, binary, append([]string{"config", "apply"}, args...)...)
			command.Env = env
			data, err := command.CombinedOutput()
			Expect(err).NotTo(HaveOccurred(), string(data))
			return string(data)
		}
		Expect(run("--dry-run")).To(ContainSubstring("0 updated"))
		entries, err := os.ReadDir(home)
		Expect(err).NotTo(HaveOccurred())
		Expect(entries).To(BeEmpty())

		output := run()
		Expect(output).To(ContainSubstring("0 updated"))
		Expect(output).NotTo(ContainSubstring("INFO"))
	})
})
