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
