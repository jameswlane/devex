package tui

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gopkg.in/yaml.v3"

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

	It("finds the shipped Chrome through winget, whose google-chrome executable Windows never has", func() {
		pin("windows")
		chrome := shippedApp("browsers/google-chrome.yaml")
		Expect(installed(chrome)).To(BeEmpty())
		listed["Google.Chrome"] = true
		Expect(installed(chrome)).To(HaveKey("Google Chrome"))
		Expect(queries).To(HaveEach(query{"winget", sdk.CommandIsInstalled, "machine", "Google.Chrome "}))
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

	It("keeps the application in the plan and warns once when winget doesn't answer", func() {
		pin("windows")
		failure["Google.Chrome"] = installers.ErrInstalledCheckTimeout
		failure["Example.Other"] = installers.ErrInstalledCheckTimeout
		var warned []string
		apps := []types.CrossPlatformApp{shippedApp("browsers/google-chrome.yaml"), wingetApp("Other", "", map[string]any{"packages": []string{"Example.Other"}})}
		Expect(installedApps(context.Background(), apps, func(key, _ string) { warned = append(warned, key) })).To(BeEmpty())
		Expect(warned).To(Equal([]string{"package-manager-winget"}))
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

	It("moves only the winget applications that are installed out of the plan", func() {
		present := wingetApp("Present", "user", nil)
		missing := wingetApp("Missing", "user", nil)
		other := types.CrossPlatformApp{Name: "Script", Install: []types.InstallOption{{Provider: "curlpipe"}}}
		plan := TerminalPlan{Ready: []types.CrossPlatformApp{present, missing, other}, Present: []string{"Earlier"}}
		plan.skipPresentWinget(func(app types.CrossPlatformApp) bool { return app.Name != "Missing" })
		Expect(plan.Ready).To(Equal([]types.CrossPlatformApp{missing, other}))
		Expect(plan.Present).To(Equal([]string{"Earlier", "Present"}))
	})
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
