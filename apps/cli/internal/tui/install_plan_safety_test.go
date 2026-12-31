//go:build !windows

package tui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

var _ = Describe("Setup and install plan safety (#1329, #1323, #739, #934)", func() {
	BeforeEach(func() {
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		installers.ResetUnansweredPluginsForTesting()
		DeferCleanup(installers.ResetUnansweredPluginsForTesting)
	})

	headlessProgram := func() {
		orig := newInstallationProgram
		newInstallationProgram = func(m *Model, ctx context.Context) *tea.Program {
			return tea.NewProgram(m, tea.WithInput(nil), tea.WithOutput(io.Discard), tea.WithoutRenderer(), tea.WithoutSignalHandler(), tea.WithContext(ctx))
		}
		DeferCleanup(func() { newInstallationProgram = orig })
	}

	It("continues the TUI with dependents of a refused channel switch", func() {
		headlessProgram()
		sdktest.NewRecorder(GinkgoT())
		installers.EnableTestMode()
		DeferCleanup(installers.DisableTestMode)
		base := providerApp("base", "apt", "base")
		dependent := providerApp("theme", "apt", "theme")
		dependent.DependsOn = []string{base.Name}
		repo := mocks.NewMockRepository()
		Expect(repo.AddApp(base.Name)).To(Succeed())
		Expect(repo.Set(lifecycleKey(base.Name), "complete")).To(Succeed())
		var calls []string
		original := runProviderRequest
		DeferCleanup(func() { runProviderRequest = original })
		runProviderRequest = func(_ context.Context, _ string, req sdk.Request) (sdk.Response, error) {
			calls = append(calls, reqItemIDs(req)...)
			status := sdk.StatusInstalled
			if req.Command == sdk.CommandIsInstalled {
				status = sdk.StatusNotInstalled
			}
			return sdk.Response{Results: []sdk.Result{{Item: dependent.Name, Status: status}}}, nil
		}
		prepare := func([]types.CrossPlatformApp) error {
			return PreparationErrors{{Name: base.Name, Outcome: OutcomeFailed, Err: errors.New("kept base")}}
		}
		var report bytes.Buffer
		err := StartInstallationWithPreparation(context.Background(), []types.CrossPlatformApp{base, dependent}, repo, config.CrossPlatformSettings{HomeDir: GinkgoT().TempDir()}, &report, nil, prepare)
		Expect(err).To(MatchError(ContainSubstring("failed base: kept base")))
		Expect(report.String()).To(ContainSubstring("kept base"))
		Expect(calls).To(Equal([]string{"theme", "theme"}))
		Expect(repo.Get(lifecycleKey(base.Name))).To(Equal("complete"))
		Expect(repo.GetApp(dependent.Name)).NotTo(BeNil())
	})

	Describe("silent plugin during installed checks (#1329)", func() {
		It("returns after the shortened limit, warns in the TUI without writing stderr during Bubble Tea, still installs the app, and does not wait a second time", func() {
			sdktest.NewRecorder(GinkgoT())
			installers.EnableTestMode()
			DeferCleanup(installers.DisableTestMode)

			origTimeout := installers.InstalledCheckTimeout
			installers.InstalledCheckTimeout = func(int) time.Duration { return 80 * time.Millisecond }
			DeferCleanup(func() { installers.InstalledCheckTimeout = origTimeout })

			var errBuf bytes.Buffer
			origWriter := tuiErrWriter
			tuiErrWriter = &errBuf
			DeferCleanup(func() { tuiErrWriter = origWriter })

			var isInstalledCalls, installCalls atomic.Int32
			origReq := runProviderRequest
			runProviderRequest = func(ctx context.Context, _ string, req sdk.Request) (sdk.Response, error) {
				if req.Command == sdk.CommandIsInstalled {
					isInstalledCalls.Add(1)
					<-ctx.Done()
					return sdk.Response{}, ctx.Err()
				}
				installCalls.Add(1)
				return sdk.Response{Results: []sdk.Result{{Item: "jq", Status: sdk.StatusInstalled}}}, nil
			}
			DeferCleanup(func() { runProviderRequest = origReq })

			apps := []types.CrossPlatformApp{providerApp("jq", "apt", "jq")}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			model := NewModel(apps)
			program := tea.NewProgram(model, tea.WithInput(nil), tea.WithOutput(io.Discard), tea.WithoutRenderer(), tea.WithoutSignalHandler())
			repo := &MockRepository{}
			si := NewStreamingInstaller(program, repo, ctx, config.CrossPlatformSettings{HomeDir: GinkgoT().TempDir()})
			defer si.cancel()
			si.performanceAnalyzer = nil

			Expect(runInstallationProgram(ctx, cancel, model, program, func() error {
				return si.InstallApps(ctx, apps, config.CrossPlatformSettings{HomeDir: GinkgoT().TempDir()})
			})).To(Succeed())

			Expect(isInstalledCalls.Load()).To(Equal(int32(1)))
			Expect(installCalls.Load()).To(Equal(int32(1)))
			Expect(installers.UnansweredPlugins()).To(Equal([]string{"package-manager-apt"}))
			// Warning went to TUI log and NOT to stderr while Bubble Tea owned the terminal.
			Expect(errBuf.String()).To(BeEmpty())
			Expect(strings.Join(model.logs.GetAll(), "\n")).To(And(
				ContainSubstring("package-manager-apt"),
				ContainSubstring("80ms"),
			))

			// Second check returns immediately without invoking the silent plugin again.
			start := time.Now()
			Expect(InstalledApps(context.Background(), apps)).To(BeEmpty())
			Expect(time.Since(start)).To(BeNumerically("<", 50*time.Millisecond))
			Expect(isInstalledCalls.Load()).To(Equal(int32(1)))

			// Plain/automated PreparePackageBatch writes the warning once to stderr.
			_, err := PreparePackageBatch(context.Background(), apps, &MockRepository{}, config.CrossPlatformSettings{HomeDir: GinkgoT().TempDir()})
			Expect(err).NotTo(HaveOccurred())
			_, err = PreparePackageBatch(context.Background(), apps, &MockRepository{}, config.CrossPlatformSettings{HomeDir: GinkgoT().TempDir()})
			Expect(err).NotTo(HaveOccurred())
			Expect(strings.Count(errBuf.String(), "package-manager-apt")).To(Equal(1))
		})

		It("does not record a plugin as unanswered when the parent context is cancelled", func() {
			installers.EnableTestMode()
			DeferCleanup(installers.DisableTestMode)

			origTimeout := installers.InstalledCheckTimeout
			installers.InstalledCheckTimeout = func(int) time.Duration { return 5 * time.Second }
			DeferCleanup(func() { installers.InstalledCheckTimeout = origTimeout })

			origReq := runProviderRequest
			runProviderRequest = func(ctx context.Context, _ string, _ sdk.Request) (sdk.Response, error) {
				<-ctx.Done()
				return sdk.Response{}, ctx.Err()
			}
			DeferCleanup(func() { runProviderRequest = origReq })

			ctx, cancel := context.WithCancel(context.Background())
			time.AfterFunc(40*time.Millisecond, cancel)
			Expect(InstalledApps(ctx, []types.CrossPlatformApp{providerApp("jq", "apt", "jq")})).To(BeEmpty())
			Expect(installers.UnansweredPlugins()).To(BeEmpty())
		})
	})

	Describe("pre-TUI sudo filtering and single installed check (#1323)", func() {
		var (
			home     string
			errBuf   bytes.Buffer
			recorder *sdktest.Recorder
		)

		BeforeEach(func() {
			if os.Geteuid() == 0 {
				Skip("root does not require sudo authorization")
			}
			headlessProgram()
			installers.EnableTestMode()
			DeferCleanup(installers.DisableTestMode)

			home = GinkgoT().TempDir()
			testhelper.SetProfileEnv(GinkgoT(), home)
			recorder = sdktest.NewRecorder(GinkgoT())
			recorder.Script("sudo", []string{"-n", "-v"}, sdktest.Response{ExitCode: 1, Stderr: "sudo: a password is required\n"})
			recorder.Script("sudo", []string{"-n", "true"}, sdktest.Response{ExitCode: 1, Stderr: "sudo: a password is required\n"})

			stdin, err := os.Open(os.DevNull)
			Expect(err).NotTo(HaveOccurred())
			origStdin := os.Stdin
			os.Stdin = stdin
			DeferCleanup(func() { os.Stdin = origStdin; Expect(stdin.Close()).To(Succeed()) })

			errBuf.Reset()
			origWriter := tuiErrWriter
			tuiErrWriter = &errBuf
			DeferCleanup(func() { tuiErrWriter = origWriter })
		})

		It("skips sudo for an already-installed app and sends exactly one is-installed request per run", func() {
			var isInstalledCalls, installCalls atomic.Int32
			origReq := runProviderRequest
			runProviderRequest = func(_ context.Context, _ string, req sdk.Request) (sdk.Response, error) {
				if req.Command == sdk.CommandIsInstalled {
					isInstalledCalls.Add(1)
					return sdk.Response{Results: []sdk.Result{{Item: "git", Status: sdk.StatusInstalled}}}, nil
				}
				installCalls.Add(1)
				return sdk.Response{Results: []sdk.Result{{Item: "git", Status: sdk.StatusInstalled}}}, nil
			}
			DeferCleanup(func() { runProviderRequest = origReq })

			apps := []types.CrossPlatformApp{providerApp("git", "apt", "git")}
			err := StartInstallation(context.Background(), apps, mocks.NewMockRepository(), config.CrossPlatformSettings{HomeDir: home})
			Expect(err).NotTo(HaveOccurred())
			Expect(recorder.Calls("sudo")).To(BeEmpty())
			Expect(isInstalledCalls.Load()).To(Equal(int32(1)))
			Expect(installCalls.Load()).To(Equal(int32(0)))
			Expect(errBuf.String()).To(ContainSubstring("Checking installed applications"))
		})

		It("still requires sudo when an installed app has an unfinished lifecycle", func() {
			origReq := runProviderRequest
			runProviderRequest = func(_ context.Context, _ string, req sdk.Request) (sdk.Response, error) {
				if req.Command == sdk.CommandIsInstalled {
					return sdk.Response{Results: []sdk.Result{{Item: "git", Status: sdk.StatusInstalled}}}, nil
				}
				return sdk.Response{}, nil
			}
			DeferCleanup(func() { runProviderRequest = origReq })

			repo := mocks.NewMockRepository()
			Expect(RecordLifecycle(repo, "git", false)).To(Succeed())

			apps := []types.CrossPlatformApp{providerApp("git", "apt", "git")}
			err := StartInstallation(context.Background(), apps, repo, config.CrossPlatformSettings{HomeDir: home})
			Expect(errors.Is(err, ErrSudoAuthorization)).To(BeTrue(), "expected ErrSudoAuthorization, got %v", err)
			Expect(recorder.Calls("sudo")).NotTo(BeEmpty())
		})

		It("reports a policy denial without asking for sudo when the only app is denied by org policy", func() {
			teamDir := filepath.Join(home, "team")
			GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", teamDir)
			Expect(os.MkdirAll(teamDir, 0o750)).To(Succeed())
			Expect(os.WriteFile(filepath.Join(teamDir, "policy.yaml"), []byte("version: '1'\napplications:\n  deny: [editor]\n"), 0o600)).To(Succeed())

			var providerCalls atomic.Int32
			origReq := runProviderRequest
			runProviderRequest = func(_ context.Context, _ string, _ sdk.Request) (sdk.Response, error) {
				providerCalls.Add(1)
				return sdk.Response{}, nil
			}
			DeferCleanup(func() { runProviderRequest = origReq })

			apps := []types.CrossPlatformApp{providerApp("editor", "apt", "editor")}
			err := StartInstallation(context.Background(), apps, mocks.NewMockRepository(), config.CrossPlatformSettings{HomeDir: home})
			Expect(err).To(MatchError(ContainSubstring("applications.deny")))
			Expect(errors.Is(err, ErrSudoAuthorization)).To(BeFalse())
			Expect(recorder.Calls("sudo")).To(BeEmpty())
			Expect(providerCalls.Load()).To(Equal(int32(0)))
		})
	})

	Describe("unfinished lifecycle with package already present (#739)", func() {
		DescribeTable("skips the package install request, reruns hooks and registration, and marks lifecycle complete", func(ctx context.Context) {
			recorder := sdktest.NewRecorder(GinkgoT(), "bash")
			installers.EnableTestMode()
			DeferCleanup(installers.DisableTestMode)

			home := GinkgoT().TempDir()
			testhelper.SetProfileEnv(GinkgoT(), home)

			var commands []string
			origReq := runProviderRequest
			runProviderRequest = func(_ context.Context, _ string, req sdk.Request) (sdk.Response, error) {
				commands = append(commands, req.Command)
				if req.Command == sdk.CommandIsInstalled {
					return sdk.Response{Results: []sdk.Result{{Item: "fd-find", Status: sdk.StatusInstalled}}}, nil
				}
				return sdk.Response{Results: []sdk.Result{{Item: "fd-find", Status: sdk.StatusInstalled}}}, nil
			}
			DeferCleanup(func() { runProviderRequest = origReq })

			repo := mocks.NewMockRepository()
			Expect(RecordLifecycle(repo, "fd-find", false)).To(Succeed())

			app := providerApp("fd-find", "apt", "fd-find")
			app.Hooks.PostInstall = []types.InstallCommand{{Scope: "user", Shell: "echo rerun-hook"}}

			si := NewStreamingInstaller(nil, repo, ctx, config.CrossPlatformSettings{HomeDir: home})
			DeferCleanup(si.cancel)
			si.performanceAnalyzer = nil

			Expect(si.InstallApps(ctx, []types.CrossPlatformApp{app}, config.CrossPlatformSettings{HomeDir: home})).To(Succeed())
			Expect(commands).To(Equal([]string{sdk.CommandIsInstalled}))
			Expect(recorder.Calls("bash")).To(Equal([]sdktest.Call{{Args: []string{"-c", "echo rerun-hook"}}}))
			Expect(LifecycleUnfinished(repo, "fd-find")).To(BeFalse())
			installedApp, err := repo.GetApp("fd-find")
			Expect(err).NotTo(HaveOccurred())
			Expect(installedApp).NotTo(BeNil())
		},
			Entry("in a new run", context.Background()),
			Entry("in a resumed run", state.WithResumeParent(context.Background(), "earlier-run")),
		)

		It("still runs the plugin command for provider plugin even when its binary is present and lifecycle is unfinished", func() {
			home := GinkgoT().TempDir()
			testhelper.SetProfileEnv(GinkgoT(), home)
			binDir := GinkgoT().TempDir()
			Expect(os.WriteFile(filepath.Join(binDir, "mise"), []byte("#!/bin/sh\n"), 0o755)).To(Succeed())
			GinkgoT().Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

			installers.EnableTestMode()
			DeferCleanup(installers.DisableTestMode)

			var pluginCmds []string
			origCmd := runPluginCommand
			runPluginCommand = func(_ context.Context, command string) error {
				pluginCmds = append(pluginCmds, command)
				return nil
			}
			DeferCleanup(func() { runPluginCommand = origCmd })

			repo := mocks.NewMockRepository()
			Expect(RecordLifecycle(repo, "mise", false)).To(Succeed())

			app := types.CrossPlatformApp{
				Name:   "mise",
				Verify: types.Verify{Binary: "mise"},
				Install: []types.InstallOption{{
					Provider:  types.InstallMethodPlugin,
					Platforms: []string{"linux"},
					Config:    map[string]any{"options": map[string]any{"command": "package-manager-mise ensure-installed"}},
				}},
			}

			si := NewStreamingInstaller(nil, repo, context.Background(), config.CrossPlatformSettings{HomeDir: home})
			DeferCleanup(si.cancel)
			si.performanceAnalyzer = nil

			Expect(si.InstallApps(context.Background(), []types.CrossPlatformApp{app}, config.CrossPlatformSettings{HomeDir: home})).To(Succeed())
			Expect(pluginCmds).To(Equal([]string{"package-manager-mise ensure-installed"}))
			Expect(LifecycleUnfinished(repo, "mise")).To(BeFalse())
		})

		It("does not treat an installed-but-unfinished app as a finished prerequisite for batching dependents", func() {
			sdktest.NewRecorder(GinkgoT())
			installers.EnableTestMode()
			DeferCleanup(installers.DisableTestMode)

			var batchedInstalls [][]string
			origReq := runProviderRequest
			runProviderRequest = func(_ context.Context, _ string, req sdk.Request) (sdk.Response, error) {
				switch req.Command {
				case sdk.CommandIsInstalled:
					return sdk.Response{Results: []sdk.Result{
						{Item: "base", Status: sdk.StatusInstalled},
						{Item: "child", Status: sdk.StatusNotInstalled},
					}}, nil
				case sdk.CommandAddRepository:
					return sdk.Response{Results: []sdk.Result{
						{Item: "child", Status: sdk.StatusInstalled, Data: json.RawMessage(`{"lists":"refreshed"}`)},
					}}, nil
				case sdk.CommandInstall:
					batchedInstalls = append(batchedInstalls, reqItemIDs(req))
					return sdk.Response{Results: []sdk.Result{{Item: "child", Status: sdk.StatusInstalled}}}, nil
				default:
					return sdk.Response{}, nil
				}
			}
			DeferCleanup(func() { runProviderRequest = origReq })

			repo := mocks.NewMockRepository()
			Expect(RecordLifecycle(repo, "base", false)).To(Succeed())

			base := providerApp("base", "apt", "base")
			child := providerApp("child", "apt", "child")
			child.DependsOn = []string{"base"}

			si := NewStreamingInstaller(nil, repo, context.Background(), config.CrossPlatformSettings{HomeDir: GinkgoT().TempDir()})
			DeferCleanup(si.cancel)

			Expect(si.preparePackageRun(context.Background(), []types.CrossPlatformApp{base, child}, []types.CrossPlatformApp{base, child}, GinkgoT().TempDir())).To(Succeed())
			Expect(si.batch.batchInstalled).To(HaveKey("base"))
			Expect(si.batch.preinstalled).NotTo(HaveKey("base"))
			// child must NOT be batched ahead of unfinished base.
			Expect(batchedInstalls).To(BeEmpty())
		})
	})

	Describe("missing provider plugin before pre-install hooks in TUI (#934)", func() {
		It("fails before pre-install hooks run and writes no lifecycle marker when the plugin is missing", func() {
			viper.Reset()
			DeferCleanup(viper.Reset)
			home := GinkgoT().TempDir()
			testhelper.SetProfileEnv(GinkgoT(), home)
			for _, key := range []string{"DATA", "CONFIG", "CACHE", "STATE"} {
				GinkgoT().Setenv("DEVEX_"+key+"_DIR", filepath.Join(home, strings.ToLower(key)))
			}
			Expect(os.MkdirAll(sdk.PathsForHome(home).Plugins(), 0o750)).To(Succeed())

			pb, err := bootstrap.NewPluginBootstrap(true)
			Expect(err).NotTo(HaveOccurred())
			Expect(pb.GetManager().DiscoverPluginsWithContext(context.Background())).To(Succeed())
			DeferCleanup(installers.UsePluginBootstrap(pb))

			var logBuf bytes.Buffer
			log.InitDefaultLogger(&logBuf)
			DeferCleanup(log.InitTestLogger)

			marker := filepath.Join(GinkgoT().TempDir(), "tui-hook-ran")
			repo := mocks.NewMockRepository()
			app := providerApp("ripgrep", "apt", "ripgrep")
			app.Hooks.PreInstall = []types.InstallCommand{{Scope: "user", Shell: "echo ran > " + marker}}

			si := NewStreamingInstaller(nil, repo, context.Background(), config.CrossPlatformSettings{HomeDir: home})
			DeferCleanup(si.cancel)
			si.performanceAnalyzer = nil

			err = si.InstallApp(context.Background(), app, config.CrossPlatformSettings{HomeDir: home})
			Expect(err).To(MatchError(And(
				ContainSubstring("package-manager-apt"),
				ContainSubstring("not installed"),
			)))
			Expect(marker).NotTo(BeAnExistingFile())
			Expect(LifecycleUnfinished(repo, "ripgrep")).To(BeFalse())
			_, lookupErr := repo.Get(lifecycleKey("ripgrep"))
			Expect(lookupErr).To(HaveOccurred())
		})
	})
})
