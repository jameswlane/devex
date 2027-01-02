package sdk_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
)

type cancelOnReady struct{ cancel context.CancelFunc }

func (w cancelOnReady) Write(data []byte) (int, error) {
	if bytes.Contains(data, []byte("ready")) {
		w.cancel()
	}
	return len(data), nil
}

var _ = Describe("Sample provider plugin", func() {
	var (
		binaryPath string
		installDir string
	)

	BeforeEach(func() {
		binDir := testhost.TempDir(GinkgoT())
		binaryName := "devex-plugin-package-manager-sample"
		if runtime.GOOS == "windows" {
			binaryName += ".exe"
		}
		binaryPath = filepath.Join(binDir, binaryName)
		installDir = filepath.Join(GinkgoT().TempDir(), "markers")

		buildCmd := exec.Command("go", "build", "-o", binaryPath, "./testdata/sample-provider")
		output, err := buildCmd.CombinedOutput()
		Expect(err).NotTo(HaveOccurred(), "failed to build sample provider: %s", string(output))
	})

	DescribeTable("recognizes a stopped sdk.Serve description (#1791)", func(manual bool) {
		req := sdktest.NewRequest(sdk.CommandDescribe).TargetCommand("stall-preview").Item(sdk.PackagesItem{ID: "slow"}).DryRun(true).Build()
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		opts := sdk.PluginRunOptions{}
		want := context.DeadlineExceeded
		if manual {
			opts.IO.Stderr = cancelOnReady{cancel}
			want = context.Canceled
		}
		_, err := sdktest.RunBinary(ctx, binaryPath, req, opts)
		Expect(err).To(MatchError(want))
	}, Entry("at its deadline", false), Entry("when cancelled", true))

	It("advertises the documented protocol v2 manifest via --plugin-info", func() {
		info, err := sdktest.PluginInfo(context.Background(), binaryPath)
		Expect(err).NotTo(HaveOccurred())

		Expect(info.APIVersion).To(Equal(sdk.APIVersion))
		Expect(info.Name).To(Equal("package-manager-sample"))
		Expect(info.Version).To(Equal("0.1.0"))
		Expect(info.Provides).To(Equal([]string{"sample"}))
		Expect(info.Roles).To(Equal([]string{"sample-tools"}))
		Expect(info.Requires).To(BeEmpty())
		Expect(info.Schemas).To(Equal([]string{"item", "settings"}))
		Expect(info.SupportsDescribe).To(BeTrue())

		Expect(sdktest.CommandNames(info)).To(ConsistOf(
			sdk.CommandEnsureInstalled,
			sdk.CommandInstall,
			sdk.CommandUninstall,
			sdk.CommandIsInstalled,
			sdk.CommandList,
			sdk.CommandDescribe,
			sdk.CommandSchema,
		))
	})

	It("generates item and settings JSON schemas with DevEx annotations", func() {
		out, err := exec.Command(binaryPath, "--schema").Output()
		Expect(err).NotTo(HaveOccurred())

		var doc sdk.ConfigSchema
		Expect(json.Unmarshal(out, &doc)).To(Succeed())
		Expect(doc.Dialect).To(Equal(sdk.SchemaDialect))
		Expect(doc.Title).To(Equal("package-manager-sample"))
		Expect(doc.Version).To(Equal("0.1.0"))

		itemProps, ok := doc.Properties.Item["properties"].(map[string]any)
		Expect(ok).To(BeTrue())
		Expect(doc.Properties.Item["additionalProperties"]).To(BeFalse())
		Expect(itemProps).To(SatisfyAll(
			HaveKey("id"),
			HaveKey("packages"),
			HaveKey("options"),
			HaveKey("channel"),
			HaveKey("source_url"),
		))

		channelProp := itemProps["channel"].(map[string]any)
		Expect(channelProp["type"]).To(Equal("string"))
		Expect(channelProp["enum"]).To(ConsistOf("stable", "beta"))

		sourceProp := itemProps["source_url"].(map[string]any)
		Expect(sourceProp["type"]).To(Equal("string"))
		Expect(sourceProp[sdk.AnnotationSource]).To(Equal("url"))

		settingsProps, ok := doc.Properties.Settings["properties"].(map[string]any)
		Expect(ok).To(BeTrue())
		Expect(doc.Properties.Settings["additionalProperties"]).To(BeFalse())
		Expect(settingsProps).To(SatisfyAll(
			HaveKey("enabled"),
			HaveKey("mirror"),
			HaveKey("token"),
			HaveKey("install_dir"),
		))

		enabledProp := settingsProps["enabled"].(map[string]any)
		Expect(enabledProp["type"]).To(Equal("boolean"))
		Expect(enabledProp[sdk.AnnotationCLIOwned]).To(BeTrue())

		mirrorProp := settingsProps["mirror"].(map[string]any)
		Expect(mirrorProp[sdk.AnnotationSource]).To(Equal("url"))

		tokenProp := settingsProps["token"].(map[string]any)
		Expect(tokenProp[sdk.AnnotationSecret]).To(BeTrue())

		// The schema command over the v2 file transport returns the same document.
		req := sdktest.NewRequest(sdk.CommandSchema).Build()
		resp, err := sdktest.RunBinary(context.Background(), binaryPath, req, sdk.PluginRunOptions{})
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(1))
		Expect(resp.Results[0].Data).To(MatchJSON(out))
	})

	It("handles install, is-installed, ensure-installed, list, describe, and uninstall over v2 transport", func() {
		ctx := context.Background()
		settings := map[string]any{
			"mirror":      "https://packages.example.com",
			"token":       "secret-token-value",
			"install_dir": installDir,
		}
		item := map[string]any{
			"id":       "widget",
			"packages": []string{"widget"},
			"channel":  "beta",
		}

		// Before install: is-installed reports not_installed.
		checkReq := sdktest.NewRequest(sdk.CommandIsInstalled).
			Item(item).
			Settings(settings).
			Build()
		checkResp, err := sdktest.RunBinary(ctx, binaryPath, checkReq, sdk.PluginRunOptions{})
		Expect(err).NotTo(HaveOccurred())
		Expect(checkResp.MissingItems()).To(Equal([]string{"widget"}))

		// Describe previews the planned install without creating the marker.
		descReq := sdktest.NewRequest(sdk.CommandDescribe).
			TargetCommand(sdk.CommandInstall).
			Item(item).
			Settings(settings).
			DryRun(true).
			Unattended(true).
			Build()
		descResp, err := sdktest.RunBinary(ctx, binaryPath, descReq, sdk.PluginRunOptions{})
		Expect(err).NotTo(HaveOccurred())
		desc, err := sdk.ExtractDescription("package-manager-sample", sdk.CommandInstall, descResp)
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.AlreadySatisfied).To(BeFalse())
		Expect(desc.Actions).To(HaveLen(1))
		Expect(desc.Actions[0].Kind).To(Equal(sdk.ActionPackage))
		Expect(desc.Actions[0].Target).To(Equal("widget"))
		Expect(desc.Downloads).To(HaveLen(1))
		Expect(desc.Downloads[0].URL).To(Equal("https://packages.example.com"))
		Expect(filepath.Join(installDir, "widget.json")).NotTo(BeAnExistingFile())

		// Install creates the marker file and returns installed status + progress.
		installReq := sdktest.NewRequest(sdk.CommandInstall).
			Item(item).
			Settings(settings).
			Build()
		installResp, err := sdktest.RunBinary(ctx, binaryPath, installReq, sdk.PluginRunOptions{})
		Expect(err).NotTo(HaveOccurred())
		Expect(installResp.Progress).NotTo(BeEmpty())
		res, ok := installResp.ResultFor("widget")
		Expect(ok).To(BeTrue())
		Expect(res.Status).To(Equal(sdk.StatusInstalled))
		Expect(res.Version).To(Equal("beta"))
		markerFile := filepath.Join(installDir, "widget.json")
		Expect(markerFile).To(BeAnExistingFile())
		rawMarker, err := os.ReadFile(markerFile)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(rawMarker)).To(MatchJSON(`{
			"package": "widget",
			"channel": "beta",
			"source": "https://packages.example.com"
		}`))

		// ensure-installed is idempotent once installed.
		ensureReq := sdktest.NewRequest(sdk.CommandEnsureInstalled).
			Item(item).
			Settings(settings).
			Build()
		ensureResp, err := sdktest.RunBinary(ctx, binaryPath, ensureReq, sdk.PluginRunOptions{})
		Expect(err).NotTo(HaveOccurred())
		res, ok = ensureResp.ResultFor("widget")
		Expect(ok).To(BeTrue())
		Expect(res.Status).To(Equal(sdk.StatusAlreadyInstalled))

		// is-installed now reports installed.
		checkResp, err = sdktest.RunBinary(ctx, binaryPath, checkReq, sdk.PluginRunOptions{})
		Expect(err).NotTo(HaveOccurred())
		Expect(checkResp.MissingItems()).To(BeEmpty())

		// list reports the installed package.
		listReq := sdktest.NewRequest(sdk.CommandList).Settings(settings).Build()
		listResp, err := sdktest.RunBinary(ctx, binaryPath, listReq, sdk.PluginRunOptions{})
		Expect(err).NotTo(HaveOccurred())
		Expect(listResp.Results).To(HaveLen(1))
		Expect(string(listResp.Results[0].Data)).To(MatchJSON(`["widget"]`))

		// uninstall removes the marker.
		uninstallReq := sdktest.NewRequest(sdk.CommandUninstall).
			Item(item).
			Settings(settings).
			Build()
		uninstallResp, err := sdktest.RunBinary(ctx, binaryPath, uninstallReq, sdk.PluginRunOptions{})
		Expect(err).NotTo(HaveOccurred())
		res, ok = uninstallResp.ResultFor("widget")
		Expect(ok).To(BeTrue())
		Expect(res.Status).To(Equal(sdk.StatusRemoved))
		_, statErr := os.Stat(filepath.Join(installDir, "widget.json"))
		Expect(os.IsNotExist(statErr)).To(BeTrue())
	})
})
