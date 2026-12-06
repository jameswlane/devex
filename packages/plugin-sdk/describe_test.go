package sdk_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

type describeFixtureSettings struct {
	Global bool `json:"global,omitempty"`
}

func newDescribingProvider(installed bool) *sdk.Provider[sdk.PackagesItem, describeFixtureSettings] {
	run := func(ctx context.Context, target string, changes *sdk.Changes) error {
		if target != "ensure-installed" {
			return fmt.Errorf("unknown command: %s", target)
		}
		if installed {
			return nil
		}
		changes.Download(sdk.PlannedDownload{URL: "https://example.com/install.sh", Verification: sdk.ArtifactVerification{Policy: "required", SHA256: "abc"}})
		if err := changes.Do(sdk.PlannedAction{Kind: sdk.ActionPackage, Target: "fixture-tool", Scope: sdk.ScopeSystem}, func() error {
			return sdk.ExecCommandWithContext(ctx, false, "apt-get", "install", "-y", "fixture-tool")
		}); err != nil {
			return err
		}
		rc := filepath.Join(os.Getenv("HOME"), ".bashrc")
		if err := changes.Do(sdk.PlannedAction{Kind: sdk.ActionFile, Target: rc, Scope: sdk.ScopeUser, Detail: "append activation"}, func() error {
			return os.WriteFile(rc, []byte("activate\n"), 0o600)
		}); err != nil {
			return err
		}
		changes.Note("open a new shell to use fixture-tool")
		return nil
	}

	p := sdk.NewProvider[sdk.PackagesItem, describeFixtureSettings](sdk.PluginInfo{Name: "fixture"})
	p.Handle("ensure-installed", func(ctx context.Context, _ *sdk.CommandContext, _ []sdk.PackagesItem, _ describeFixtureSettings) ([]sdk.Result, error) {
		changes := sdk.NewChanges(false)
		if err := run(ctx, "ensure-installed", changes); err != nil {
			return nil, err
		}
		return []sdk.Result{{Item: "fixture-tool", Status: sdk.StatusInstalled}}, nil
	})
	p.HandleDescribe(func(ctx context.Context, _ *sdk.CommandContext, target string, _ []sdk.PackagesItem, settings describeFixtureSettings) (sdk.Description, error) {
		if target != "ensure-installed" {
			return sdk.Description{}, sdk.ErrDescribeUnsupported
		}
		changes := sdk.NewChanges(true)
		if err := run(ctx, target, changes); err != nil {
			return sdk.Description{}, err
		}
		var args []string
		if settings.Global {
			args = []string{"--global"}
		}
		return changes.Description("fixture", target, args), nil
	})
	return p
}

var _ = Describe("Describe contract", func() {
	var recorder *sdktest.Recorder

	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), "apt-get")
	})

	It("describes the changes without making them", func() {
		provider := newDescribingProvider(false)
		req := sdktest.NewRequest("ensure-installed").Settings(describeFixtureSettings{Global: true}).Build()

		description, err := sdktest.DescribeProvider(context.Background(), provider, req)
		Expect(err).NotTo(HaveOccurred())
		rc := filepath.Join(os.Getenv("HOME"), ".bashrc")
		Expect(description).To(Equal(sdk.Description{
			SchemaVersion: sdk.DescriptionSchemaVersion,
			Plugin:        "fixture",
			Command:       "ensure-installed",
			Args:          []string{"--global"},
			Actions: []sdk.PlannedAction{
				{Kind: sdk.ActionPackage, Target: "fixture-tool", Scope: sdk.ScopeSystem},
				{Kind: sdk.ActionFile, Target: rc, Scope: sdk.ScopeUser, Detail: "append activation"},
			},
			Downloads: []sdk.PlannedDownload{{URL: "https://example.com/install.sh", Verification: sdk.ArtifactVerification{Policy: "required", SHA256: "abc"}}},
			Notes:     []string{"open a new shell to use fixture-tool"},
		}))

		Expect(recorder.Calls("apt-get")).To(BeEmpty())
		Expect(rc).NotTo(BeAnExistingFile())
	})

	It("runs the same changes when executing", func() {
		provider := newDescribingProvider(false)
		resp, err := sdktest.RunProvider(context.Background(), provider, sdktest.NewRequest("ensure-installed").Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(1))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
		Expect(recorder.Calls("apt-get")).To(Equal([]sdktest.Call{{Args: []string{"install", "-y", "fixture-tool"}}}))
		Expect(filepath.Join(os.Getenv("HOME"), ".bashrc")).To(BeAnExistingFile())
	})

	It("reports already_satisfied when nothing would change", func() {
		provider := newDescribingProvider(true)
		description, err := sdktest.DescribeProvider(context.Background(), provider, sdktest.NewRequest("ensure-installed").Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(description.AlreadySatisfied).To(BeTrue())
		Expect(description.Actions).To(BeEmpty())
	})

	It("returns ErrDescribeUnsupported for commands it cannot describe", func() {
		provider := newDescribingProvider(false)
		_, err := sdktest.DescribeProvider(context.Background(), provider, sdktest.NewRequest("uninstall").Build())
		Expect(err).To(MatchError(sdk.ErrDescribeUnsupported))
	})

	It("returns ErrDescribeUnsupported for providers without HandleDescribe", func() {
		plain := sdk.NewProvider[sdk.PackagesItem, struct{}](sdk.PluginInfo{Name: "plain"})
		_, err := sdktest.DescribeProvider(context.Background(), plain, sdktest.NewRequest("install").Build())
		Expect(err).To(MatchError(sdk.ErrDescribeUnsupported))
	})

	It("advertises describe support in Provider.Info()", func() {
		describing := newDescribingProvider(false)
		plain := sdk.NewProvider[sdk.PackagesItem, struct{}](sdk.PluginInfo{Name: "plain"})
		Expect(describing.Info().SupportsDescribe).To(BeTrue())
		Expect(plain.Info().SupportsDescribe).To(BeFalse())

		data, err := json.Marshal(plain.Info())
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).NotTo(ContainSubstring("supports_describe"))
	})
})

var _ = Describe("ParseDescription", func() {
	valid := func() sdk.Description {
		return sdk.Description{
			SchemaVersion: sdk.DescriptionSchemaVersion,
			Plugin:        "p",
			Command:       "c",
			Actions:       []sdk.PlannedAction{{Kind: sdk.ActionService, Target: "docker", Scope: sdk.ScopeSystem}},
			Downloads:     []sdk.PlannedDownload{{URL: "https://example.com/x"}},
		}
	}
	parse := func(description sdk.Description) error {
		data, err := json.Marshal(description)
		Expect(err).NotTo(HaveOccurred())
		_, err = sdk.ParseDescription(data)
		return err
	}

	It("accepts a valid description", func() {
		Expect(parse(valid())).To(Succeed())
	})

	DescribeTable("rejects invalid descriptions",
		func(mutate func(*sdk.Description), message string) {
			description := valid()
			mutate(&description)
			Expect(parse(description)).To(MatchError(ContainSubstring(message)))
		},
		Entry("newer schema", func(d *sdk.Description) { d.SchemaVersion = 2 }, "schema_version 2"),
		Entry("missing plugin", func(d *sdk.Description) { d.Plugin = "" }, "needs plugin"),
		Entry("no changes but not satisfied", func(d *sdk.Description) { d.Actions, d.Downloads = nil, nil }, "lists no changes"),
		Entry("satisfied with changes", func(d *sdk.Description) { d.AlreadySatisfied = true }, "already_satisfied"),
		Entry("unknown kind", func(d *sdk.Description) { d.Actions[0].Kind = "reboot" }, `unknown kind "reboot"`),
		Entry("unknown scope", func(d *sdk.Description) { d.Actions[0].Scope = "root" }, `unknown scope "root"`),
		Entry("empty target", func(d *sdk.Description) { d.Actions[0].Target = " " }, "empty target"),
		Entry("bad download URL", func(d *sdk.Description) { d.Downloads[0].URL = "file:///etc/passwd" }, "invalid URL"),
	)

	It("rejects malformed JSON", func() {
		_, err := sdk.ParseDescription([]byte("Installing...\n{"))
		Expect(err).To(MatchError(ContainSubstring("invalid description JSON")))
	})
})
