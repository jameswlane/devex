package tui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"
	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

func shippedApp(file string) types.CrossPlatformApp {
	GinkgoHelper()
	data, err := os.ReadFile(filepath.Join("..", "..", "config", "applications", filepath.FromSlash(file)))
	Expect(err).NotTo(HaveOccurred())
	var app types.CrossPlatformApp
	Expect(yaml.Unmarshal(data, &app)).To(Succeed())
	return app
}

func wingetApp(name, scope string, config map[string]any) types.CrossPlatformApp {
	return types.CrossPlatformApp{Name: name, Category: "Tools", Description: name, Install: []types.InstallOption{{
		Provider: "winget", Scope: scope, Config: config,
	}}}
}

var _ = Describe("Visual Studio installation status", func() {
	It("distinguishes missing administrator rights from an ordinary deferred app", func() {
		app := wingetApp("IDE", "system", map[string]any{"packages": []string{"Microsoft.VisualStudio.Community"}, "visual_studio": map[string]any{"components": []string{"android"}}})
		ordinary := wingetApp("Editor", "system", types.ProviderConfig([]string{"Some.Editor"}, nil))
		plan := splitTerminalInstalls([]types.CrossPlatformApp{app, ordinary}, false, PreviewPlugins(nil), func(types.CrossPlatformApp) bool { return false })
		Expect(plan.Administrator).To(Equal([]string{"IDE"}))
		var out bytes.Buffer
		Expect(plan.Report(&out, nil)).To(MatchError(ErrPendingInstalls))
		Expect(out.String()).To(ContainSubstring("administrator rights needed IDE:"))
		Expect(out.String()).NotTo(ContainSubstring("administrator rights needed Editor"))
	})
	DescribeTable("classifies apps that never started", func(err error, expected AppOutcome) {
		Expect(unstartedOutcome(context.Background(), err)).To(Equal(expected))
	}, Entry("another app's installer was cancelled", fmt.Errorf("IDE: %w", installers.ErrInstallCancelled), OutcomeNotRun),
		Entry("another app needs administrator rights", installers.ErrAdministratorRights, OutcomeNotRun),
		Entry("the run was cancelled", context.Canceled, OutcomeCanceled),
		Entry("no error", nil, OutcomeNotRun))
	It("allows two hours for a Visual Studio change and shows the pending restart", func() {
		app := wingetApp("IDE", "system", map[string]any{"packages": []string{"Microsoft.VisualStudio.Community"}, "visual_studio": map[string]any{"components": []string{"android"}}})
		original := runProviderRequest
		DeferCleanup(func() { runProviderRequest = original })
		var remaining time.Duration
		runProviderRequest = func(ctx context.Context, _ string, _ sdk.Request) (sdk.Response, error) {
			deadline, _ := ctx.Deadline()
			remaining = time.Until(deadline)
			return sdk.Response{}, nil
		}
		si := &StreamingInstaller{config: DefaultInstallerConfig()}
		opt := app.SelectedOption()
		Expect(si.executeInstallCommand(context.Background(), app, &opt)).To(Succeed())
		Expect(remaining).To(BeNumerically(">", 119*time.Minute))
		model := NewModel([]types.CrossPlatformApp{app, {Name: "Editor"}})
		model.Update(AppCompleteMsg{AppName: app.Name, Restart: true})
		Expect(model.status).To(Equal(RestartMessage(app.Name)))
		model.Update(AppCompleteMsg{AppName: "Editor"})
		Expect(model.status).To(Equal(RestartMessage(app.Name)))
	})
})

var _ = Describe("Applications their provider lists as installed (#967)", func() {
	type query struct{ provider, command, scope, items string }
	var (
		pathDir string
		mu      sync.Mutex
		queries []query
		listed  map[string]bool
		failure map[string]error
	)

	// itemKey is the package a request item names: the item itself for winget,
	// and the application for providers that take whole catalog entries.
	itemKey := func(raw json.RawMessage) string {
		var id string
		if json.Unmarshal(raw, &id) == nil {
			return id
		}
		var item struct {
			ID string `json:"id"`
		}
		Expect(json.Unmarshal(raw, &item)).To(Succeed())
		return item.ID
	}
	pin := func(goos string) {
		DeferCleanup(types.PinCatalogOSForTesting(goos))
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{OS: goos, Architecture: "amd64"}))
	}
	installed := func(apps ...types.CrossPlatformApp) map[string]bool {
		return InstalledApps(context.Background(), apps)
	}

	BeforeEach(func() {
		pathDir = GinkgoT().TempDir()
		GinkgoT().Setenv("PATH", pathDir)
		queries, listed, failure = nil, map[string]bool{}, map[string]error{}
		original := runProviderRequest
		DeferCleanup(func() { runProviderRequest = original })
		runProviderRequest = func(_ context.Context, provider string, req sdk.Request) (sdk.Response, error) {
			mu.Lock()
			defer mu.Unlock()
			var resp sdk.Response
			keys := ""
			for _, raw := range req.Items {
				key := itemKey(raw)
				keys += key + " "
				if err := failure[key]; err != nil {
					queries = append(queries, query{provider, req.Command, req.Options.Scope, keys})
					return sdk.Response{}, err
				}
				status := sdk.StatusNotInstalled
				if listed[key] {
					status = sdk.StatusInstalled
				}
				resp.Results = append(resp.Results, sdk.Result{Item: key, Status: status})
			}
			queries = append(queries, query{provider, req.Command, req.Options.Scope, keys})
			return resp, nil
		}
		installers.EnableTestMode()
		DeferCleanup(installers.DisableTestMode)
	})

	It("preserves winget scope flags, two packages and installed_ids for other structured fields", func() {
		pin("windows")
		for _, key := range []string{"scope", "query"} {
			opt := types.InstallOption{Provider: "winget", Config: map[string]any{key: "user", "packages": []string{"Git.Git", "jqlang.jq"}, "installed_ids": []string{"Alternate.ID"}, "options": map[string]any{"flags": []string{"--scope=user"}}}}
			var scopes []string
			found, err := providerLists(opt, func(req sdk.Request) (sdk.Response, error) {
				scopes = append(scopes, req.Options.Scope)
				if len(scopes) == 1 {
					Expect(req.Items).To(HaveLen(2))
					return sdk.Response{}, nil
				}
				Expect(itemKey(req.Items[0])).To(Equal("Alternate.ID"))
				return sdk.Response{Results: []sdk.Result{{Item: "Alternate.ID", Status: sdk.StatusInstalled}}}, nil
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(found).To(BeTrue())
			Expect(scopes).To(Equal([]string{"user", ""}))
		}
	})
	It("marks only the Visual Studio probe as read-only for the schema gate during dry run", func() {
		pin("windows")
		previous := viper.GetBool("dry-run")
		viper.Set("dry-run", true)
		DeferCleanup(func() { viper.Set("dry-run", previous) })
		req, err := packageQuery(shippedApp("development/build-essential.yaml").SelectedOption())
		Expect(err).NotTo(HaveOccurred())
		Expect(req.Options.DryRun).To(BeTrue())
		old, err := packageQuery(wingetApp("git", "user", types.ProviderConfig([]string{"Git.Git"}, nil)).SelectedOption())
		Expect(err).NotTo(HaveOccurred())
		Expect(old.Options.DryRun).To(BeFalse())
	})
	It("asks once about the entire Build Essential item and reports a pending restart in setup", func() {
		pin("windows")
		app := shippedApp("development/build-essential.yaml")
		const id = "Microsoft.VisualStudio.2022.BuildTools"
		var requests []sdk.Request
		runProviderRequest = func(_ context.Context, _ string, req sdk.Request) (sdk.Response, error) {
			requests = append(requests, req)
			return sdk.Response{Results: []sdk.Result{{Item: id, Status: sdk.StatusInstalled, Data: json.RawMessage(`{"restart_required":true}`)}}}, nil
		}
		warnings := map[string]string{}
		Expect(InstalledApps(WithCheckWarnings(context.Background(), warnings), []types.CrossPlatformApp{app})).To(HaveKeyWithValue(app.Name, true))
		Expect(warnings[app.Name]).To(ContainSubstring("Restart Windows"))
		Expect(requests).To(HaveLen(1))
		Expect(requests[0].Options.Scope).To(Equal("system"))
		Expect(requests[0].Command).To(Equal(sdk.CommandIsInstalled))
		Expect(itemKey(requests[0].Items[0])).To(Equal(id))
		Expect(string(requests[0].Items[0])).To(ContainSubstring("Microsoft.VisualStudio.Component.VC.CMake.Project"))
	})

	It("keeps winget restart notices visible after the installation screen closes", func() {
		si := &StreamingInstaller{}
		_, stderr, finish := si.openLogStreams(nil)
		_, err := stderr.Write([]byte("progress\rNotice: Restart Windows to finish changes to Git.Git.\n"))
		Expect(err).NotTo(HaveOccurred())
		finish()
		var out bytes.Buffer
		si.printRestartNotices(&out)
		Expect(out.String()).To(Equal("Notice: Restart Windows to finish changes to Git.Git.\n"))
	})

	DescribeTable("says that a change can still finish after DevEx stopped", func(line string, kept bool) {
		for _, stopped := range []bool{true, false} {
			si := &StreamingInstaller{}
			ctx, stop := context.WithCancel(context.Background())
			streams, finish, ok := installers.PluginStreamsForTesting(si.withPluginLogs(ctx, "Docker Desktop"))
			Expect(ok).To(BeTrue())
			_, err := streams.Stderr.Write([]byte(line + "\n"))
			Expect(err).NotTo(HaveOccurred())
			if stopped {
				stop()
			}
			finish()
			stop()
			var out bytes.Buffer
			si.printRestartNotices(&out)
			if kept && stopped {
				Expect(out.String()).To(SatisfyAll(ContainSubstring("that change can still finish"), HaveSuffix("devex status --app \"Docker Desktop\"\n")))
			} else {
				Expect(out.String()).To(BeEmpty())
			}
		}
	},
		Entry("Apple's installer", "macOS asks for an administrator to install homebrew. Once you agree, stopping DevEx doesn't stop Apple's installer.", true),
		Entry("a Windows feature", "Windows asks for administrator rights to install WSL. Once you agree, stopping DevEx doesn't stop it.", true),
		Entry("an installer on Windows", "Windows asks for administrator rights for Docker Desktop. If you stop DevEx after you agree, it can stop halfway or go on without DevEx.", true),
		Entry("anything else", "Installing Homebrew", false),
	)

	wingetChrome := func() types.CrossPlatformApp {
		GinkgoHelper()
		app, err := shippedApp("browsers/google-chrome.yaml").WithChannel("winget")
		Expect(err).NotTo(HaveOccurred())
		return app
	}

	It("finds the shipped Chrome through winget, whose google-chrome executable Windows never has", func() {
		pin("windows")
		chrome := wingetChrome()
		Expect(installed(chrome)).To(BeEmpty())
		listed["Google.Chrome"] = true
		Expect(installed(chrome)).To(HaveKey("Google Chrome"))
		Expect(queries).To(ContainElement(query{"winget", sdk.CommandIsInstalled, "machine", "Google.Chrome "}))
	})

	It("finds a Chrome from Google's own installer, at whichever scope it chose (#1499)", func() {
		pin("windows")
		chrome := wingetChrome()
		asked := []query{
			{"winget", sdk.CommandIsInstalled, "machine", "Google.Chrome "},
			{"winget", sdk.CommandIsInstalled, "", "Google.Chrome.EXE "},
		}
		Expect(installed(chrome)).To(BeEmpty())
		Expect(queries).To(Equal(asked))

		queries, listed["Google.Chrome.EXE"] = nil, true
		Expect(installed(chrome)).To(HaveKey("Google Chrome"))
		Expect(queries).To(Equal(asked))

		queries, listed["Google.Chrome"] = nil, true
		Expect(installed(chrome)).To(HaveKey("Google Chrome"))
		Expect(queries).To(Equal(asked[:1]))
	})

	It("asks winget about Docker Desktop once, apart from apps with other options", func() {
		pin("windows")
		GinkgoT().Setenv("LOCALAPPDATA", pathDir)
		GinkgoT().Setenv("ProgramFiles", pathDir)
		listed["Google.Chrome"] = true
		docker, err := shippedApp("development/docker.yaml").WithChannel("winget")
		Expect(err).NotTo(HaveOccurred())
		Expect(installed(docker, wingetChrome())).To(Equal(map[string]bool{"Google Chrome": true}))
		Expect(queries).To(ConsistOf(
			query{"winget", sdk.CommandIsInstalled, "", "Docker.DockerDesktop "},
			query{"winget", sdk.CommandIsInstalled, "machine", "Google.Chrome "},
		))
	})

	It("keeps Chrome in the plan when winget fails to answer about its other ID (#1499)", func() {
		pin("windows")
		failure["Google.Chrome.EXE"] = errors.New("exit status 0x8a150001")
		Expect(installed(wingetChrome())).To(BeEmpty())
	})

	It("finds the shipped VS Code through its Homebrew cask when code is not on PATH", func() {
		pin("darwin")
		code := shippedApp("development/vscode.yaml")
		Expect(installed(code)).To(BeEmpty())
		listed["Visual Studio Code"] = true
		Expect(installed(code)).To(HaveKey("Visual Studio Code"))
		Expect(queries).To(HaveEach(query{"brew", sdk.CommandIsInstalled, "", "Visual Studio Code "}))
	})

	It("doesn't ask the provider about an application whose executable is on PATH", func() {
		pin("windows")
		name := "code"
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		Expect(os.WriteFile(filepath.Join(pathDir, name), []byte("#!/bin/sh\n"), 0o755)).To(Succeed())
		Expect(installed(shippedApp("development/vscode.yaml"))).To(HaveKey("Visual Studio Code"))
		Expect(queries).To(BeEmpty())
	})

	It("asks for each application on its own, so a refused identifier hides no other", func() {
		pin("windows")
		apps := []types.CrossPlatformApp{
			wingetApp("Broken", "", map[string]any{"packages": []string{"Example.Broken"}}),
			wingetApp("Flagged", "user", map[string]any{"packages": []string{"Example.Flagged"}, "options": map[string]any{"flags": []string{"--scope=machine"}}}),
			wingetApp("Scoped", "user", map[string]any{"packages": []string{"Example.Scoped"}}),
			wingetApp("Half", "", map[string]any{"packages": []string{"Example.One", "Example.Two"}}),
			wingetApp("Missing", "", map[string]any{"packages": []string{"Example.Missing"}}),
		}
		failure["Example.Broken"] = errors.New("invalid package identifier")
		for _, id := range []string{"Example.Flagged", "Example.Scoped", "Example.One"} {
			listed[id] = true
		}
		Expect(installed(apps...)).To(Equal(map[string]bool{"Flagged": true, "Scoped": true}))
		Expect(queries).To(ConsistOf(
			query{"winget", sdk.CommandIsInstalled, "", "Example.Broken "},
			query{"winget", sdk.CommandIsInstalled, "machine", "Example.Flagged "},
			query{"winget", sdk.CommandIsInstalled, "user", "Example.Scoped "},
			query{"winget", sdk.CommandIsInstalled, "", "Example.One Example.Two "},
			query{"winget", sdk.CommandIsInstalled, "", "Example.Missing "},
		))
	})

	Describe("winget check failures (#1556)", func() {
		var app types.CrossPlatformApp
		var output bytes.Buffer
		BeforeEach(func() {
			pin("windows")
			app = wingetApp("My Editor", "user", map[string]any{"packages": []string{"Example.Editor"}})
			old := tuiErrWriter
			output.Reset()
			tuiErrWriter = &output
			installers.ResetUnansweredPluginsForTesting()
			DeferCleanup(func() {
				tuiErrWriter = old
				installers.ResetUnansweredPluginsForTesting()
			})
		})
		It("summarizes a missing winget plugin once for a fresh machine", func() {
			second := wingetApp("Other", "user", types.ProviderConfig([]string{"Example.Other"}, nil))
			missing := errors.New("plugin package-manager-winget is not installed and downloads are disabled by --offline")
			failure["Example.Editor"], failure["Example.Other"] = missing, missing
			Expect(PreviewInstalledApps(context.Background(), nil, []types.CrossPlatformApp{app, second}, nil, nil)).To(BeEmpty())
			Expect(strings.Count(output.String(), "couldn't check")).To(Equal(1))
			Expect(output.String()).To(ContainSubstring("winget plugin isn't installed yet"))
		})
		It("retries a transient error and accepts the installed answer", func() {
			check := runProviderRequest
			listed["Example.Editor"] = true
			runProviderRequest = func(ctx context.Context, provider string, req sdk.Request) (sdk.Response, error) {
				runProviderRequest = check
				return sdk.Response{}, errors.New("plugin: exit status 0x8A150001")
			}
			Expect(installed(app)).To(HaveKey(app.Name))
			Expect(output.String()).To(BeEmpty())
		})
		DescribeTable("names an unchecked application once", func(path, code string, attempts int) {
			failure["Example.Editor"] = errors.New("plugin: exit status " + code)
			ctx := context.Background()
			apps := []types.CrossPlatformApp{app}
			switch path {
			case "install":
				check := resolveAndCheckInstalled(ctx, apps)
				Expect(check.installed).To(BeEmpty())
				Expect(output.String()).To(ContainSubstring("couldn't check My Editor"), "printed before the full-screen view opens")
				Expect(check.warnings).To(HaveLen(1), "kept for the installer's log")
				for _, warning := range check.warnings {
					installers.WarnUnansweredPluginOnce(tuiErrWriter, warning.key, warning.message)
				}
			case "dry run":
				Expect(PreviewInstalledApps(ctx, nil, apps, nil, nil)).To(BeEmpty())
			default:
				Expect(installed(app)).To(BeEmpty())
			}
			Expect(output.String()).To(ContainSubstring("couldn't check My Editor"))
			Expect(queries).To(HaveLen(attempts))
			Expect(installed(app)).To(BeEmpty())
			Expect(strings.Count(output.String(), "couldn't check My Editor")).To(Equal(1))
		},
			Entry("install", "install", "0x8a150001", 3),
			Entry("dry run", "dry run", "0x8a150001", 3),
			Entry("setup", "setup", "0x8a150001", 3),
			Entry("another code is not retried", "setup", "0x8a150002", 1),
		)
	})

	It("names every timed-out application (#1556)", func() {
		pin("windows")
		failure["Google.Chrome"] = installers.ErrInstalledCheckTimeout
		failure["Example.Other"] = installers.ErrInstalledCheckTimeout
		var warned []string
		apps := []types.CrossPlatformApp{wingetChrome(), wingetApp("Other", "", map[string]any{"packages": []string{"Example.Other"}})}
		Expect(installedApps(context.Background(), apps, func(key, _ string) { warned = append(warned, key) })).To(BeEmpty())
		Expect(warned).To(ConsistOf("package-manager-winget:Google Chrome", "package-manager-winget:Other"))
	})
})

var _ = Describe("The scope a preview shows for winget (#957)", func() {
	DescribeTable("names the scope DevEx passes to winget", func(scope string, flags []string, want string) {
		app := wingetApp("Tool", scope, map[string]any{"packages": []string{"Example.Tool"}, "options": map[string]any{"flags": flags}})
		Expect(WingetScope(app.SelectedOption())).To(Equal(want))
	},
		Entry("machine flag", "", []string{"--scope=machine"}, "machine"),
		Entry("user flag over a system option", "system", []string{"--scope", "user"}, "user"),
		Entry("system option", "system", nil, "machine"),
		Entry("user option", "user", nil, "user"),
		Entry("left to winget", "", nil, ""),
	)

	It("still names the scope before any provider metadata is known", func() {
		DeferCleanup(providers.PinForTesting())
		opt := wingetApp("Tool", "", map[string]any{"packages": []string{"Example.Tool"}, "options": map[string]any{"flags": []string{"--scope=machine"}}}).SelectedOption()
		_, err := opt.ResolvePackages()
		Expect(err).To(MatchError(providers.ErrMissingPolicy))
		Expect(WingetScope(opt)).To(Equal("machine"))
		Expect(InstallPrivilege(opt, PreviewPlugins(nil)[wingetPlugin].PluginInfo)).To(HaveField("Scope", sdk.ScopeSystem))
	})

	It("names no winget scope for another provider", func() {
		Expect(WingetScope(types.InstallOption{Provider: "brew", Scope: "user"})).To(BeEmpty())
	})

	It("stands in for a missing winget plugin and leaves an available one alone", func() {
		shipped := map[string]sdk.PluginMetadata{wingetPlugin: {PluginInfo: sdk.PluginInfo{Version: "9", Commands: []sdk.PluginCommand{{Name: sdk.CommandInstall}}}}}
		Expect(PreviewPlugins(shipped)).To(Equal(shipped))

		none := map[string]sdk.PluginMetadata{"package-manager-brew": {}}
		preview := PreviewPlugins(none)
		Expect(none).NotTo(HaveKey(wingetPlugin))
		Expect(preview).To(HaveKey("package-manager-brew"))
		privilege := func(scope string) *sdk.OperationPrivilege {
			return InstallPrivilege(types.InstallOption{Provider: "winget", Scope: scope}, preview[wingetPlugin].PluginInfo)
		}
		Expect(privilege("machine")).To(HaveField("Scope", sdk.ScopeSystem))
		Expect(privilege("system")).To(HaveField("Scope", sdk.ScopeSystem))
		Expect(privilege("user")).To(HaveField("Scope", sdk.ScopeUser))
		// The real plugin installs at the user scope unless told otherwise.
		Expect(privilege("")).To(HaveField("Scope", sdk.ScopeUser))
	})

	DescribeTable("splits a Windows preview by terminal without the winget plugin on disk", func(elevated bool, ready, other string) {
		if runtime.GOOS != "windows" {
			Skip("installs are split by terminal only on Windows")
		}
		original := sdk.NewPrivilegeResolver
		DeferCleanup(func() { sdk.NewPrivilegeResolver = original })
		sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
			resolver := original()
			resolver.Elevated = elevated
			return resolver
		}
		machine := wingetApp("Machine", "system", map[string]any{"packages": []string{"Example.Machine"}})
		unscoped := wingetApp("Unscoped", "", map[string]any{"packages": []string{"Example.Unscoped"}})
		plan := PlanTerminalInstalls(context.Background(), []types.CrossPlatformApp{machine, unscoped}, nil, sdk.NewExecutableManager(GinkgoT().TempDir()), true)
		Expect(plan.Ready).To(HaveExactElements(HaveField("Name", ready)))
		Expect(plan.Other).To(Equal([]string{other}))
	},
		Entry("regular terminal", false, "Unscoped", "Machine"),
		Entry("elevated terminal", true, "Machine", "Unscoped"),
	)
})

var _ = Describe("Visual Studio installed checks", Ordered, func() {
	var home, dir string
	BeforeAll(func() {
		home = testhost.TempDir(GinkgoT())
		dir = filepath.Join(home, "plugins")
		Expect(testhelper.BuildOldWinget(context.Background(), dir)).To(Succeed())
	})
	It("refuses the old plugin in host queries, setup and terminal planning", func() {
		ctx := context.Background()
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv("DEVEX_DATA_DIR", home)
		DeferCleanup(types.PinCatalogOSForTesting("windows"))
		app := shippedApp("development/build-essential.yaml")
		apps := []types.CrossPlatformApp{app}
		plugins, err := bootstrap.NewPluginBootstrap(true)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(installers.UsePluginBootstrap(plugins))
		installed, known := installers.InstalledOnHost(ctx, app)
		Expect(known).To(BeFalse())
		Expect(installed).To(BeFalse())
		warnings := map[string]string{}
		Expect(InstalledApps(WithCheckWarnings(ctx, warnings), apps)).To(BeEmpty())
		Expect(warnings[app.Name]).To(ContainSubstring("devex plugin update package-manager-winget"))
		if runtime.GOOS == "windows" {
			if sdk.NewPrivilegeResolver().Elevated {
				apps[0].Install[0].Scope = "user"
			}
			warnings = map[string]string{}
			plan := PlanTerminalInstalls(WithCheckWarnings(ctx, warnings), apps, nil, sdk.NewExecutableManager(dir), true)
			Expect(plan.Present).To(BeEmpty())
			Expect(warnings[app.Name]).To(ContainSubstring("devex plugin update package-manager-winget"))
		}
	})
})

var _ = Describe("A Chrome the current terminal can't install (#1499)", Ordered, func() {
	var plugins, bin string

	BeforeAll(func() {
		if runtime.GOOS != "windows" {
			Skip("installs are split by terminal only on Windows")
		}
		plugins, bin = testhost.TempDir(GinkgoT()), testhost.TempDir(GinkgoT())
		source := filepath.Join("..", "..", "..", "..", "packages", "package-manager-winget")
		for output, pkg := range map[string]string{
			filepath.Join(plugins, "devex-plugin-package-manager-winget.exe"): ".",
			filepath.Join(bin, "winget.exe"):                                  "./testdata/fakewinget",
		} {
			build := exec.CommandContext(context.Background(), "go", "build", "-o", output, pkg) //nolint:gosec // fixed packages of this repository
			build.Dir = source
			out, err := build.CombinedOutput()
			Expect(err).NotTo(HaveOccurred(), string(out))
		}
	})

	DescribeTable("is asked about through the real winget plugin", func(present []string, preview, found bool) {
		// The plugin reads the host's own token, which a spec can't pin, and CI
		// runners are elevated. So take the scope this terminal can't install.
		scope := "machine"
		if sdk.NewPrivilegeResolver().Elevated {
			scope = "user"
		}
		list := func(id string, scope ...string) []string {
			return slices.Concat([]string{"list", "--id", id, "--exact"}, scope, []string{"--accept-source-agreements", "--disable-interactivity"})
		}
		// The fake succeeds unless told otherwise, so script what is absent.
		type response struct {
			Args     []string `json:"args"`
			ExitCode uint32   `json:"exit_code"`
		}
		responses := []response{}
		for id, args := range map[string][]string{
			"Google.Chrome":     list("Google.Chrome", "--scope", scope),
			"Google.Chrome.EXE": list("Google.Chrome.EXE"),
		} {
			if !slices.Contains(present, id) {
				responses = append(responses, response{args, 0x8A150014})
			}
		}
		data, err := json.Marshal(responses)
		Expect(err).NotTo(HaveOccurred())
		script := filepath.Join(GinkgoT().TempDir(), "responses.json")
		Expect(os.WriteFile(script, data, 0o600)).To(Succeed())
		GinkgoT().Setenv("DEVEX_FAKE_WINGET_RESPONSES", script)
		GinkgoT().Setenv("PATH", bin)

		chrome := wingetApp("Google Chrome", "", map[string]any{
			"packages":      []any{"Google.Chrome"},
			"installed_ids": []any{"Google.Chrome.EXE"},
			"options":       map[string]any{"flags": []any{"--scope=" + scope}},
		})
		plan := PlanTerminalInstalls(context.Background(), []types.CrossPlatformApp{chrome}, nil, sdk.NewExecutableManager(plugins), preview)
		Expect(plan.Ready).To(BeEmpty())
		if found {
			Expect(plan.Present).To(Equal([]string{"Google Chrome"}))
			Expect(plan.Other).To(BeEmpty())
			return
		}
		Expect(plan.Present).To(BeEmpty())
		Expect(plan.Other).To(Equal([]string{"Google Chrome"}))
	},
		Entry("from Google's own installer, in a preview", []string{"Google.Chrome.EXE"}, true, true),
		Entry("from Google's own installer, in an install", []string{"Google.Chrome.EXE"}, false, true),
		Entry("from winget", []string{"Google.Chrome"}, true, true),
		Entry("both", []string{"Google.Chrome", "Google.Chrome.EXE"}, true, true),
		Entry("neither", nil, true, false),
	)
})

var _ = Describe("A mise that winget installed (#972)", func() {
	var local string
	mise := types.InstallOption{Provider: "curlpipe", Verify: types.Verify{Binary: "mise"}}
	write := func(parts ...string) {
		file := filepath.Join(append([]string{local, "Microsoft", "WinGet"}, parts...)...)
		Expect(os.MkdirAll(filepath.Dir(file), 0o755)).To(Succeed())
		Expect(os.WriteFile(file, nil, 0o644)).To(Succeed())
	}

	BeforeEach(func() {
		DeferCleanup(types.PinCatalogOSForTesting("windows"))
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		local = filepath.Join(home, "local")
		GinkgoT().Setenv("LOCALAPPDATA", local)
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())
	})

	It("is found by its link", func() {
		Expect(BinaryPresent(mise)).To(BeFalse())
		write("Links", "mise.exe")
		Expect(BinaryPresent(mise)).To(BeTrue())
	})

	It("is found in its package folder when winget made no link", func() {
		write("Packages", "jdx.mise_Microsoft.Winget.Source_8wekyb3d8bbwe", "mise", "bin", "mise.exe")
		Expect(BinaryPresent(mise)).To(BeTrue())
		Expect(BinaryPresent(types.InstallOption{Provider: "curlpipe", Verify: types.Verify{Binary: "node"}})).To(BeFalse())
	})

	It("is not taken from a folder, another package or another platform", func() {
		write("Links", "mise.exe", "keep")
		write("Packages", "other.mise_Source", "mise", "bin", "mise.exe")
		Expect(BinaryPresent(mise)).To(BeFalse())
		write("Packages", "jdx.mise_Source", "mise", "bin", "mise.exe")
		Expect(BinaryPresent(mise)).To(BeTrue())
		GinkgoT().Setenv("LOCALAPPDATA", "")
		Expect(BinaryPresent(mise)).To(BeFalse())
		GinkgoT().Setenv("LOCALAPPDATA", local)
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		Expect(BinaryPresent(mise)).To(BeFalse())
	})
})
