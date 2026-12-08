package channels_test

import (
	"encoding/json"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/inventory"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var _ = Describe("Channel resolution", func() {
	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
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

	newKimi := func() types.CrossPlatformApp {
		return types.CrossPlatformApp{
			Name: "Kimi Code",
			Install: []types.InstallOption{
				{
					Provider:  "curlpipe",
					Official:  true,
					Platforms: []string{"linux"},
					Config:    map[string]any{"options": map[string]any{"url": "https://code.kimi.com/kimi-code/install.sh"}},
				},
				{
					Provider:  "mise",
					Platforms: []string{"linux"},
					Config:    map[string]any{"packages": []string{"node@lts", "npm:@moonshot-ai/kimi-code@latest"}},
				},
				{
					ID:        "dnf-fedora",
					Provider:  "dnf",
					Platforms: []string{"fedora"},
					Config:    map[string]any{"packages": []string{"kimi-code"}},
				},
			},
		}
	}

	newGit := func() types.CrossPlatformApp {
		return types.CrossPlatformApp{
			Name: "git",
			Install: []types.InstallOption{{
				Provider:  "apt",
				Official:  true,
				Platforms: []string{"linux"},
				Config:    map[string]any{"packages": []string{"git"}},
			}},
		}
	}

	It("keeps default selection unchanged when no preference is set", func() {
		app := newKimi()
		selected, ch, err := channels.Resolve(app, channels.Preferences{}, "")
		Expect(err).NotTo(HaveOccurred())
		Expect(ch).To(Equal("curlpipe"))
		Expect(selected).To(Equal(app))
	})

	It("applies explicit channel override above per-app and global order", func() {
		app := newKimi()
		prefs := channels.Preferences{
			Channel:     "mise",
			AppChannels: map[string]string{"kimi code": "curlpipe"},
			Order:       []string{"official"},
		}
		selected, ch, err := channels.Resolve(app, prefs, "")
		Expect(err).NotTo(HaveOccurred())
		Expect(ch).To(Equal("mise"))
		Expect(selected.SelectedOption().Provider).To(Equal("mise"))
	})

	It("applies per-app config override by name or slug above global order", func() {
		app := newKimi()
		prefs := channels.Preferences{
			AppChannels: map[string]string{"kimi-code": "mise"},
			Order:       []string{"official"},
		}
		selected, ch, err := channels.Resolve(app, prefs, "")
		Expect(err).NotTo(HaveOccurred())
		Expect(ch).To(Equal("mise"))
		Expect(selected.SelectedOption().Provider).To(Equal("mise"))
	})

	It("picks the first offered and available entry from channel_order", func() {
		app := newKimi()
		prefs := channels.Preferences{
			Order: []string{"dnf-fedora", "brew", "mise", "official"},
		}
		selected, ch, err := channels.Resolve(app, prefs, "")
		Expect(err).NotTo(HaveOccurred())
		Expect(ch).To(Equal("mise"))
		Expect(selected.SelectedOption().Provider).To(Equal("mise"))
	})

	It("supports 'official' in channel_order and explicit overrides", func() {
		app := newKimi()
		selected, ch, err := channels.Resolve(app, channels.Preferences{Order: []string{"official", "mise"}}, "")
		Expect(err).NotTo(HaveOccurred())
		Expect(ch).To(Equal("curlpipe"))
		Expect(selected.SelectedOption().Official).To(BeTrue())
	})

	It("skips 'official' in channel_order when no available channel has official: true, while keeping explicit --channel official fallback", func() {
		unofficialApp := types.CrossPlatformApp{
			Name: "ToolNoOfficial",
			Install: []types.InstallOption{
				{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"tool"}}},
				{Provider: "mise", Platforms: []string{"linux"}, Config: map[string]any{"tools": []any{map[string]any{"tool": "tool", "version": "latest"}}}},
			},
		}

		selected, ch, err := channels.Resolve(unofficialApp, channels.Preferences{Order: []string{"official", "mise"}}, "")
		Expect(err).NotTo(HaveOccurred())
		Expect(ch).To(Equal("mise"))
		Expect(selected.SelectedOption().Provider).To(Equal("mise"))

		// Explicit --channel official keeps its fallback-to-default behaviour.
		explicitSelected, explicitCh, err := channels.Resolve(unofficialApp, channels.Preferences{Channel: "official"}, "")
		Expect(err).NotTo(HaveOccurred())
		Expect(explicitCh).To(Equal("apt"))
		Expect(explicitSelected.SelectedOption().Provider).To(Equal("apt"))
	})

	It("falls back to default when no channel_order entry matches", func() {
		app := newGit()
		selected, ch, err := channels.Resolve(app, channels.Preferences{Order: []string{"mise", "brew"}}, "")
		Expect(err).NotTo(HaveOccurred())
		Expect(ch).To(Equal("apt"))
		Expect(selected).To(Equal(app))
	})

	It("fails with all failing apps when ResolveAll applies --channel across multiple apps", func() {
		_, err := channels.ResolveAll(
			[]types.CrossPlatformApp{newKimi(), newGit()},
			channels.Preferences{Channel: "mise"},
			nil,
		)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring(`git has no channel "mise" on linux`))
		Expect(err.Error()).To(ContainSubstring(`available channels: apt (official, default)`))
	})

	It("lets recorded channel win over all preferences", func() {
		app := newKimi()
		prefs := channels.Preferences{
			Channel:     "mise",
			AppChannels: map[string]string{"kimi code": "mise"},
			Order:       []string{"mise"},
		}
		selected, ch, err := channels.Resolve(app, prefs, "curlpipe")
		Expect(err).NotTo(HaveOccurred())
		Expect(ch).To(Equal("curlpipe"))
		Expect(selected.SelectedOption().Provider).To(Equal("curlpipe"))
	})

	Describe("ResolveForInstall", func() {
		It("keeps the recorded channel when no preference is set", func() {
			_, ch, err := channels.ResolveForInstall(newKimi(), channels.Preferences{}, "mise")
			Expect(err).NotTo(HaveOccurred())
			Expect(ch).To(Equal("mise"))
		})

		It("refuses instead of switching to the default when the recorded channel is no longer offered", func() {
			_, _, err := channels.ResolveForInstall(newKimi(), channels.Preferences{}, "retired-snap")
			Expect(err).To(MatchError(And(
				ContainSubstring(`Kimi Code is installed through channel "retired-snap", which the catalog no longer offers here`),
				ContainSubstring(`devex uninstall --app "Kimi Code"`),
				ContainSubstring("curlpipe"),
			)))
		})

		It("lets an explicit channel replace a retired recorded channel", func() {
			_, ch, err := channels.ResolveForInstall(newKimi(), channels.Preferences{Channel: "curlpipe"}, "retired-snap")
			Expect(err).NotTo(HaveOccurred())
			Expect(ch).To(Equal("curlpipe"))
		})
	})

	Describe("installed records", func() {
		newMultiDnf := func() types.CrossPlatformApp {
			return types.CrossPlatformApp{
				Name: "Tool",
				Install: []types.InstallOption{
					{Provider: "apt", Official: true, Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"tool"}}},
					{ID: "dnf-a", Provider: "dnf", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"tool-a"}}},
					{ID: "dnf-b", Provider: "dnf", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"tool-b"}}},
				},
			}
		}

		It("keeps catalog order for a manager-only receipt whichever channel is selected (M2)", func() {
			for _, selectedName := range []string{"dnf-a", "dnf-b"} {
				selected, err := newMultiDnf().WithChannel(selectedName)
				Expect(err).NotTo(HaveOccurred())
				Expect(channels.InferRecordedChannel(inventory.Receipt{Manager: "dnf"}, selected)).To(Equal("dnf-a"), selectedName)
			}
		})

		It("identifies an unavailable channel by a unique package match", func() {
			app := types.CrossPlatformApp{
				Name: "Tool",
				Install: []types.InstallOption{
					{Provider: "brew", Official: true, Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"new-tool"}}},
					{ID: "brew-fedora", Provider: "brew", Platforms: []string{"fedora"}, Config: map[string]any{"packages": []string{"old-tool"}}},
				},
			}
			Expect(channels.InferRecordedChannel(inventory.Receipt{Manager: "brew", Packages: []string{"old-tool"}}, app)).To(Equal("brew-fedora"))
			_, _, err := channels.ResolveForInstall(app, channels.Preferences{}, "brew-fedora")
			Expect(err).To(HaveOccurred())
		})

		It("maintains the saved definition when it agrees with the recorded channel", func() {
			repo := mocks.NewMockRepository()
			saved := newGit()
			saved.Install[0].Config = map[string]any{"packages": []string{"old-git"}}
			data, err := json.Marshal(saved)
			Expect(err).NotTo(HaveOccurred())
			Expect(repo.Set("installed-app-definition:git", string(data))).To(Succeed())
			Expect(repo.Set(inventory.ReceiptKey("git"), `{"manager":"apt","channel":"apt"}`)).To(Succeed())
			installed, err := channels.InstalledDefinition(repo, newGit())
			Expect(err).NotTo(HaveOccurred())
			Expect(installed.SelectedOption().InstallCommand()).To(Equal("old-git"))
		})

		It("matches receipt packages as a multiset, so a repeated identifier is not a match (CR r10)", func() {
			app := types.CrossPlatformApp{
				Name: "Tool",
				Install: []types.InstallOption{
					{ID: "apt-a", Provider: "apt", Official: true, Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"tool", "tool"}}},
					{ID: "apt-b", Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"tool", "gcc"}}},
				},
			}
			Expect(channels.InferRecordedChannel(inventory.Receipt{Manager: "apt", Packages: []string{"tool", "gcc"}}, app)).To(Equal("apt-b"))
		})

		It("keeps a saved definition that installs the receipt's packages after a channel rename (CR r10)", func() {
			catalog := types.CrossPlatformApp{
				Name: "Tool",
				Install: []types.InstallOption{{
					ID: "apt-vendor", Provider: "apt", Official: true, Platforms: []string{"linux"},
					Config: map[string]any{"packages": []string{"new-tool"}},
				}},
			}
			saved := types.CrossPlatformApp{
				Name: "Tool",
				Install: []types.InstallOption{{
					Provider: "apt", Platforms: []string{"linux"},
					Config: map[string]any{"packages": []string{"old-tool"}},
				}},
			}
			repo := mocks.NewMockRepository()
			data, err := json.Marshal(saved)
			Expect(err).NotTo(HaveOccurred())
			Expect(repo.Set("installed-app-definition:tool", string(data))).To(Succeed())
			Expect(repo.Set(inventory.ReceiptKey("Tool"), `{"manager":"apt","packages":["old-tool"]}`)).To(Succeed())

			installed, err := channels.InstalledDefinition(repo, catalog)
			Expect(err).NotTo(HaveOccurred())
			Expect(installed.SelectedOption().InstallCommand()).To(Equal("old-tool"))
		})

		It("ignores a saved definition that does not decode (Q1)", func() {
			repo := mocks.NewMockRepository()
			Expect(repo.Set("installed-app-definition:tool", `{"Name":"Tool","Install":"invalid"}`)).To(Succeed())
			Expect(repo.Set(inventory.ReceiptKey("Tool"), `{"manager":"dnf"}`)).To(Succeed())
			Expect(channels.InstalledChannelForApp(repo, newMultiDnf())).To(Equal("dnf-a"))
		})

		It("inspects the saved definition when it agrees with the recorded channel, even after a package rename (Q2)", func() {
			repo := mocks.NewMockRepository()
			saved := newGit()
			saved.Install[0].Config = map[string]any{"packages": []string{"old-git"}}
			data, err := json.Marshal(saved)
			Expect(err).NotTo(HaveOccurred())
			Expect(repo.Set("installed-app-definition:git", string(data))).To(Succeed())
			Expect(repo.Set(inventory.ReceiptKey("git"), `{"manager":"apt","channel":"apt","packages":["old-git"]}`)).To(Succeed())

			definition, found, err := channels.StatusDefinition(repo, newGit(), true, "git")
			Expect(err).NotTo(HaveOccurred())
			Expect(found).To(BeTrue())
			Expect(definition.SelectedOption().InstallCommand()).To(Equal("old-git"))
		})

		It("fills a destination the catalog added after the saved definition was recorded (#653)", func() {
			agent := func(destination string) types.CrossPlatformApp {
				opts := map[string]any{"url": "https://example.com/install.sh"}
				if destination != "" {
					opts["destination"] = destination
				}
				return types.CrossPlatformApp{
					Name:   "Agent",
					Verify: types.Verify{Binary: "agent"},
					Install: []types.InstallOption{{
						Provider:  "curlpipe",
						Official:  true,
						Platforms: []string{"linux"},
						Config:    map[string]any{"options": opts},
					}},
				}
			}
			repo := mocks.NewMockRepository()
			data, err := json.Marshal(agent(""))
			Expect(err).NotTo(HaveOccurred())
			Expect(repo.Set("installed-app-definition:agent", string(data))).To(Succeed())
			Expect(repo.Set(inventory.ReceiptKey("Agent"), `{"manager":"curlpipe","channel":"curlpipe"}`)).To(Succeed())

			definition, found, err := channels.StatusDefinition(repo, agent("~/.agent/bin"), true, "Agent")
			Expect(err).NotTo(HaveOccurred())
			Expect(found).To(BeTrue())
			Expect(definition.SelectedOption().Destination()).To(Equal("~/.agent/bin"))
		})

		It("reports a recorded channel that neither the saved definition nor the catalog has as unresolved (M4)", func() {
			repo := mocks.NewMockRepository()
			data, err := json.Marshal(newGit())
			Expect(err).NotTo(HaveOccurred())
			Expect(repo.Set("installed-app-definition:git", string(data))).To(Succeed())
			Expect(repo.Set(inventory.ReceiptKey("git"), `{"manager":"flatpak","channel":"flatpak"}`)).To(Succeed())

			_, found, err := channels.StatusDefinition(repo, newGit(), true, "git")
			Expect(found).To(BeTrue())
			Expect(err).To(MatchError(ContainSubstring(`"flatpak"`)))
		})
	})

	Describe("Legacy receipt inference", func() {
		It("uses receipt.Channel when present", func() {
			app := newKimi()
			Expect(channels.InferRecordedChannel(inventory.Receipt{Manager: "curlpipe", Channel: "mise"}, app)).To(Equal("mise"))
		})

		It("infers channel from receipt.Manager when receipt.Channel is empty", func() {
			app := newKimi()
			repo := mocks.NewMockRepository()
			data, err := json.Marshal(inventory.Receipt{Manager: "mise"})
			Expect(err).NotTo(HaveOccurred())
			Expect(repo.Set(inventory.ReceiptKey("Kimi Code"), string(data))).To(Succeed())

			Expect(channels.RecordedChannelForApp(repo, app)).To(Equal("mise"))
		})

		Context("on Rocky Linux, where Fedora's and RHEL's dnf entries both apply", func() {
			BeforeEach(func() {
				DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{
					OS: "linux", Distribution: "rocky", DistributionLike: []string{"rhel", "centos", "fedora"}, Version: "9.4", Architecture: "amd64",
				}))
			})

			newToolchain := func() types.CrossPlatformApp {
				return types.CrossPlatformApp{
					Name: "Build Essential",
					Install: []types.InstallOption{
						{Provider: "apt", Official: true, Platforms: []string{"debian", "ubuntu"}, Config: map[string]any{"packages": []string{"build-essential"}}},
						{Provider: "dnf", Official: true, Platforms: []string{"fedora"}, Config: map[string]any{"packages": []string{"@development-tools", "gcc"}}},
						{ID: "dnf-rhel", Provider: "dnf", Official: true, Platforms: []string{"centos@>=8", "rhel@>=8"}, Config: map[string]any{"packages": []string{"@development", "gcc"}}},
					},
				}
			}

			It("infers the platform's default entry for a manager-only receipt", func() {
				app := newToolchain()
				Expect(app.SelectedChannel()).To(Equal("dnf-rhel"))
				Expect(channels.InferRecordedChannel(inventory.Receipt{Manager: "dnf"}, app)).To(Equal("dnf-rhel"))
			})

			It("maps a pre-channel saved definition to its RHEL variant, as switch checks do (M1)", func() {
				app := newToolchain()
				saved := types.CrossPlatformApp{
					Name: "Build Essential",
					Install: []types.InstallOption{{
						Provider: "dnf", Platforms: []string{"linux"},
						Config: map[string]any{"packages": []string{"@development", "gcc"}},
					}},
				}
				data, err := json.Marshal(saved)
				Expect(err).NotTo(HaveOccurred())
				repo := mocks.NewMockRepository()
				Expect(repo.Set("installed-app-definition:build essential", string(data))).To(Succeed())
				Expect(repo.Set(inventory.ReceiptKey("Build Essential"), `{"manager":"dnf","packages":["@development","gcc"]}`)).To(Succeed())

				Expect(channels.InstalledChannelForApp(repo, app)).To(Equal("dnf-rhel"))
				_, ch, err := channels.ResolveForInstall(app, channels.Preferences{}, channels.InstalledChannelForApp(repo, app))
				Expect(err).NotTo(HaveOccurred())
				Expect(ch).To(Equal("dnf-rhel"))
				Expect(channels.CheckRefusedChannelSwitch(repo, app)).To(Succeed())
			})

			It("infers the same installed channel whichever channel is selected (M2)", func() {
				fedora, err := newToolchain().WithChannel("dnf")
				Expect(err).NotTo(HaveOccurred())
				Expect(channels.InferRecordedChannel(inventory.Receipt{Manager: "dnf"}, fedora)).To(Equal("dnf-rhel"))
			})

			It("breaks a package-match tie with the platform default (M2)", func() {
				app := newToolchain()
				app.Install[1].Config = map[string]any{"packages": []string{"@development", "gcc"}}
				fedora, err := app.WithChannel("dnf")
				Expect(err).NotTo(HaveOccurred())
				Expect(channels.InferRecordedChannel(inventory.Receipt{Manager: "dnf", Packages: []string{"@development", "gcc"}}, fedora)).To(Equal("dnf-rhel"))
			})

			It("prefers the entry whose packages match the receipt", func() {
				app := newToolchain()
				Expect(channels.InferRecordedChannel(inventory.Receipt{Manager: "dnf", Packages: []string{"@development-tools", "gcc"}}, app)).To(Equal("dnf"))
			})
		})

		It("returns empty string so callers fall back to default when legacy manager does not match any channel", func() {
			app := newKimi()
			Expect(channels.InferRecordedChannel(inventory.Receipt{Manager: "flatpak"}, app)).To(BeEmpty())
		})
	})

	Describe("PreferencesFromViper", func() {
		It("reads channel, channels map, and comma-separated or slice channel_order", func() {
			viper.Set("channel", "mise")
			viper.Set("channels", map[string]any{"Kimi Code": "curlpipe"})
			viper.Set("channel_order", "official, mise, brew")

			prefs := channels.PreferencesFromViper()
			Expect(prefs.Channel).To(Equal("mise"))
			Expect(prefs.AppChannels).To(HaveKeyWithValue("kimi code", "curlpipe"))
			Expect(prefs.Order).To(Equal([]string{"official", "mise", "brew"}))
		})
	})
})
