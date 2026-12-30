package tui

import (
	"bytes"
	"errors"
	"path/filepath"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"
)

var _ = Describe("Windows terminal selection", func() {
	plugins := map[string]sdk.PluginMetadata{"package-manager-winget": {PluginInfo: sdk.PluginInfo{Commands: []sdk.PluginCommand{{
		Name: sdk.CommandInstall, Privilege: &sdk.OperationPrivilege{Scope: sdk.ScopeUser}, ScopePrivileges: map[string]*sdk.OperationPrivilege{"machine": {Scope: sdk.ScopeSystem}, "system": {Scope: sdk.ScopeSystem}},
	}}}}}
	app := func(name, scope string, flags ...string) types.CrossPlatformApp {
		return types.CrossPlatformApp{Name: name, Install: []types.InstallOption{{Provider: "winget", Scope: scope, Config: map[string]any{"packages": []string{"Example." + name}, "options": map[string]any{"flags": flags}}}}}
	}
	absent := func(types.CrossPlatformApp) bool { return false }
	BeforeEach(func() {
		DeferCleanup(types.PinCatalogOSForTesting("windows"))
		viper.Reset()
		DeferCleanup(viper.Reset)
	})
	It("honors both overrides in a regular terminal and reverses the selection when elevated", func() {
		editor := app("Editor", "system", "--scope=user")
		browser := app("Browser", "user", "--scope", "machine")
		apps := []types.CrossPlatformApp{editor, browser}
		normal := splitTerminalInstalls(apps, false, plugins, absent)
		Expect(normal.Ready).To(Equal([]types.CrossPlatformApp{editor}))
		Expect(normal.Other).To(Equal([]string{"Browser"}))
		admin := splitTerminalInstalls(apps, true, plugins, absent)
		Expect(admin.Ready).To(Equal([]types.CrossPlatformApp{browser}))
		var out bytes.Buffer
		Expect(admin.Report(&out, nil)).To(MatchError(ErrPendingInstalls))
		Expect(out.String()).To(ContainSubstring("regular terminal: Editor"))
	})
	It("defers transitive dependents and prints PowerShell commands in dependency order", func() {
		root := app("Root", "user")
		root.DependsOn = []string{"Middle"}
		middle := app("Middle", "user")
		middle.DependsOn = []string{"O'Brien"}
		base := app("O'Brien", "system")
		other := app("Independent", "user")
		plan := splitTerminalInstalls([]types.CrossPlatformApp{root, middle, base, other}, false, plugins, absent)
		Expect(plan.Ready).To(Equal([]types.CrossPlatformApp{other}))
		cfg := filepath.Join(GinkgoT().TempDir(), "O'Brien config.yaml")
		viper.Set("config", cfg)
		var out bytes.Buffer
		failure := errors.New("install failed")
		Expect(plan.Report(&out, failure)).To(BeIdenticalTo(failure))
		text := out.String()
		Expect(strings.Count(text, "devex install")).To(Equal(2))
		Expect(text).To(ContainSubstring("--config '" + strings.ReplaceAll(cfg, "'", "''") + "' -- 'O''Brien'"))
		Expect(text).To(ContainSubstring("Then return to regular terminal: Middle, Root"))
		Expect(strings.Index(text, "Run as administrator")).To(BeNumerically("<", strings.Index(text, "Then return")))
	})
	DescribeTable("checks installed dependents only when a dependency would stop them", func(conflict bool) {
		base := app("Base", "system")
		if conflict {
			base.Hooks.PostInstall = []types.InstallCommand{{Shell: "echo user"}}
		}
		editor := app("Editor", "user")
		editor.DependsOn = []string{"Base"}
		extension := app("Extension", "user")
		extension.DependsOn = []string{"Editor"}
		var checked []string
		plan := splitTerminalInstalls([]types.CrossPlatformApp{extension, editor, base}, false, plugins, func(candidate types.CrossPlatformApp) bool {
			checked = append(checked, candidate.Name)
			return candidate.Name == "Editor"
		})
		Expect(plan.Present).To(Equal([]string{"Editor"}))
		Expect(checked).To(Equal([]string{"Base", "Editor"}))
		Expect(plan.Ready).To(Equal([]types.CrossPlatformApp{extension}))
		Expect(plan.Blocked).To(BeEmpty())
		if conflict {
			Expect(plan.Refused).To(HaveLen(1))
			Expect(plan.Refused[0].Name).To(Equal("Base"))
		} else {
			Expect(plan.Other).To(Equal([]string{"Base"}))
		}
	}, Entry("refused prerequisite", true), Entry("deferred prerequisite", false))

	It("skips only verified packages and unblocks their dependents on repeat", func() {
		editor := app("Editor", "user")
		editor.DependsOn = []string{"Browser"}
		browser := app("Browser", "system")
		checked := []string{}
		plan := splitTerminalInstalls([]types.CrossPlatformApp{editor, browser}, false, plugins, func(a types.CrossPlatformApp) bool { checked = append(checked, a.Name); return true })
		Expect(checked).To(Equal([]string{"Browser"}))
		Expect(plan.Present).To(Equal(checked))
		Expect(plan.Ready).To(Equal([]types.CrossPlatformApp{editor}))
		Expect(plan.Report(&bytes.Buffer{}, nil)).To(Succeed())
	})
	It("keeps typographic quotes inside the PowerShell string", func() {
		Expect(powershellQuote("a\u2019 ; Write-Output INJECTED ; \u2018b")).To(Equal("'a\u2019\u2019 ; Write-Output INJECTED ; \u2018\u2018b'"))
		Expect(powershellQuote("\u201a'\u201b")).To(Equal("'\u201a\u201a''\u201b\u201b'"))
	})
	It("pins the planned channel and installs dependencies first", func() {
		channel := func(name, id string, deps ...string) types.CrossPlatformApp {
			a := app(name, "system")
			a.DependsOn = deps
			other := a.Install[0]
			other.ID = "nightly"
			a.Install = append(a.Install, other)
			selected, err := a.WithChannel(id)
			Expect(err).NotTo(HaveOccurred())
			return selected
		}
		apps := []types.CrossPlatformApp{channel("Editor", "nightly", "Runtime"), channel("Runtime", "winget"), app("Browser", "system")}
		plan := splitTerminalInstalls(apps, false, plugins, absent)
		Expect(plan.Other).To(Equal([]string{"Runtime", "Editor", "Browser"}))
		var out bytes.Buffer
		Expect(plan.Report(&out, nil)).To(MatchError(ErrPendingInstalls))
		Expect(out.String()).To(HaveSuffix("devex install --channel 'winget' -- 'Runtime'\ndevex install --channel 'nightly' -- 'Editor'\ndevex install -- 'Browser'\n"))

		viper.Set("channel", "nightly")
		out.Reset()
		Expect(splitTerminalInstalls(apps, false, plugins, absent).Report(&out, nil)).To(MatchError(ErrPendingInstalls))
		Expect(out.String()).To(HaveSuffix("devex install --channel 'winget' -- 'Browser'\n"))
	})
	It("reports a run that could not be recorded as a failure", func() {
		recordErr := errors.New("state database is locked")
		err := JoinRecordError(ErrPendingInstalls, recordErr)
		Expect(err).To(MatchError(recordErr))
		Expect(errors.Is(err, ErrPendingInstalls)).To(BeFalse())
		Expect(JoinRecordError(ErrPendingInstalls, nil)).To(MatchError(ErrPendingInstalls))
	})
	It("requires affirmative native evidence for every requested ID", func() {
		ids := []string{"A", "B"}
		a := sdk.Result{Item: "A", Status: sdk.StatusInstalled}
		b := sdk.Result{Item: "B", Status: sdk.StatusInstalled}
		Expect(confirmedPackages(ids, []sdk.Result{b, a})).To(BeTrue())
		for _, results := range [][]sdk.Result{nil, {a}, {a, a}, {a, {Item: "B", Status: sdk.StatusNotInstalled}}} {
			Expect(confirmedPackages(ids, results)).To(BeFalse())
		}
	})
})
