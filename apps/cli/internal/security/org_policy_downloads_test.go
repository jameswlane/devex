package security

import (
	"context"
	"errors"

	"github.com/jameswlane/devex/apps/cli/internal/pluginschema"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// fakeDescriber answers describe with fixed downloads and records each request.
type fakeDescriber struct {
	fakeSchemas
	downloads []sdk.PlannedDownload
	err       error
	described []sdk.Request
	opts      sdk.PluginRunOptions
}

func (f *fakeDescriber) InstalledPlugins(context.Context) map[string]sdk.PluginMetadata { return nil }

func (f *fakeDescriber) DescribePlugin(_ context.Context, _ string, req sdk.Request, opts sdk.PluginRunOptions) (sdk.Description, error) {
	f.described = append(f.described, req)
	f.opts = opts
	return sdk.Description{Downloads: f.downloads}, f.err
}

var _ = Describe("URLs a plugin downloads only for some requests (#1540)", func() {
	const installer = "https://mise.jdx.dev/install.sh"
	var plugins *fakeDescriber
	ctx := context.Background()
	deny := &OrgPolicy{Version: "1", Sources: PolicyRules{Deny: []string{"https://mise.jdx.dev/"}}}
	allow := &OrgPolicy{Version: "1", Sources: PolicyRules{Allow: []string{"https://ok.example/"}}}
	install := sdk.NewRequest(sdk.CommandInstall)

	BeforeEach(func() {
		plugins = &fakeDescriber{
			fakeSchemas: fakeSchemas{docs: map[string]*pluginschema.Doc{
				"described": {Item: map[string]any{sdk.AnnotationDescribedSources: []any{sdk.CommandInstall}}},
				"older":     {Item: map[string]any{"type": "object"}},
			}},
			downloads: []sdk.PlannedDownload{{URL: installer}},
		}
	})

	It("defers missing module descriptions until the mandatory source check (#1791)", func() {
		req := sdk.NewRequest("powershell-modules")
		req.Options.AllowPartial = true
		plugins.docs["tool-shell"] = &pluginschema.Doc{Item: map[string]any{sdk.AnnotationDescribedSources: []any{req.Command}}}
		plugins.err = errors.New("incomplete lookup")
		SetSchemaLoader(plugins)
		DeferCleanup(func() { SetSchemaLoader(nil) })
		for _, policy := range []*OrgPolicy{deny, allow} {
			Expect(policy.CheckDescription(sdk.Description{Partial: true})).To(HaveOccurred())
			Expect(policy.CheckPlannedDownloads(ctx, "tool-shell", req, sdk.PluginRunOptions{})).To(Succeed())
			Expect(policy.CheckRequestDownloads(ctx, plugins, "tool-shell", req, sdk.PluginRunOptions{})).To(MatchError(ContainSubstring("incomplete lookup")))
			Expect(plugins.described[0].Options.AllowPartial).To(BeFalse())
		}
	})

	It("refuses a denied URL, and one outside the allow list", func() {
		Expect(deny.CheckRequestDownloads(ctx, plugins, "described", install, sdk.PluginRunOptions{})).To(MatchError(And(
			ContainSubstring("sources.deny"), ContainSubstring(installer))))
		Expect(allow.CheckRequestDownloads(ctx, plugins, "described", install, sdk.PluginRunOptions{})).To(MatchError(And(
			ContainSubstring("sources.allow"), ContainSubstring(installer))))
	})

	It("checks the URL of a download's checksum file too", func() {
		plugins.downloads = []sdk.PlannedDownload{{
			URL: "https://ok.example/tool", Verification: sdk.ArtifactVerification{ChecksumURL: "https://sums.example/SHA256SUMS"},
		}}
		Expect(allow.CheckRequestDownloads(ctx, plugins, "described", install, sdk.PluginRunOptions{})).To(MatchError(ContainSubstring("https://sums.example/SHA256SUMS")))
	})

	It("checks the URL of a download's signature too", func() {
		plugins.downloads = []sdk.PlannedDownload{{
			URL: "https://ok.example/tool", Verification: sdk.ArtifactVerification{SignatureURL: "https://keys.example/tool.sig"},
		}}
		Expect(allow.CheckRequestDownloads(ctx, plugins, "described", install, sdk.PluginRunOptions{})).To(MatchError(ContainSubstring("https://keys.example/tool.sig")))
	})

	It("passes an allow list when the request downloads nothing", func() {
		plugins.downloads = nil
		opts := sdk.PluginRunOptions{Dir: "work", Env: []string{"MISE_VERSION=1"}}
		Expect(allow.CheckRequestDownloads(ctx, plugins, "described", install, opts)).To(Succeed())
		Expect(plugins.described).To(HaveLen(1))
		Expect(plugins.opts).To(Equal(opts), "the plugin answers for the directory and environment it will run in")
	})

	It("asks only about commands the plugin's schema names", func() {
		Expect(deny.CheckRequestDownloads(ctx, plugins, "older", install, sdk.PluginRunOptions{})).To(Succeed())
		Expect(deny.CheckRequestDownloads(ctx, plugins, "missing", install, sdk.PluginRunOptions{})).To(Succeed())
		Expect(deny.CheckRequestDownloads(ctx, plugins, "described", sdk.NewRequest("uninstall"), sdk.PluginRunOptions{})).To(Succeed())
		Expect((*OrgPolicy)(nil).CheckRequestDownloads(ctx, plugins, "described", install, sdk.PluginRunOptions{})).To(Succeed())
		Expect((&OrgPolicy{Version: "1"}).CheckRequestDownloads(ctx, plugins, "described", install, sdk.PluginRunOptions{})).To(Succeed())
		Expect(plugins.described).To(BeEmpty())
	})

	It("refuses to run a request the plugin can't describe, but not to plan it", func() {
		plugins.err = errors.New("broken")
		SetSchemaLoader(plugins)
		DeferCleanup(func() { SetSchemaLoader(nil) })
		Expect(allow.CheckRequestDownloads(ctx, plugins, "described", install, sdk.PluginRunOptions{})).To(MatchError(And(
			ContainSubstring("could not say what it would download"), ContainSubstring("broken"))))
		Expect(allow.CheckPlannedDownloads(ctx, "described", install, sdk.PluginRunOptions{})).To(Succeed())
		plugins.err = nil
		Expect(allow.CheckPlannedDownloads(ctx, "described", install, sdk.PluginRunOptions{})).To(MatchError(ContainSubstring("sources.allow")))
	})

	It("runs no plugin to plan when the schema loader only reads", func() {
		SetSchemaLoader(&plugins.fakeSchemas)
		DeferCleanup(func() { SetSchemaLoader(nil) })
		Expect(PlanDescriber()).To(BeNil())
		Expect(deny.CheckPlannedDownloads(ctx, "described", install, sdk.PluginRunOptions{})).To(Succeed())
		Expect(plugins.described).To(BeEmpty())
	})
})
