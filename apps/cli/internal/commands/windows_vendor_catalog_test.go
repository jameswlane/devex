package commands_test

import (
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Windows vendor downloads (#1760)", func() {
	const chrome = "https://dl.google.com/tag/s/appguid%3D%7B8A69D345-D564-463C-AFF1-A69D9E530F96%7D%26appname%3DGoogle%2520Chrome%26needsadmin%3Dfalse/chrome/install/ChromeStandaloneSetup"
	const tailscale = "https://pkgs.tailscale.com/stable/tailscale-setup-latest-"
	const studio = "https://lmstudio.ai/download/latest/win32/"
	const orca = "https://github.com/stablyai/orca/releases/latest/download/orca-windows-setup"
	const ollama = "https://ollama.com/download/OllamaSetup.exe"
	nsis := []any{"/S", "/currentuser"}
	inno := []any{"/VERYSILENT", "/SUPPRESSMSGBOXES", "/NORESTART"}

	BeforeEach(func() {
		DeferCleanup(types.PinCatalogOSForTesting("windows"))
	})

	DescribeTable("selects the signed installer and keeps winget available",
		func(name, x64, arm, publisher, product, pkg string, install, uninstall []any) {
			app := catalogApp(name)
			for arch, url := range map[string]string{"amd64": x64, "arm64": arm} {
				DeferCleanup(types.PinCatalogArchForTesting(arch))
				DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{OS: "windows", Architecture: arch}))
				opt := app.SelectedOption()
				Expect(opt.Provider).To(Equal("vendor"), arch)
				Expect(opt.Official).To(BeTrue())
				Expect(opt.Hooks.IsEmpty()).To(BeTrue())
				Expect(opt.DownloadURL()).To(Equal(url))
				Expect(opt.Config).To(HaveKeyWithValue("publisher", publisher))
				Expect(opt.Config).To(HaveKeyWithValue("product", product))
				var checksums string
				switch name {
				case "Google Chrome":
					Expect(opt.Config).To(HaveKeyWithValue("chromium_uninstaller", true))
				case "Ollama":
					checksums = "https://github.com/ollama/ollama/releases/latest/download/sha256sum.txt"
				case "Orca":
					file := map[string]string{"amd64": "latest.yml", "arm64": "latest-arm64.yml"}
					checksums = "https://github.com/stablyai/orca/releases/latest/download/" + file[arch]
				case "LM Studio":
					Expect(opt.Config).To(HaveKeyWithValue("format", "exe"))
				}
				if checksums != "" {
					Expect(opt.Config).To(HaveKeyWithValue("verification", And(
						HaveKeyWithValue("policy", "required"), HaveKeyWithValue("checksum_url", checksums),
					)))
				}
				if name == "Tailscale" {
					Expect(opt.Scope).To(Equal("system"))
					Expect(opt.SelfUpdating).To(BeFalse())
					Expect(opt.Config).NotTo(HaveKey("install_args"))
					Expect(opt.Config).NotTo(HaveKey("uninstall_args"))
				} else {
					Expect(opt.Scope).To(Equal("user"))
					Expect(opt.SelfUpdating).To(BeTrue())
					Expect(opt.Config).To(HaveKeyWithValue("install_args", install))
					Expect(opt.Config).To(HaveKeyWithValue("uninstall_args", uninstall))
				}
				other, err := app.WithChannel("winget")
				Expect(err).NotTo(HaveOccurred())
				Expect(other.SelectedOption().Official).To(BeFalse())
				Expect(other.SelectedOption().Packages()).To(Equal([]string{pkg}))
				Expect(other.SelectedOption().UninstallCommand()).To(Equal(pkg))
			}
		},
		Entry("Chrome", "Google Chrome", chrome+"64.exe", chrome+"ARM64.exe", "Google LLC", "Google Chrome", "Google.Chrome", []any{"/silent", "/install"}, []any{"--uninstall", "--force-uninstall"}),
		Entry("Tailscale", "Tailscale", tailscale+"amd64.msi", tailscale+"arm64.msi", "Tailscale Inc.", "Tailscale", "Tailscale.Tailscale", []any(nil), []any(nil)),
		Entry("LM Studio", "LM Studio", studio+"x64", studio+"arm64", "Element Labs Inc.", "c6dbe996-22a9-5998-b542-7abe33da3b83", "ElementLabs.LMStudio", nsis, []any{"/S"}),
		Entry("Ollama", "Ollama", ollama, ollama, "Ollama Inc.", "{44E83376-CE68-45EB-8FC1-393500EB558C}_is1", "Ollama.Ollama", inno, inno),
		Entry("Orca", "Orca", orca+".exe", orca+"-arm64.exe", "SignPath Foundation", "Orca", "StablyAI.Orca", nsis, []any{"/S"}),
	)
})
