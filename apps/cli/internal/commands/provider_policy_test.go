package commands

import (
	"context"
	"os"
	"path/filepath"
	"runtime"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/devcontainer"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/installretry"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/scheduler"
	"github.com/jameswlane/devex/apps/cli/internal/templates"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

var _ = Describe("Third-party catalog policy", func() {
	BeforeEach(func() {
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
	})
	pin := func(policy sdk.CatalogPolicy) {
		DeferCleanup(providers.PinForTesting(providers.Provider{Name: "other", Plugin: "package-manager-other", Platforms: []string{"linux"}, Roles: []string{"system-packages"}, Distributions: []string{"demo"}, CatalogKnown: true, Catalog: policy}))
	}
	app := func(config map[string]any) types.CrossPlatformApp {
		return types.CrossPlatformApp{Name: "example", Install: []types.InstallOption{{Provider: "other", Platforms: []string{"linux"}, Config: config}}}
	}
	It("updates the artifact pin and passes the complete item to upgrades only", func() {
		pin(sdk.CatalogPolicy{Maintenance: []string{"upgrade"}, UpgradeItem: true, RefreshPin: true})
		current := currentDownloadPin(app(map[string]any{"url": "https://example.org/new"}), app(map[string]any{"url": "https://example.org/old"}))
		ops, _, failures := planPackageMaintenance("upgrade", []types.CrossPlatformApp{current})
		Expect(failures).To(BeEmpty())
		Expect(ops).To(HaveLen(1))
		Expect(ops[0].items).To(HaveLen(1))
		Expect(string(ops[0].items[0])).To(ContainSubstring("https://example.org/new"))
		_, _, failures = planPackageMaintenance("update", []types.CrossPlatformApp{current})
		Expect(failures).To(HaveLen(1))
	})
	It("reports missing manifests instead of scheduling an upgrade", func() {
		DeferCleanup(providers.PinForTesting())
		ops, _, failures := planPackageMaintenance("upgrade", []types.CrossPlatformApp{app(nil)})
		Expect(ops).To(BeEmpty())
		Expect(failures).To(HaveLen(1))
		Expect(failures[0]).To(MatchError(ContainSubstring("plugin_unavailable")))
	})
	It("uses package aliases, remotes, option constraints and identity selectors", func() {
		pin(sdk.CatalogPolicy{Aliases: []string{"alternate"}, DefaultRemote: "public", Flags: []string{"--fast"}, Values: []string{"--kind"}, Short: map[string]string{"-k": "--kind"}, Choices: map[string][]string{"--kind": {"group", "package"}}, Selector: "--kind"})
		request, err := types.ResolvePackageInstall("other", "alternate install public -k group --fast tool", nil, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(request.Packages).To(Equal([]string{"tool"}))
		Expect(request.Options).To(Equal([]string{"--kind=group", "--fast"}))
		cfg := types.AppConfig{InstallMethod: "other", Packages: request.Packages, Options: request.Options}
		Expect(cfg.PackageQueryCommand()).To(Equal("other install '--kind=group' 'tool'"))
		_, err = types.ResolvePackageInstall("other", "other install -k invalid tool", nil, nil)
		Expect(err).To(HaveOccurred())
	})
	It("probes tracked applications and uses the declared removal identity", func() {
		pin(sdk.CatalogPolicy{ProbeTracked: true, QueryUninstall: true})
		original := nativeInstaller
		DeferCleanup(func() { nativeInstaller = original })
		nativeInstaller = func(ctx context.Context, name string) types.BaseInstaller {
			Expect(name).To(Equal("other"))
			Expect(installers.ItemScopeForTesting(ctx)).To(Equal("user"))
			return &mcpRecordingInstaller{}
		}
		tool := app(map[string]any{"packages": []string{"tool"}})
		tool.Install[0].Scope = "user"
		Expect(nativeApplicationInstalled(context.Background(), tool)).To(BeTrue())
		cfg := types.AppConfig{InstallMethod: "other", InstallCommand: "pkg.file", UninstallCommand: "tool"}
		Expect(cfg.PackageQueryCommand()).To(Equal("tool"))
	})
	It("uses the structured item protocol even for a simple package when requested", func() {
		pin(sdk.CatalogPolicy{Structured: true})
		opt := app(map[string]any{"packages": []string{"tool"}}).SelectedOption()
		Expect(opt.UsesStructuredItem(nil)).To(BeTrue())
	})
	It("refuses removal without a policy even when an uninstall command is present", func() {
		DeferCleanup(providers.PinForTesting())
		cfg := types.AppConfig{BaseConfig: types.BaseConfig{Name: "tool"}, InstallMethod: "curlpipe"}
		Expect(validateExplicitRemoval(cfg)).To(MatchError(ContainSubstring("devex plugin update package-manager-curlpipe")))
		cfg.UninstallCommand = "remove-tool"
		_, err := uninstallConfiguredApplication(context.Background(), cfg, &mcpRecordingInstaller{}, nil, false)
		Expect(err).To(MatchError(ContainSubstring("plugin_unavailable")))
	})
	It("reports missing metadata for hook-only definitions instead of a missing command", func() {
		DeferCleanup(providers.PinForTesting(providers.Provider{Name: "curlpipe"}))
		cfg := types.AppConfig{BaseConfig: types.BaseConfig{Name: "tool"}, InstallMethod: "curlpipe", PostInstall: []types.InstallCommand{{Shell: "echo ready"}}}
		Expect(cfg.Validate()).To(MatchError(ContainSubstring("missing catalog metadata")))
	})
	It("keeps an explicit container name separate from the query target", func() {
		cfg := types.AppConfig{InstallMethod: "docker", InstallCommand: "docker run --name pg16 postgres", UninstallCommand: "pg-old"}
		Expect(cfg.WithKindSelector(cfg.UninstallCommand)).To(Equal("pg-old"))
	})
	It("maps a custom scope and drops unrelated installation flags", func() {
		pin(sdk.CatalogPolicy{Maintenance: []string{"upgrade"}, ScopeOption: "--level", Values: []string{"--level"}, Flags: []string{"--fast"}})
		cfg := app(map[string]any{"packages": []string{"tool"}, "options": map[string]any{"flags": []string{"--level=machine", "--fast"}}})
		ops, _, failures := planPackageMaintenance("upgrade", []types.CrossPlatformApp{cfg})
		Expect(failures).To(BeEmpty())
		Expect(ops).To(HaveLen(1))
		req, err := maintenanceRequest(ops[0])
		Expect(err).NotTo(HaveOccurred())
		Expect(req.Options.Scope).To(Equal("machine"))
		Expect(ops[0].packages).To(Equal([]string{"tool"}))
	})
	It("requires explicit removal for script downloads", func() {
		pin(sdk.CatalogPolicy{ScriptDownload: true})
		cfg := types.AppConfig{BaseConfig: types.BaseConfig{Name: "tool"}, InstallMethod: "other"}
		Expect(validateExplicitRemoval(cfg)).To(HaveOccurred())
		cfg.UninstallCommand = "remove-tool"
		Expect(validateExplicitRemoval(cfg)).To(Succeed())
	})
	It("selects the system provider and protects its reserved packages", func() {
		pin(sdk.CatalogPolicy{Dependents: true, Protect: []string{"reserved-*"}})
		name := detectPackageManager(&platform.DetectionResult{OS: "linux", Distribution: "demo"})
		Expect(name).To(Equal("other"))
		manager := DependencyManager{packageManager: name}
		Expect(manager.IsSystemPackage("reserved-tool")).To(BeTrue())
		Expect(manager.IsSystemPackage("ordinary-tool")).To(BeFalse())
	})
	It("uses the system database only for methods sharing it", func() {
		manager := DependencyManager{packageManager: "system"}
		for _, method := range []string{"yum", "deb", "rpm"} {
			provider, ok := manager.dependencyProvider(method)
			Expect(ok).To(BeTrue(), method)
			Expect(provider).To(Equal("system"))
		}
		for _, method := range []string{"brew", "npm", "flatpak", "curlpipe", "plugin"} {
			_, ok := manager.dependencyProvider(method)
			Expect(ok).To(BeFalse(), method)
		}
	})
	DescribeTable("never asks a system manager about another package database", func(system, method, want string) {
		manager := DependencyManager{packageManager: system}
		provider, ok := manager.dependencyProvider(method)
		Expect(ok).To(BeTrue())
		Expect(provider).To(Equal(want))
	},
		Entry("yum on an apt host", "apt", "yum", ""),
		Entry("rpm on an apt host", "apt", "rpm", ""),
		Entry("deb on a dnf host", "dnf", "deb", ""),
		Entry("deb on an apt host", "apt", "deb", "apt"),
		Entry("yum on a dnf host", "dnf", "yum", "dnf"),
		Entry("rpm on a zypper host", "zypper", "rpm", "zypper"),
	)
	It("finds a dependents provider off its distro by its declared detect executable", func() {
		DeferCleanup(providers.PinForTesting(providers.Provider{Name: "other", Plugin: "package-manager-other", Platforms: []string{"linux"}, Roles: []string{"system-packages"}, Distributions: []string{"demo"}, Detect: []string{"other-install"}, CatalogKnown: true, Catalog: sdk.CatalogPolicy{Dependents: true}}))
		dir := GinkgoT().TempDir()
		GinkgoT().Setenv("PATH", dir)
		Expect(detectPackageManager(&platform.DetectionResult{OS: "linux", Distribution: "elsewhere"})).To(BeEmpty())
		executable := "other-install"
		if runtime.GOOS == "windows" {
			executable += ".exe"
		}
		Expect(os.WriteFile(filepath.Join(dir, executable), []byte("#!/bin/sh\n"), 0o755)).To(Succeed())
		Expect(detectPackageManager(&platform.DetectionResult{OS: "linux", Distribution: "elsewhere"})).To(Equal("other"))
	})
	It("carries both a declared kind selector and a scope option", func() {
		pin(sdk.CatalogPolicy{Values: []string{"--kind", "--level"}, Selector: "--kind", ScopeOption: "--level"})
		cfg := types.AppConfig{InstallMethod: "other", Packages: []string{"tool"}, Options: []string{"--kind=group", "--level=machine"}}
		Expect(cfg.PackageQueryCommand()).To(Equal("other install '--level=machine' '--kind=group' 'tool'"))
		Expect(cfg.WithKindSelector("other remove tool")).To(Equal("other remove tool '--level=machine' '--kind=group'"))
		Expect(cfg.WithKindSelector("other remove --kind package tool")).To(Equal("other remove --kind package tool '--level=machine'"))
	})
	It("quotes carried selectors with spaces or single quotes so they round-trip", func() {
		pin(sdk.CatalogPolicy{Values: []string{"--kind"}, Selector: "--kind"})

		withSpace := types.AppConfig{InstallMethod: "other", Options: []string{"--kind=app group"}}
		req, err := types.ResolvePackageInstall("other", withSpace.WithKindSelector("other remove tool"), nil, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(req.Packages).To(Equal([]string{"tool"}))
		Expect(req.Options).To(Equal([]string{"--kind=app group"}))

		withQuote := types.AppConfig{InstallMethod: "other", Options: []string{"--kind=app's group"}}
		req, err = types.ResolvePackageInstall("other", withQuote.WithKindSelector("other remove tool"), nil, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(req.Packages).To(Equal([]string{"tool"}))
		Expect(req.Options).To(Equal([]string{"--kind=app's group"}))
	})
	It("carries selector and scope options onto query_uninstall commands without duplicating existing ones", func() {
		pin(sdk.CatalogPolicy{QueryUninstall: true, Values: []string{"--kind", "--level"}, Selector: "--kind", ScopeOption: "--level"})

		cfg := types.AppConfig{
			InstallMethod:    "other",
			InstallCommand:   "pkg.file",
			UninstallCommand: "tool",
			Options:          []string{"--kind=group", "--level=machine"},
		}
		req, err := types.ResolvePackageInstall("other", cfg.PackageQueryCommand(), nil, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(req.Packages).To(Equal([]string{"tool"}))
		Expect(req.Options).To(Equal([]string{"--level=machine", "--kind=group"}))

		explicit := types.AppConfig{
			InstallMethod:    "other",
			InstallCommand:   "pkg.file",
			UninstallCommand: "--kind=package tool",
			Options:          []string{"--kind=group", "--level=machine"},
		}
		req, err = types.ResolvePackageInstall("other", explicit.PackageQueryCommand(), nil, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(req.Packages).To(Equal([]string{"tool"}))
		Expect(req.Options).To(Equal([]string{"--kind=package", "--level=machine"}))
	})
	It("shares a database lock and restricts retries to eligible operations", func() {
		pin(sdk.CatalogPolicy{Resource: "shared-db", Retry: "acquisition"})
		Expect(scheduler.ManagerResource("package-manager-other")).To(Equal("shared-db"))
		request := sdktest.NewRequest(sdk.CommandInstall).Item(sdk.PackagesItem{ID: "tool", Packages: []string{"tool"}}).Build()
		_, eligible := installretry.Eligible("package-manager-other", request)
		Expect(eligible).To(BeTrue())
		request.Command = sdk.CommandUninstall
		_, eligible = installretry.Eligible("package-manager-other", request)
		Expect(eligible).To(BeFalse())
	})
	It("exports compatible packages and honors container exclusions", func() {
		pin(sdk.CatalogPolicy{DebianPackages: true})
		apps := []types.CrossPlatformApp{app(map[string]any{"packages": []string{"tool"}})}
		result, err := devcontainer.Generate(apps, devcontainer.Options{})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.AptPackages).To(Equal([]string{"tool"}))
		pin(sdk.CatalogPolicy{DebianPackages: true, ContainerExclusion: "requires desktop"})
		result, err = devcontainer.Generate(apps, devcontainer.Options{})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.AptPackages).To(BeEmpty())
		Expect(result.Skipped).To(ContainElement(HaveField("Reason", "requires desktop")))
	})
	It("ensures the provider tool exactly once before its template applications", func() {
		pin(sdk.CatalogPolicy{EnsureTool: true})
		spec, err := templates.ConvertLegacyTemplateToSpec(templates.Template{Applications: []types.AppConfig{
			{BaseConfig: types.BaseConfig{Name: "one"}, InstallMethod: "other", Packages: []string{"one"}},
			{BaseConfig: types.BaseConfig{Name: "two"}, InstallMethod: "other", Packages: []string{"two"}},
		}})
		Expect(err).NotTo(HaveOccurred())
		steps := spec.Lifecycle[templates.LifecycleInstall]
		Expect(steps).To(HaveLen(3))
		Expect(steps[0].Plugin.Name).To(Equal("package-manager-other"))
		Expect(steps[0].Plugin.Command).To(Equal("ensure-installed"))
		Expect(steps[1].DependsOn).To(Equal([]string{steps[0].ID}))
		Expect(steps[2].DependsOn).To(Equal(steps[1].DependsOn))
	})
})
