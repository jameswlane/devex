package commands

import (
	"github.com/jameswlane/devex/apps/cli/internal/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Upgrade pin source", func() {
	app := func(provider, url string) types.CrossPlatformApp {
		return types.CrossPlatformApp{
			Name: "tool",
			Install: []types.InstallOption{{
				Provider:  provider,
				Platforms: []string{"linux", "macos", "windows"},
				Config:    map[string]any{"url": url, "packages": []string{"tool"}},
			}},
		}
	}

	It("sends the catalog's current download pin so the plugin can reinstall on a change (#729)", func() {
		for _, provider := range []string{"curlpipe", "deb", "appimage"} {
			installed := app(provider, "https://example.invalid/tool-1.0")
			catalog := app(provider, "https://example.invalid/tool-1.1")
			Expect(currentDownloadPin(catalog, installed).SelectedOption().DownloadURL()).To(Equal("https://example.invalid/tool-1.1"), provider)
		}
	})

	It("updates a Docker Desktop for all users where it is", func() {
		DeferCleanup(types.PinCatalogOSForTesting("windows"))
		docker := func(scope, url string) types.CrossPlatformApp {
			docker := app("vendor", url)
			docker.Install[0].Scope = scope
			docker.Install[0].SystemRequirements.DockerDesktop = true
			docker.Install[0].Config["upgrade_args"] = []any{"install", "--quiet", "--user"}
			return docker
		}
		catalog := docker("user", "https://example.invalid/new.exe")
		opt := currentDownloadPin(catalog, docker("system", "https://example.invalid/old.exe")).SelectedOption()
		Expect(opt.Scope).To(Equal("system"))
		Expect(opt.DownloadURL()).To(HaveSuffix("new.exe"))
		Expect(opt.Config["upgrade_args"]).To(Equal([]any{"install", "--quiet"}))
		Expect(catalog.SelectedOption().Config["upgrade_args"]).To(HaveLen(3))
	})

	It("keeps the installed definition for package managers", func() {
		installed := app("apt", "https://example.invalid/old")
		catalog := app("apt", "https://example.invalid/new")
		Expect(currentDownloadPin(catalog, installed).SelectedOption().DownloadURL()).To(Equal("https://example.invalid/old"))
	})

	It("keeps the installed definition when the catalog no longer offers its channel", func() {
		installed := app("curlpipe", "https://example.invalid/tool-1.0")
		catalog := app("deb", "https://example.invalid/tool-1.1")
		Expect(currentDownloadPin(catalog, installed).SelectedOption().DownloadURL()).To(Equal("https://example.invalid/tool-1.0"))
	})
})
