package commands

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/configfiles"
	"github.com/jameswlane/devex/apps/cli/internal/mcpserver"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// mcpRecordingInstaller records package-manager calls instead of running them.
type mcpRecordingInstaller struct {
	mu    *sync.Mutex
	calls *[]string
}

func (i *mcpRecordingInstaller) record(call string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	*i.calls = append(*i.calls, call)
}

func (i *mcpRecordingInstaller) Install(command string, _ types.Repository) error {
	i.record("install " + command)
	return nil
}

func (i *mcpRecordingInstaller) Uninstall(command string, _ types.Repository) error {
	i.record("uninstall " + command)
	return nil
}

func (i *mcpRecordingInstaller) IsInstalled(string) (bool, error) { return true, nil }

type mcpAbsentInstaller struct{ *mcpRecordingInstaller }

func (i *mcpAbsentInstaller) IsInstalled(string) (bool, error) { return false, nil }

var _ = Describe("MCP executor", func() {
	// The fixtures model Linux catalog entries; pin them so macOS hosts agree with CI.
	BeforeEach(func() { DeferCleanup(types.PinCatalogOSForTesting("linux")) })

	var (
		ctx            context.Context
		home           string
		repo           *mocks.MockRepository
		executor       *mcpExecutor
		progress       *bytes.Buffer
		callsMu        sync.Mutex
		installerCalls []string
		prepared       bool
		pluginInits    int
		pluginInitErr  error
	)

	BeforeEach(func() {
		ctx = context.Background()
		viper.Reset()
		DeferCleanup(viper.Reset)
		home = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		repo = mocks.NewMockRepository()
		progress = &bytes.Buffer{}
		executor = &mcpExecutor{repo: repo, settings: config.CrossPlatformSettings{HomeDir: home}, log: progress}
		installerCalls, prepared, pluginInits, pluginInitErr = nil, false, 0, nil

		oldInit, oldPrepare, oldInstaller, oldInstall := initializeMCPPlugins, prepareApplicationInstallers, getUninstallInstaller, installApplication
		DeferCleanup(func() {
			initializeMCPPlugins, prepareApplicationInstallers, getUninstallInstaller, installApplication = oldInit, oldPrepare, oldInstaller, oldInstall
		})
		initializeMCPPlugins = func(context.Context) (*bootstrap.PluginBootstrap, error) {
			pluginInits++
			if pluginInitErr != nil {
				return nil, pluginInitErr
			}
			return &bootstrap.PluginBootstrap{}, nil
		}
		prepareApplicationInstallers = func(_ context.Context, provider pluginBootstrapProvider) error {
			if provider == nil || provider() == nil {
				return errors.New("no plugin bootstrap")
			}
			prepared = true
			return nil
		}
		// Like installers.GetInstaller, package-manager installers exist only
		// after plugins were initialized.
		getUninstallInstaller = func(_ context.Context, _ string) types.BaseInstaller {
			if !prepared {
				return nil
			}
			return &mcpRecordingInstaller{mu: &callsMu, calls: &installerCalls}
		}
	})

	calls := func() []string {
		callsMu.Lock()
		defer callsMu.Unlock()
		return append([]string(nil), installerCalls...)
	}
	define := func(name string, definition types.InstallOption) {
		data, err := json.Marshal(types.CrossPlatformApp{Name: name, Install: []types.InstallOption{definition}})
		Expect(err).NotTo(HaveOccurred())
		Expect(repo.Set("installed-app-definition:"+normalizeInstallLookup(name), string(data))).To(Succeed())
	}
	track := func(name string, definition types.InstallOption) {
		Expect(repo.AddApp(name)).To(Succeed())
		define(name, definition)
	}
	writeFile := func(path, content string) {
		Expect(os.MkdirAll(filepath.Dir(path), 0o700)).To(Succeed())
		Expect(os.WriteFile(path, []byte(content), 0o600)).To(Succeed())
	}
	// recordConfig writes the managed configuration-file record for app.
	recordConfig := func(app string, paths ...string) {
		result := configfiles.Result{}
		for _, path := range paths {
			writeFile(path, "managed "+filepath.Base(path))
			result.Files = append(result.Files, configfiles.File{Destination: path, SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte("managed "+filepath.Base(path))))})
		}
		data, err := json.Marshal(result)
		Expect(err).NotTo(HaveOccurred())
		writeFile(filepath.Join(home, ".local", "state", "devex", "config-files", fmt.Sprintf("%x.json", sha256.Sum256([]byte(strings.ToLower(app))))), string(data))
	}

	It("plans a provider's tool after the approved applications that install through it (#862)", func() {
		track("Docker", types.InstallOption{Provider: types.InstallMethodPlugin, Config: map[string]any{
			"packages": []string{"package-manager-docker", "ensure-installed"},
			"options":  map[string]any{"uninstall_command": "package-manager-docker remove-engine"},
		}})
		track("PostgreSQL", types.InstallOption{Provider: "docker", Config: map[string]any{
			"packages": []string{"postgres:16"},
			"options":  map[string]any{"uninstall_command": "postgres16"},
		}})

		targets, err := executor.PlanUninstall(ctx, []string{"Docker", "PostgreSQL"}, mcpserver.UninstallOptions{})

		Expect(err).NotTo(HaveOccurred())
		names := make([]string, 0, len(targets))
		for _, target := range targets {
			names = append(names, target.Name)
		}
		Expect(names).To(Equal([]string{"PostgreSQL", "Docker"}))
	})

	It("plans the packages the plugin removes instead of an unused uninstall command", func() {
		track("Tools", types.InstallOption{Provider: "apt", Config: map[string]any{
			"packages": []string{"sl", "cowsay"},
			"options":  map[string]any{"uninstall_command": "sl"},
		}})
		targets, err := executor.PlanUninstall(ctx, []string{"Tools"}, mcpserver.UninstallOptions{})
		Expect(err).NotTo(HaveOccurred())
		Expect(targets).To(HaveLen(1))
		Expect(targets[0].Command).To(Equal("remove sl cowsay"))
	})

	It("refuses to plan removal when no plugin manifest declares a provider", func() {
		DeferCleanup(providers.PinForTesting())
		track("Docker", types.InstallOption{Provider: types.InstallMethodPlugin, Config: map[string]any{
			"packages": []string{"package-manager-docker", "ensure-installed"},
			"options":  map[string]any{"uninstall_command": "package-manager-docker remove-engine"},
		}})
		track("PostgreSQL", types.InstallOption{Provider: "docker", Config: map[string]any{
			"packages": []string{"postgres:16"},
			"options":  map[string]any{"uninstall_command": "postgres16"},
		}})

		targets, err := executor.PlanUninstall(ctx, []string{"Docker", "PostgreSQL"}, mcpserver.UninstallOptions{})

		Expect(err).To(MatchError(ContainSubstring("devex plugin update package-manager-docker")))
		Expect(targets).To(BeEmpty())
	})

	It("keeps Docker while a tracked container with only a name row still uses it (#862)", func() {
		executor.settings.ApplicationOverrides = []types.CrossPlatformApp{{Name: "PostgreSQL", Install: []types.InstallOption{{
			Provider: "docker", Config: map[string]any{"packages": []string{"postgres:16"}, "options": map[string]any{"uninstall_command": "postgres16"}},
		}}}}
		track("Docker", types.InstallOption{Provider: types.InstallMethodPlugin, Config: map[string]any{
			"packages": []string{"package-manager-docker", "ensure-installed"},
			"options":  map[string]any{"uninstall_command": "package-manager-docker remove-engine"},
		}})
		Expect(repo.AddApp("PostgreSQL")).To(Succeed())

		targets, err := executor.PlanUninstall(ctx, []string{"Docker"}, mcpserver.UninstallOptions{})
		Expect(err).NotTo(HaveOccurred())
		outcomes, err := executor.Uninstall(ctx, targets, mcpserver.UninstallOptions{})

		Expect(err).NotTo(HaveOccurred())
		Expect(outcomes).To(HaveLen(1))
		Expect(outcomes[0].Status).To(Equal("failed"))
		Expect(outcomes[0].Error).To(ContainSubstring("Docker is still used to install PostgreSQL"))
		Expect(calls()).To(BeEmpty())
	})

	Context("binding uninstall approval to the executed definition", func() {
		var markerA, markerB, dataA, dataB string

		BeforeEach(func() {
			markerA, markerB = filepath.Join(home, "ran-a"), filepath.Join(home, "ran-b")
			GinkgoT().Setenv("DEVEX_TEST_MARKER_A", markerA)
			GinkgoT().Setenv("DEVEX_TEST_MARKER_B", markerB)
			dataA = filepath.Join(home, ".local", "share", "canary", "a")
			dataB = filepath.Join(home, ".local", "share", "canary", "b")
			writeFile(dataA, "a")
			writeFile(dataB, "b")
		})

		canary := func(command string, cleanup ...string) types.InstallOption {
			opts := map[string]any{
				"url":               "https://example.invalid/install.sh",
				"uninstall_command": command,
			}
			if len(cleanup) > 0 {
				opts["cleanup_files"] = cleanup
			}
			return types.InstallOption{Provider: "curlpipe", Config: map[string]any{"options": opts}}
		}

		It("previews the command, deleted paths and a definition digest", func() {
			track("canary", canary(`touch "$DEVEX_TEST_MARKER_A" # https://example.invalid/x?token=SECRET_CANARY`, dataA))
			recordConfig("canary", filepath.Join(home, ".config", "canary", "a.conf"))

			targets, err := executor.PlanUninstall(ctx, []string{"canary"}, mcpserver.UninstallOptions{RemoveConfig: true, RemoveData: true})

			Expect(err).NotTo(HaveOccurred())
			Expect(targets).To(HaveLen(1))
			Expect(targets[0].Command).To(ContainSubstring(`touch "$DEVEX_TEST_MARKER_A"`))
			Expect(targets[0].Command).NotTo(ContainSubstring("SECRET_CANARY"))
			Expect(targets[0].DataPaths).To(Equal([]string{dataA}))
			Expect(targets[0].ConfigFiles).To(Equal([]string{filepath.Join(home, ".config", "canary", "a.conf")}))
			Expect(targets[0].Definition).To(HaveLen(64))
			Expect(markerA).NotTo(BeAnExistingFile())
		})

		It("executes an unchanged approved definition", func() {
			if runtime.GOOS == "windows" {
				Skip("curlpipe inline uninstall uses POSIX sh")
			}
			track("canary", canary(`touch "$DEVEX_TEST_MARKER_A"`, dataA))
			configFile := filepath.Join(home, ".config", "canary", "a.conf")
			recordConfig("canary", configFile)
			options := mcpserver.UninstallOptions{RemoveConfig: true, RemoveData: true}
			targets, err := executor.PlanUninstall(ctx, []string{"canary"}, options)
			Expect(err).NotTo(HaveOccurred())

			outcomes, err := executor.Uninstall(ctx, targets, options)

			Expect(err).NotTo(HaveOccurred())
			Expect(outcomes).To(Equal([]mcpserver.Outcome{{App: "canary", Status: "removed"}}))
			Expect(markerA).To(BeAnExistingFile())
			Expect(dataA).NotTo(BeAnExistingFile())
			Expect(configFile).NotTo(BeAnExistingFile())
			_, err = repo.GetApp("canary")
			Expect(err).To(HaveOccurred())
		})

		It("refuses a target whose saved uninstall command changed after approval", func() {
			track("canary", canary(`touch "$DEVEX_TEST_MARKER_A"`))
			targets, err := executor.PlanUninstall(ctx, []string{"canary"}, mcpserver.UninstallOptions{})
			Expect(err).NotTo(HaveOccurred())
			define("canary", canary(`touch "$DEVEX_TEST_MARKER_B"`))

			outcomes, err := executor.Uninstall(ctx, targets, mcpserver.UninstallOptions{})

			Expect(err).NotTo(HaveOccurred())
			Expect(outcomes).To(HaveLen(1))
			Expect(outcomes[0].Status).To(Equal("failed"))
			Expect(outcomes[0].Error).To(ContainSubstring("plan_rejected"))
			Expect(markerA).NotTo(BeAnExistingFile())
			Expect(markerB).NotTo(BeAnExistingFile())
			Expect(repo.GetApp("canary")).NotTo(BeNil())
		})

		It("refuses a target whose cleanup paths changed after approval", func() {
			options := mcpserver.UninstallOptions{RemoveData: true}
			track("canary", canary(`touch "$DEVEX_TEST_MARKER_A"`, dataA))
			targets, err := executor.PlanUninstall(ctx, []string{"canary"}, options)
			Expect(err).NotTo(HaveOccurred())
			define("canary", canary(`touch "$DEVEX_TEST_MARKER_A"`, dataB))

			outcomes, err := executor.Uninstall(ctx, targets, options)

			Expect(err).NotTo(HaveOccurred())
			Expect(outcomes[0].Error).To(ContainSubstring("plan_rejected"))
			Expect(markerA).NotTo(BeAnExistingFile())
			Expect(dataA).To(BeAnExistingFile())
			Expect(dataB).To(BeAnExistingFile())
		})

		It("refuses a target whose managed configuration files changed after approval", func() {
			options := mcpserver.UninstallOptions{RemoveConfig: true}
			track("canary", canary(`touch "$DEVEX_TEST_MARKER_A"`))
			first, second := filepath.Join(home, ".config", "canary", "a.conf"), filepath.Join(home, ".config", "canary", "b.conf")
			recordConfig("canary", first)
			targets, err := executor.PlanUninstall(ctx, []string{"canary"}, options)
			Expect(err).NotTo(HaveOccurred())
			recordConfig("canary", first, second)

			outcomes, err := executor.Uninstall(ctx, targets, options)

			Expect(err).NotTo(HaveOccurred())
			Expect(outcomes[0].Error).To(ContainSubstring("plan_rejected"))
			Expect(markerA).NotTo(BeAnExistingFile())
			Expect(first).To(BeAnExistingFile())
			Expect(second).To(BeAnExistingFile())
		})

		DescribeTable("retains truthful cleanup failures and retry records", func(kind string) {
			if runtime.GOOS == "windows" {
				Skip("curlpipe inline uninstall and POSIX 0500 directory permissions require Unix")
			}
			configFile := filepath.Join(home, ".config", "canary", "retry.conf")
			recordConfig("canary", configFile)
			record := filepath.Join(home, ".local", "state", "devex", "config-files", fmt.Sprintf("%x.json", sha256.Sum256([]byte("canary"))))
			command := `touch "$DEVEX_TEST_MARKER_A"`
			if kind == "record" {
				GinkgoT().Setenv("MCP_CONFIG_RECORD", record)
				command = `printf '{"files":[]}' > "$MCP_CONFIG_RECORD"`
			}
			track("canary", canary(command, dataA))
			options := mcpserver.UninstallOptions{RemoveConfig: true, RemoveData: kind == "data"}
			targets, err := executor.PlanUninstall(ctx, []string{"canary"}, options)
			Expect(err).NotTo(HaveOccurred())
			if kind != "record" {
				dir := filepath.Dir(configFile)
				if kind == "data" {
					dir = filepath.Dir(dataA)
				}
				Expect(os.Chmod(dir, 0500)).To(Succeed())
				DeferCleanup(func() { Expect(os.Chmod(dir, 0700)).To(Succeed()) })
			}
			outcomes, err := executor.Uninstall(ctx, targets, options)
			Expect(err).NotTo(HaveOccurred())
			Expect(outcomes).To(HaveLen(1))
			Expect(outcomes[0].Status).To(Equal("failed"))
			Expect(outcomes[0].Error).To(ContainSubstring("cleanup failed"))
			Expect(outcomes[0].Error).To(ContainSubstring("tracking retained"))
			Expect(outcomes[0].Recovery).To(Equal(&targets[0]))
			Expect(repo.GetApp("canary")).NotTo(BeNil())
			Expect(repo.Get("installed-app-definition:canary")).NotTo(BeEmpty())
			if kind == "data" {
				Expect(dataA).To(BeAnExistingFile())
			} else {
				Expect(configFile).To(BeAnExistingFile())
				Expect(record).To(BeAnExistingFile())
			}
		}, Entry("changed managed-file record", "record"), Entry("ordinary config removal failure", "config"), Entry("ordinary data removal failure", "data"))

		It("retries retained cleanup even when the native package is already absent", func() {
			if runtime.GOOS == "windows" {
				Skip("POSIX 0500 directory mode does not prevent owner writes on Windows")
			}
			track("canary", types.InstallOption{Provider: "apt", Config: map[string]any{"packages": []string{"canary"}, "options": map[string]any{"cleanup_files": []string{dataA}}}})
			getUninstallInstaller = func(context.Context, string) types.BaseInstaller {
				return &mcpAbsentInstaller{&mcpRecordingInstaller{mu: &callsMu, calls: &installerCalls}}
			}
			options := mcpserver.UninstallOptions{RemoveData: true}
			targets, err := executor.PlanUninstall(ctx, []string{"canary"}, options)
			Expect(err).NotTo(HaveOccurred())
			dir := filepath.Dir(dataA)
			Expect(os.Chmod(dir, 0500)).To(Succeed())
			DeferCleanup(func() { Expect(os.Chmod(dir, 0700)).To(Succeed()) })
			outcomes, err := executor.Uninstall(ctx, targets, options)
			Expect(err).NotTo(HaveOccurred())
			Expect(outcomes[0].Status).To(Equal("failed"))
			Expect(repo.GetApp("canary")).NotTo(BeNil())
			Expect(os.Chmod(dir, 0700)).To(Succeed())
			targets, err = executor.PlanUninstall(ctx, []string{"canary"}, options)
			Expect(err).NotTo(HaveOccurred())
			outcomes, err = executor.Uninstall(ctx, targets, options)
			Expect(err).NotTo(HaveOccurred())
			Expect(outcomes[0].Status).To(Equal("removed"))
			Expect(dataA).NotTo(BeAnExistingFile())
			_, err = repo.GetApp("canary")
			Expect(err).To(HaveOccurred())
			Expect(calls()).To(BeEmpty())
		})

		It("refuses to plan removing a protected data path", func() {
			track("canary", canary(`touch "$DEVEX_TEST_MARKER_A"`, home))

			_, err := executor.PlanUninstall(ctx, []string{"canary"}, mcpserver.UninstallOptions{RemoveData: true})

			Expect(err).To(MatchError(ContainSubstring("refusing to plan removal")))
		})
	})

	It("executes nothing in a dry run (#1695)", func() {
		track("tool", types.InstallOption{Provider: "apt", Config: map[string]any{"packages": []string{"tool"}}})
		viper.Set("dry-run", true)
		_, err := executor.Install(ctx, agentapi.ExecutionSnapshot{})
		Expect(err).To(MatchError(ContainSubstring("dry-run is set")))
		_, err = executor.Uninstall(ctx, nil, mcpserver.UninstallOptions{})
		Expect(err).To(MatchError(ContainSubstring("dry-run is set")))
		Expect(calls()).To(BeEmpty())
	})

	Context("tracked applications only", func() {
		It("refuses to plan an application that configuration defines but DevEx does not track", func() {
			viper.Set("applications", []any{map[string]any{
				"name": "configured-only", "description": "x", "category": "Testing",
				"install": []any{map[string]any{"provider": "apt", "platforms": []any{"linux"}, "apt": map[string]any{"packages": []any{"configured-only"}}}},
			}})

			_, err := executor.PlanUninstall(ctx, []string{"configured-only"}, mcpserver.UninstallOptions{})

			Expect(err).To(MatchError(ContainSubstring(`"configured-only" is not tracked by DevEx`)))
			Expect(calls()).To(BeEmpty())
		})

		It("refuses a target that stopped being tracked after approval", func() {
			track("tool", types.InstallOption{Provider: "apt", Config: map[string]any{"packages": []string{"tool"}}})
			targets, err := executor.PlanUninstall(ctx, []string{"tool"}, mcpserver.UninstallOptions{})
			Expect(err).NotTo(HaveOccurred())
			Expect(repo.DeleteApp("tool")).To(Succeed())

			outcomes, err := executor.Uninstall(ctx, targets, mcpserver.UninstallOptions{})

			Expect(err).NotTo(HaveOccurred())
			Expect(outcomes[0].Status).To(Equal("failed"))
			Expect(outcomes[0].Error).To(ContainSubstring("not tracked by DevEx"))
			Expect(calls()).To(BeEmpty())
		})
	})

	Context("package-manager plugins", func() {
		var targets []mcpserver.UninstallTarget

		BeforeEach(func() {
			track("tool", types.InstallOption{Provider: "apt", Config: map[string]any{"packages": []string{"tool"}}})
			var err error
			targets, err = executor.PlanUninstall(ctx, []string{"tool"}, mcpserver.UninstallOptions{})
			Expect(err).NotTo(HaveOccurred())
			Expect(targets[0].UnknownEffects).To(BeTrue())
		})

		It("initializes plugins when uninstall is the first mutation", func() {
			outcomes, err := executor.Uninstall(ctx, targets, mcpserver.UninstallOptions{})

			Expect(err).NotTo(HaveOccurred())
			Expect(outcomes).To(Equal([]mcpserver.Outcome{{App: "tool", Status: "removed"}}))
			Expect(pluginInits).To(Equal(1))
			Expect(calls()).To(Equal([]string{"uninstall apt install 'tool'"}))
		})

		It("reports a plugin initialization failure without removing anything", func() {
			pluginInitErr = errors.New("plugin registry unavailable")

			_, err := executor.Uninstall(ctx, targets, mcpserver.UninstallOptions{})

			Expect(err).To(MatchError(ContainSubstring("initialize package-manager plugins: plugin registry unavailable")))
			Expect(calls()).To(BeEmpty())
		})

		It("neither initializes plugins nor removes anything for a cancelled request", func() {
			cancelled, cancel := context.WithCancel(ctx)
			cancel()

			_, err := executor.Uninstall(cancelled, targets, mcpserver.UninstallOptions{})

			Expect(err).To(MatchError(context.Canceled))
			Expect(pluginInits).To(BeZero())
			Expect(calls()).To(BeEmpty())
		})
	})

	Context("installing", func() {
		BeforeEach(func() {
			viper.Set("applications", []any{map[string]any{
				"name": "canary-app", "description": "x", "category": "Testing",
				"install": []any{map[string]any{"provider": "apt", "platforms": []any{"linux"}, "apt": map[string]any{"packages": []any{"canary-app"}}}},
			}})
		})

		It("returns failures outside individual applications with their outcomes", func() {
			dbPath := filepath.Join(GinkgoT().TempDir(), "state.db")
			viper.Set(state.DBPathConfigKey, dbPath)
			installApplication = func(context.Context, types.CrossPlatformApp, config.CrossPlatformSettings, types.Repository) error {
				// Make recording the run fail after the package installed.
				Expect(os.Remove(dbPath)).To(Succeed())
				Expect(os.Mkdir(dbPath, 0o700)).To(Succeed())
				return nil
			}

			snapshot, resolveErr := executor.ResolveInstall(ctx, agentapi.PlanRequest{Names: []string{"canary-app"}})
			Expect(resolveErr).NotTo(HaveOccurred())
			outcomes, err := executor.Install(ctx, snapshot)

			Expect(outcomes).To(Equal([]mcpserver.Outcome{{App: "canary-app", Status: "installed"}}))
			Expect(err).To(HaveOccurred())
		})

		It("redacts installer errors in progress output", func() {
			installApplication = func(context.Context, types.CrossPlatformApp, config.CrossPlatformSettings, types.Repository) error {
				return errors.New("download https://user:hunter2@example.invalid/x?token=SECRET_CANARY failed")
			}

			snapshot, resolveErr := executor.ResolveInstall(ctx, agentapi.PlanRequest{Names: []string{"canary-app"}})
			Expect(resolveErr).NotTo(HaveOccurred())
			outcomes, err := executor.Install(ctx, snapshot)

			Expect(err).To(HaveOccurred())
			Expect(outcomes).To(HaveLen(1))
			Expect(progress.String()).To(ContainSubstring("failed canary-app"))
			Expect(progress.String()).NotTo(ContainSubstring("hunter2"))
			Expect(progress.String()).NotTo(ContainSubstring("SECRET_CANARY"))
		})
	})
})
