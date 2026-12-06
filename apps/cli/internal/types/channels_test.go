package types_test

import (
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Application install channels", func() {
	BeforeEach(func() {
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(types.PinCatalogArchForTesting("amd64"))
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{
			OS:               "linux",
			Distribution:     "ubuntu",
			DistributionLike: []string{"debian"},
			Version:          "24.04",
			Architecture:     "amd64",
		}))
	})

	Context("with per-architecture variants of one channel", func() {
		variantApp := func() types.CrossPlatformApp {
			return types.CrossPlatformApp{
				Name: "squad",
				Install: []types.InstallOption{
					{
						Provider:  "curlpipe",
						Official:  true,
						Platforms: []string{"linux/amd64"},
						Config:    map[string]any{"options": map[string]any{"url": "https://example.invalid/squad_amd64.tar.gz"}},
					},
					{
						Provider:  "curlpipe",
						Official:  true,
						Platforms: []string{"linux/arm64"},
						Config:    map[string]any{"options": map[string]any{"url": "https://example.invalid/squad_arm64.tar.gz"}},
					},
					{
						Provider:  "mise",
						Platforms: []string{"linux"},
						Config:    map[string]any{"packages": []string{"squad@latest"}},
					},
				},
			}
		}

		It("lists the channel once and selects the variant for this architecture", func() {
			DeferCleanup(types.PinCatalogArchForTesting("arm64"))
			DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{
				OS: "linux", Distribution: "ubuntu", DistributionLike: []string{"debian"}, Version: "24.04", Architecture: "arm64",
			}))
			app := variantApp()
			Expect(app.Channels()).To(HaveLen(2))
			Expect(app.Channels()[0]).To(And(HaveField("Name", "curlpipe"), HaveField("Available", true), HaveField("Default", true)))

			fromMise, err := app.WithChannel("mise")
			Expect(err).NotTo(HaveOccurred())
			back, err := fromMise.WithChannel("curlpipe")
			Expect(err).NotTo(HaveOccurred())
			Expect(back.SelectedOption().DownloadURL()).To(Equal("https://example.invalid/squad_arm64.tar.gz"))
		})

		It("takes official status from the variant available on this architecture", func() {
			DeferCleanup(types.PinCatalogArchForTesting("arm64"))
			DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{
				OS: "linux", Distribution: "ubuntu", DistributionLike: []string{"debian"}, Version: "24.04", Architecture: "arm64",
			}))
			app := variantApp()
			app.Install[1].Official = false
			Expect(app.Channels()[0]).To(And(HaveField("Name", "curlpipe"), HaveField("Available", true), HaveField("Official", false)))
		})

		It("keeps the amd64 variant on amd64", func() {
			selected, err := variantApp().WithChannel("curlpipe")
			Expect(err).NotTo(HaveOccurred())
			Expect(selected.SelectedOption().DownloadURL()).To(Equal("https://example.invalid/squad_amd64.tar.gz"))
		})
	})

	It("refuses --channel official when every official channel is unavailable here", func() {
		app := types.CrossPlatformApp{
			Name: "tool",
			Install: []types.InstallOption{
				{Provider: "dnf", Official: true, Platforms: []string{"fedora"}, Config: map[string]any{"packages": []string{"tool"}}},
				{Provider: "mise", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"tool@latest"}}},
			},
		}
		_, err := app.WithChannel(types.ChannelOfficial)
		Expect(err).To(MatchError(ContainSubstring("tool has no official channel available on linux")))
	})

	newMultiChannelApp := func() types.CrossPlatformApp {
		return types.CrossPlatformApp{
			Name:        "codex",
			Description: "Coding agent CLI",
			Category:    "AI Coding Agents",
			Install: []types.InstallOption{
				{
					Provider:  "curlpipe",
					Official:  true,
					Platforms: []string{"linux"},
					Config:    map[string]any{"options": map[string]any{"url": "https://example.invalid/install.sh"}},
				},
				{
					Provider:  "mise",
					Platforms: []string{"linux", "macos"},
					Config:    map[string]any{"packages": []string{"codex@latest"}},
				},
				{
					ID:        "dnf-fedora",
					Provider:  "dnf",
					Platforms: []string{"fedora"},
					Config:    map[string]any{"packages": []string{"codex"}},
				},
				{
					Provider:  "brew",
					Official:  true,
					Platforms: []string{"macos"},
					Config: map[string]any{
						"packages": []string{"codex"},
						"options":  map[string]any{"flags": []string{"--cask"}},
					},
				},
			},
		}
	}

	Describe("ChannelName", func() {
		It("uses explicit id when set and falls back to provider", func() {
			Expect((types.InstallOption{Provider: "apt"}).ChannelName()).To(Equal("apt"))
			Expect((types.InstallOption{ID: "apt-debian", Provider: "apt"}).ChannelName()).To(Equal("apt-debian"))
		})
	})

	Describe("Channels", func() {
		It("lists options for the current OS with official, default and availability metadata", func() {
			app := newMultiChannelApp()
			Expect(app.Channels()).To(Equal([]types.ChannelInfo{
				{Name: "curlpipe", InstallMethod: "curlpipe", Official: true, Default: true, Available: true},
				{Name: "mise", InstallMethod: "mise", Official: false, Default: false, Available: true},
				{Name: "dnf-fedora", InstallMethod: "dnf", Official: false, Default: false, Available: false},
			}))
		})

		It("keeps default and official metadata intact after WithChannel selects another option", func() {
			app := newMultiChannelApp()
			selected, err := app.WithChannel("mise")
			Expect(err).NotTo(HaveOccurred())
			Expect(selected.SelectedOption().Provider).To(Equal("mise"))
			Expect(selected.SelectedChannel()).To(Equal("mise"))

			channels := selected.Channels()
			Expect(channels).To(HaveLen(3))
			Expect(channels).To(ContainElements(
				types.ChannelInfo{Name: "curlpipe", InstallMethod: "curlpipe", Official: true, Default: true, Available: true},
				types.ChannelInfo{Name: "mise", InstallMethod: "mise", Official: false, Default: false, Available: true},
				types.ChannelInfo{Name: "dnf-fedora", InstallMethod: "dnf", Official: false, Default: false, Available: false},
			))
		})
	})

	Describe("WithChannel", func() {
		It("selects an available option without mutating the original", func() {
			app := newMultiChannelApp()
			selected, err := app.WithChannel("mise")
			Expect(err).NotTo(HaveOccurred())
			Expect(selected.SelectedOption().Provider).To(Equal("mise"))
			Expect(selected.SelectedOption().InstallCommand()).To(Equal("codex@latest"))
			Expect(app.SelectedOption().Provider).To(Equal("curlpipe"))
		})

		It("resolves the special 'official' keyword to the official channel", func() {
			app := newMultiChannelApp()
			miseApp, err := app.WithChannel("mise")
			Expect(err).NotTo(HaveOccurred())

			official, err := miseApp.WithChannel("official")
			Expect(err).NotTo(HaveOccurred())
			Expect(official.SelectedOption().Provider).To(Equal("curlpipe"))
			Expect(official.SelectedChannel()).To(Equal("curlpipe"))
		})

		It("falls back to the default channel for 'official' when none is marked official", func() {
			app := types.CrossPlatformApp{
				Name: "tool",
				Install: []types.InstallOption{
					{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"tool"}}},
					{Provider: "mise", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"tool@latest"}}},
				},
			}
			official, err := app.WithChannel("official")
			Expect(err).NotTo(HaveOccurred())
			Expect(official.SelectedOption().Provider).To(Equal("apt"))
		})

		It("returns a helpful error listing available channels for an unknown channel", func() {
			app := newMultiChannelApp()
			_, err := app.WithChannel("brew")
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(Equal(`codex has no channel "brew" on linux; available channels: curlpipe (official, default), mise`))
		})

		It("returns a helpful error for a channel whose platforms do not match", func() {
			app := newMultiChannelApp()
			_, err := app.WithChannel("dnf-fedora")
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring(`codex`))
			Expect(err.Error()).To(ContainSubstring(`"dnf-fedora"`))
			Expect(err.Error()).To(ContainSubstring(`available channels: curlpipe (official, default), mise`))
		})

		It("preserves architecture placeholder substitution and brew cask flags on chosen channels", func() {
			aptApp := types.CrossPlatformApp{
				Name: "editor",
				Install: []types.InstallOption{
					{Provider: "snap", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"editor"}}},
					{
						Provider:  "apt",
						Platforms: []string{"linux"},
						Config: map[string]any{
							"packages": []string{"editor"},
							"options": map[string]any{
								"apt_sources": []types.AptSource{
									{SourceRepo: "deb [arch=%ARCHITECTURE%] https://example.invalid stable main"},
								},
							},
						},
					},
				},
			}
			selectedApt, err := aptApp.WithChannel("apt")
			Expect(err).NotTo(HaveOccurred())
			Expect(selectedApt.SelectedOption().AptSources()[0].SourceRepo).To(ContainSubstring("arch=amd64"))

			DeferCleanup(types.PinCatalogOSForTesting("darwin"))
			DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{OS: "darwin", Distribution: "macos", Architecture: "arm64"}))
			macApp := types.CrossPlatformApp{
				Name: "codex",
				Install: []types.InstallOption{
					{Provider: "mise", Platforms: []string{"macos"}, Config: map[string]any{"packages": []string{"codex@latest"}}},
					{
						Provider:  "brew",
						Platforms: []string{"macos"},
						Config: map[string]any{
							"packages": []string{"codex"},
							"options":  map[string]any{"flags": []string{"--cask"}},
						},
					},
				},
			}
			selectedBrew, err := macApp.WithChannel("brew")
			Expect(err).NotTo(HaveOccurred())
			Expect(selectedBrew.SelectedOption().Flags()).To(ContainElement("--cask"))
		})
	})
})
