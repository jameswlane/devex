package main_test

import (
	"context"
	"strings"

	main "github.com/jameswlane/devex/packages/package-manager-winget"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const (
	buildTools = "Microsoft.VisualStudio.2022.BuildTools"
	workload   = "Microsoft.VisualStudio.Workload.VCTools"
	component  = "Microsoft.VisualStudio.Component.VC.Tools.x86.x64"
)

func studioRequest(command string) sdk.Request {
	return sdktest.NewRequest(command).Scope("system").Item(main.WingetItem{
		PackagesItem: sdk.PackagesItem{ID: "Build Essential", Packages: []string{buildTools}},
		VisualStudio: &main.VisualStudio{Workloads: []string{workload}, Components: []string{component}},
	}).Build()
}

var _ = Describe("Visual Studio validation", func() {
	var plugin *main.WingetPlugin
	BeforeEach(func() {
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())
		DeferCleanup(main.UseInstallerDirectory(GinkgoT().TempDir()))
		plugin = main.NewWingetPlugin()
	})
	DescribeTable("rejects invalid lists before any command", func(field string, ids []string, message string) {
		req := sdktest.NewRequest(sdk.CommandInstall).Scope("machine").Item(map[string]any{"packages": []string{buildTools}, "visual_studio": map[string]any{field: ids}}).Build()
		_, err := plugin.ExecuteRequest(context.Background(), req, nil)
		Expect(err).To(MatchError(ContainSubstring(message)))
	},
		Entry("empty work list", "workloads", []string{}, "empty lists"),
		Entry("empty component list", "components", []string{}, "empty lists"),
		Entry("misplaced workload", "components", []string{workload}, "in visual_studio.workloads"),
		Entry("component in workloads", "workloads", []string{component}, "requires Microsoft.VisualStudio.Workload."),
		Entry("case-insensitive duplicate", "components", []string{"android", "Android"}, "duplicate"),
		Entry("duplicate workloads", "workloads", []string{workload, workload}, "duplicate"),
		Entry("unchecked switch", "override", []string{"--add anything"}, "unknown field"),
		Entry("recommended", "include_recommended", []string{"yes"}, "unknown field"))
	for _, id := range []string{"", "-add", "a b", "a\tb", "a'b", `a"b`, "a;b", "a.", "a..b", ".a", "a_b", strings.Repeat("a", 129)} {
		It("rejects malformed ID "+id, func() {
			req := sdktest.NewRequest(sdk.CommandInstall).Scope("machine").Item(map[string]any{"packages": []string{buildTools}, "visual_studio": map[string]any{"components": []string{id}}}).Build()
			_, err := plugin.ExecuteRequest(context.Background(), req, nil)
			Expect(err).To(MatchError(ContainSubstring("invalid Visual Studio ID")))
		})
	}
	DescribeTable("refuses options that bypass the install option", func(key string, value any) {
		req := sdktest.NewRequest(sdk.CommandInstall).Scope("system").Item(map[string]any{"packages": []string{buildTools}, "visual_studio": map[string]any{"components": []string{"android"}}, "options": map[string]any{key: value}}).Build()
		_, err := sdktest.DescribeProvider(context.Background(), plugin, req)
		Expect(err).To(MatchError(And(ContainSubstring("options."+key), ContainSubstring("scope: system"))))
	}, Entry("empty flags", "flags", []string{}), Entry("scope flags", "flags", []string{"--scope=machine"}), Entry("custom uninstaller", "uninstall_command", "anything"), Entry("native scope", "scope", "machine"))

	It("does not take administrator scope from global winget settings", func() {
		req := studioRequest(sdk.CommandInstall)
		req.Options.Scope = ""
		req.Settings = []byte("{\"scope\":\"machine\"}")
		_, err := plugin.ExecuteRequest(context.Background(), req, nil)
		Expect(err).To(MatchError(ContainSubstring("scope: system")))
	})
	It("requires one or more IDs", func() {
		req := sdktest.NewRequest(sdk.CommandIsInstalled).Item(map[string]any{"packages": []string{buildTools}, "visual_studio": map[string]any{}}).Build()
		_, err := plugin.ExecuteRequest(context.Background(), req, nil)
		Expect(err).To(MatchError(ContainSubstring("at least one")))
	})
	for _, packages := range [][]string{nil, {"Git.Git"}, {buildTools, buildTools}, {"Microsoft.VisualStudio.2019.Community"}} {
		It("names supported products for "+strings.Join(packages, " "), func() {
			req := sdktest.NewRequest(sdk.CommandInstall).Item(map[string]any{"packages": packages, "visual_studio": map[string]any{"components": []string{"android"}}}).Build()
			_, err := plugin.ExecuteRequest(context.Background(), req, nil)
			Expect(err).To(MatchError(And(ContainSubstring("exactly one"), ContainSubstring(buildTools), ContainSubstring("Microsoft.VisualStudio.Enterprise"))))
		})
	}
	for _, command := range []string{sdk.CommandInstall, sdk.CommandEnsureInstalled, sdk.CommandUninstall, sdk.CommandUpgrade} {
		It("requires machine scope for "+command, func() {
			for _, scope := range []string{"", "user"} {
				req := studioRequest(command)
				req.Options.Scope = scope
				results, err := plugin.ExecuteRequest(context.Background(), req, nil)
				Expect(results).To(HaveLen(1))
				Expect(results[0].Data).To(MatchJSON(`{"reason":"administrator_rights"}`))
				Expect(err).To(MatchError(And(ContainSubstring("scope: system"), ContainSubstring("Run as administrator"))))
			}
		})
	}
	DescribeTable("shows the edition licence before the command", func(edition, summary, path22, path26 string) {
		for prefix, path := range map[string]string{"2022.": "vs2022-ga-" + path22, "": "vs2026-ga-" + path26} {
			req := sdktest.NewRequest(sdk.CommandInstall).Item(map[string]any{
				"packages": []string{"Microsoft.VisualStudio." + prefix + edition}, "visual_studio": map[string]any{"workloads": []string{workload}},
			}).Build()
			desc, err := sdktest.DescribeProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(desc.Notes[len(desc.Notes)-2]).To(And(HavePrefix("Licence: "+summary), HaveSuffix(" Terms: visualstudio.microsoft.com/license-terms/"+path+"/")))
			Expect(desc.Notes[len(desc.Notes)-1]).To(Equal(desc.Actions[0].Detail))
		}
	}, Entry("Build Tools", "BuildTools", "needs a licence", "diagnosticbuildtools", "diagnostic-buildtools"),
		Entry("Community", "Community", "free for individuals", "community", "community"),
		Entry("Professional", "Professional", "paid, per user", "proenterprise", "pro-enterprise"),
		Entry("Enterprise", "Enterprise", "paid, per user", "proenterprise", "pro-enterprise"))

	It("allows component-only and workload-only previews for all supported editions", func() {
		for _, prefix := range []string{"Microsoft.VisualStudio.", "Microsoft.VisualStudio.2022."} {
			for _, edition := range []string{"BuildTools", "Community", "Professional", "Enterprise"} {
				for field, id := range map[string]string{"workloads": workload, "components": "android"} {
					req := sdktest.NewRequest(sdk.CommandInstall).Item(map[string]any{"packages": []string{prefix + edition}, "visual_studio": map[string]any{field: []string{id}}}).Build()
					desc, err := sdktest.DescribeProvider(context.Background(), plugin, req)
					Expect(err).NotTo(HaveOccurred())
					Expect(desc.Actions[0].Scope).To(Equal(sdk.ScopeSystem))
					Expect(desc.Actions[0].Detail).To(ContainSubstring("--add " + id))
				}
			}
		}
	})
})
