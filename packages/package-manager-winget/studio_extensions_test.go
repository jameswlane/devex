package main_test

import (
	"context"
	"os"
	"strings"

	main "github.com/jameswlane/devex/packages/package-manager-winget"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const (
	community  = "Microsoft.VisualStudio.2022.Community"
	marketName = "vsext.RegexMatchVisualizer"
	vsix       = "RegexMatchVisualizer.29d15448-6b97-42e5-97c7-bb12ded13b89"
)

func extensionRequest(product string, extensions any, base bool) sdk.Request {
	vs := map[string]any{"extensions": extensions}
	if base {
		vs["workloads"] = []string{workload}
	}
	return sdktest.NewRequest(sdk.CommandInstall).Scope("system").Item(map[string]any{
		"id": "IDE", "packages": []string{product}, "visual_studio": vs,
	}).Build()
}

func extension(name, id string) map[string]string {
	return map[string]string{"name": name, "vsix_id": id}
}

var _ = Describe("Visual Studio extensions", func() {
	var plugin *main.WingetPlugin
	BeforeEach(func() {
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())
		DeferCleanup(main.UseInstallerDirectory(GinkgoT().TempDir()))
		plugin = main.NewWingetPlugin()
	})
	valid := extension(marketName, vsix)
	DescribeTable("rejects unsafe or incomplete extensions", func(product string, base bool, extensions []map[string]string, message string) {
		req := extensionRequest(product, extensions, base)
		_, err := plugin.ExecuteRequest(context.Background(), req, nil)
		Expect(err).To(MatchError(ContainSubstring(message)))
	}, Entry("Build Tools", buildTools, true, []map[string]string{valid}, "BuildTools"),
		Entry("no base", community, false, []map[string]string{valid}, "at least one"),
		Entry("empty", community, true, []map[string]string{}, "empty"),
		Entry("unknown field", community, true, []map[string]string{{"url": "file.vsix"}}, "unknown field"),
		Entry("name missing", community, true, []map[string]string{{"vsix_id": vsix}}, "name"),
		Entry("URL", community, true, []map[string]string{extension("https://example.org", vsix)}, "name"),
		Entry("multiple dots", community, true, []map[string]string{extension("a.b.c", vsix)}, "name"),
		Entry("query", community, true, []map[string]string{extension("a.b&x=2", vsix)}, "name"),
		Entry("id missing", community, true, []map[string]string{{"name": marketName}}, "vsix_id"),
		Entry("unsafe id", community, true, []map[string]string{extension(marketName, "test/path")}, "vsix_id"),
		Entry("long id", community, true, []map[string]string{extension(marketName, strings.Repeat("x", 256))}, "vsix_id"),
		Entry("duplicate name", community, true, []map[string]string{valid, extension(strings.ToUpper(marketName), "other")}, "duplicate"),
		Entry("duplicate id", community, true, []map[string]string{valid, extension("a.b", strings.ToUpper(vsix))}, "duplicate"))
	It("previews both commands without creating a file", func() {
		dir := GinkgoT().TempDir()
		for _, key := range []string{"TEMP", "TMP", "TMPDIR"} {
			GinkgoT().Setenv(key, dir)
		}
		req := extensionRequest(community, []map[string]string{valid, extension("Dev-Tools.Editor_1", "29d15448-6b97-42e5-97c7-bb12ded13b89")}, true)
		desc, err := sdktest.DescribeProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.Actions).To(HaveLen(2))
		Expect(desc.Actions[0].Detail).NotTo(ContainSubstring("--config"))
		Expect(desc.Actions[1].Detail).To(And(ContainSubstring("<new installation>"), ContainSubstring("<temporary .vsconfig>")))
		Expect(desc.Notes).To(ContainElements("Extension: "+marketName, "Extensions install for all users of this computer. Visual Studio Installer refuses unsigned ones.", desc.Actions[0].Detail, desc.Actions[1].Detail))
		req.Options.DryRun = true
		_, err = plugin.ExecuteRequest(context.Background(), req, nil)
		Expect(err).NotTo(HaveOccurred())
		files, err := os.ReadDir(dir)
		Expect(err).NotTo(HaveOccurred())
		Expect(files).To(BeEmpty())
	})
})
