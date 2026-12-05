package installers

import (
	"context"

	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"
	"gopkg.in/yaml.v3"
)

var _ = Describe("Artifact verification dispatch", func() {
	// The fixtures model Linux catalog entries; pin them so macOS hosts agree with CI.
	BeforeEach(func() { DeferCleanup(types.PinCatalogOSForTesting("linux")) })

	BeforeEach(func() { viper.Set("no-cache", true) })
	AfterEach(func() { viper.Set("no-cache", false) })
	It("preserves YAML integrity metadata through OS conversion and plugin argv", func() {
		var app types.CrossPlatformApp
		Expect(yaml.Unmarshal([]byte(`name: tool
linux:
  install_method: deb
  download_url: https://example.test/tool.deb
  verification:
    policy: required
    sha256: pinned-digest
    signature_url: https://example.test/tool.sig
    public_key: /trusted/key.asc
    fingerprint: trusted-fingerprint
`), &app)).To(Succeed())
		config := app.ToLegacyAppConfig()
		Expect(config.Verification).To(Equal(app.Linux.Verification))
		executor := &recordingPluginExecutor{}
		installer := &PluginBasedInstaller{method: "deb", pluginBootstrap: executor}
		Expect(installer.InstallArtifact(context.Background(), config)).To(Succeed())
		Expect(executor.req.Command).To(Equal(sdk.CommandInstall))
		Expect(decodePackagesItems(executor.req)).To(Equal([]sdk.PackagesItem{{
			ID:       "https://example.test/tool.deb",
			Packages: []string{"https://example.test/tool.deb"},
			Options: map[string]any{
				"verification_policy": "required",
				"sha256":              "pinned-digest",
				"signature_url":       "https://example.test/tool.sig",
				"public_key":          "/trusted/key.asc",
				"signer_fingerprint":  "trusted-fingerprint",
			},
		}}))
	})
	It("keeps AppImage location flags in item options alongside its positional arguments", func() {
		executor := &recordingPluginExecutor{}
		installer := &PluginBasedInstaller{method: "appimage", pluginBootstrap: executor}
		Expect(installer.InstallArtifact(context.Background(), types.AppConfig{InstallMethod: "appimage", InstallCommand: "https://example.test/tool.AppImage tool --cli", Verification: sdk.ArtifactVerification{SHA256: "digest"}})).To(Succeed())
		Expect(executor.req.Command).To(Equal(sdk.CommandInstall))
		Expect(decodePackagesItems(executor.req)).To(Equal([]sdk.PackagesItem{
			{
				ID:       "https://example.test/tool.AppImage",
				Packages: []string{"https://example.test/tool.AppImage"},
				Options:  map[string]any{"sha256": "digest", "cli": true},
			},
			{
				ID:       "tool",
				Packages: []string{"tool"},
				Options:  map[string]any{"sha256": "digest", "cli": true},
			},
		}))
	})
	It("preserves structured artifact arguments", func() {
		executor := &recordingPluginExecutor{}
		installer := &PluginBasedInstaller{method: "deb", pluginBootstrap: executor}
		Expect(installer.InstallArtifact(context.Background(), types.AppConfig{InstallMethod: "deb", Packages: []string{"./a file.deb"}, Verification: sdk.ArtifactVerification{Policy: "required", SHA256: "digest"}})).To(Succeed())
		Expect(executor.req.Command).To(Equal(sdk.CommandInstall))
		Expect(decodePackagesItems(executor.req)).To(Equal([]sdk.PackagesItem{{
			ID:       "./a file.deb",
			Packages: []string{"./a file.deb"},
			Options: map[string]any{
				"verification_policy": "required",
				"sha256":              "digest",
			},
		}}))
	})
	It("sets scope user on the curlpipe plugin request when install_scope is user", func() {
		executor := &recordingPluginExecutor{}
		installer := &PluginBasedInstaller{method: "curlpipe", pluginBootstrap: executor}
		Expect(installer.InstallArtifact(context.Background(), types.AppConfig{
			InstallMethod: "curlpipe",
			DownloadURL:   "https://claude.ai/install.sh",
			InstallScope:  "user",
		})).To(Succeed())
		Expect(executor.name).To(Equal("package-manager-curlpipe"))
		Expect(executor.req.Command).To(Equal(sdk.CommandInstall))
		Expect(executor.req.Options.Scope).To(Equal("user"))
		Expect(decodePackagesItems(executor.req)).To(Equal([]sdk.PackagesItem{{
			ID:       "https://claude.ai/install.sh",
			Packages: []string{"https://claude.ai/install.sh"},
			Options:  map[string]any{"user": true},
		}}))

		executor.req = sdk.Request{}
		Expect(installer.InstallArtifact(context.Background(), types.AppConfig{
			InstallMethod: "curlpipe",
			DownloadURL:   "https://get.docker.com",
		})).To(Succeed())
		Expect(executor.req.Command).To(Equal(sdk.CommandInstall))
		Expect(executor.req.Options.Scope).To(BeEmpty())
		Expect(decodePackagesItems(executor.req)).To(Equal([]sdk.PackagesItem{{
			ID:       "https://get.docker.com",
			Packages: []string{"https://get.docker.com"},
		}}))
	})
})
