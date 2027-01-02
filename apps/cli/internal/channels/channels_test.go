package channels_test

import (
	"encoding/json"

	"github.com/jameswlane/devex/apps/cli/internal/providers"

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
					Config:    map[string]any{"url": "https://code.kimi.com/kimi-code/install.sh"},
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

	It("applies explicit channel override above per-app and the stack", func() {
		app := newKimi()
		prefs := channels.Preferences{
			Channel:     "mise",
			AppChannels: map[string]string{"kimi code": "curlpipe"},
			Stack:       channels.Stack{Default: []string{"official"}},
		}
		selected, ch, err := channels.Resolve(app, prefs, "")
		Expect(err).NotTo(HaveOccurred())
		Expect(ch).To(Equal("mise"))
		Expect(selected.SelectedOption().Provider).To(Equal("mise"))
	})

	It("applies per-app config override by name or slug above the stack", func() {
		app := newKimi()
		app.Role = "js-packages"
		prefs := channels.Preferences{
			AppChannels: map[string]string{"kimi-code": "mise"},
			Stack:       channels.Stack{Roles: map[string]string{"js-packages": "curlpipe"}, Default: []string{"official"}},
		}
		selected, ch, err := channels.Resolve(app, prefs, "")
		Expect(err).NotTo(HaveOccurred())
		Expect(ch).To(Equal("mise"))
		Expect(selected.SelectedOption().Provider).To(Equal("mise"))
	})

	It("uses the stack entry for the app's role above stack.default", func() {
		app := newKimi()
		app.Role = "runtimes"
		prefs := channels.Preferences{
			Stack: channels.Stack{Roles: map[string]string{"runtimes": "mise"}, Default: []string{"official"}},
		}
		selected, ch, err := channels.Resolve(app, prefs, "")
		Expect(err).NotTo(HaveOccurred())
		Expect(ch).To(Equal("mise"))
		Expect(selected.SelectedOption().Provider).To(Equal("mise"))
		Expect(channels.StackNote(app, prefs)).To(BeEmpty())
	})

	It("falls back to stack.default when the app has no option for its role's provider, and says so", func() {
		app := newKimi()
		app.Role = "runtimes"
		prefs := channels.Preferences{
			Stack: channels.Stack{Roles: map[string]string{"runtimes": "brew"}, Default: []string{"dnf", "mise"}},
		}
		_, ch, err := channels.Resolve(app, prefs, "")
		Expect(err).NotTo(HaveOccurred())
		Expect(ch).To(Equal("mise"))
		Expect(channels.StackNote(app, prefs)).To(Equal("Kimi Code has no brew option for the runtimes role here; falling back to stack.default"))
		// An explicit choice decides before the stack, so the plan says nothing.
		Expect(channels.StackNote(app, channels.Preferences{Channel: "mise", Stack: prefs.Stack})).To(BeEmpty())
	})

	DescribeTable("does not name stack.default as the reason when none of its entries match", func(fallback []string, recorded, want string) {
		app := newKimi()
		app.Role = "runtimes"
		prefs := channels.Preferences{Stack: channels.Stack{Roles: map[string]string{"runtimes": "brew"}, Default: fallback}}
		selected, ch, err := channels.ResolveForInstall(app, prefs, recorded)
		Expect(err).NotTo(HaveOccurred())
		Expect(ch).To(Equal(want))
		note := "Kimi Code has no brew option for the runtimes role here; no stack.default entry applies, so it keeps its installed channel or uses the catalog default"
		Expect(channels.StackNote(app, prefs)).To(Equal(note))
		Expect(channels.StackNote(selected, prefs)).To(Equal(note))
	},
		Entry("not set, new install", nil, "", "curlpipe"),
		Entry("not set, installed", nil, "mise", "mise"),
		Entry("no match, new install", []string{"dnf"}, "", "curlpipe"),
		Entry("no match, installed", []string{"dnf"}, "mise", "mise"),
	)

	It("ignores the role entries for apps of other roles", func() {
		app := newKimi()
		app.Role = "js-packages"
		selected, ch, err := channels.Resolve(app, channels.Preferences{Stack: channels.Stack{Roles: map[string]string{"runtimes": "mise"}}}, "")
		Expect(err).NotTo(HaveOccurred())
		Expect(ch).To(Equal("curlpipe"))
		Expect(selected).To(Equal(app))
	})

	It("selects a system-packages provider for native", func() {
		app := newKimi()
		app.Install = append(app.Install, types.InstallOption{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"kimi-code"}}})
		app.Role = "runtimes"
		_, ch, err := channels.Resolve(app, channels.Preferences{Stack: channels.Stack{Roles: map[string]string{"runtimes": "native"}}}, "")
		Expect(err).NotTo(HaveOccurred())
		Expect(ch).To(Equal("apt"))
	})

	It("supports 'official' in stack.default", func() {
		app := newKimi()
		selected, ch, err := channels.Resolve(app, channels.Preferences{Stack: channels.Stack{Default: []string{"official", "mise"}}}, "")
		Expect(err).NotTo(HaveOccurred())
		Expect(ch).To(Equal("curlpipe"))
		Expect(selected.SelectedOption().Official).To(BeTrue())
	})

	It("skips 'official' in stack.default when no available channel has official: true, while keeping explicit --channel official fallback", func() {
		unofficialApp := types.CrossPlatformApp{
			Name: "ToolNoOfficial",
			Install: []types.InstallOption{
				{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"tool"}}},
				{Provider: "mise", Platforms: []string{"linux"}, Config: map[string]any{"tools": []any{map[string]any{"tool": "tool", "version": "latest"}}}},
			},
		}

		selected, ch, err := channels.Resolve(unofficialApp, channels.Preferences{Stack: channels.Stack{Default: []string{"official", "mise"}}}, "")
		Expect(err).NotTo(HaveOccurred())
		Expect(ch).To(Equal("mise"))
		Expect(selected.SelectedOption().Provider).To(Equal("mise"))

		// Explicit --channel official keeps its fallback-to-default behaviour.
		explicitSelected, explicitCh, err := channels.Resolve(unofficialApp, channels.Preferences{Channel: "official"}, "")
		Expect(err).NotTo(HaveOccurred())
		Expect(explicitCh).To(Equal("apt"))
		Expect(explicitSelected.SelectedOption().Provider).To(Equal("apt"))
	})

	It("falls back to the catalog's first option when no stack entry matches", func() {
		app := newGit()
		app.Role = "system-packages"
		prefs := channels.Preferences{Stack: channels.Stack{Roles: map[string]string{"system-packages": "brew"}, Default: []string{"mise"}}}
		selected, ch, err := channels.Resolve(app, prefs, "")
		Expect(err).NotTo(HaveOccurred())
		Expect(ch).To(Equal("apt"))
		Expect(selected).To(Equal(app))
		_, _, configured := channels.ConfiguredChannel(app, prefs)
		Expect(configured).To(BeFalse())
	})

	It("reports which config chose a channel", func() {
		app := newKimi()
		app.Role = "runtimes"
		prefs := channels.Preferences{Stack: channels.Stack{Roles: map[string]string{"runtimes": "mise"}}}
		ch, source, ok := channels.ConfiguredChannel(app, prefs)
		Expect(ok).To(BeTrue())
		Expect(ch).To(Equal("mise"))
		Expect(source).To(Equal("stack"))

		prefs.AppChannels = map[string]string{"kimi code": "curlpipe"}
		ch, source, ok = channels.ConfiguredChannel(app, prefs)
		Expect(ok).To(BeTrue())
		Expect(ch).To(Equal("curlpipe"))
		Expect(source).To(Equal("channels"))
	})

	Describe("stack validation", func() {
		It("accepts providers that declare the role, official and native", func() {
			stack, err := channels.ParseStack(map[string]any{
				"runtimes":        "mise",
				"system-packages": "native",
				"desktop-apps":    "Official",
				"default":         []any{"official", "apt"},
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(stack.Roles).To(Equal(map[string]string{"runtimes": "mise", "system-packages": "native", "desktop-apps": "official"}))
			Expect(stack.Default).To(Equal([]string{"official", "apt"}))
			Expect(stack.Validate()).To(Succeed())
		})

		It("rejects a provider that does not declare the role", func() {
			stack, err := channels.ParseStack(map[string]any{"runtimes": "apt", "vcs-host": "apt"})
			Expect(err).NotTo(HaveOccurred())
			err = stack.Validate()
			Expect(err).To(MatchError(ContainSubstring(`stack.runtimes: provider "apt" does not declare the "runtimes" role (providers that declare it: mise; or use official or native)`)))
			Expect(err).To(MatchError(ContainSubstring(`stack.vcs-host: provider "apt" does not declare the "vcs-host" role (providers that declare it: github, gitlab)`)))
		})

		It("still checks vcs-host when only vcs-host providers are known", func() {
			DeferCleanup(providers.PinForTesting(
				providers.Provider{Name: "github", Plugin: "tool-github", Platforms: []string{"linux"}, Roles: []string{"vcs-host"}},
			))
			stack, err := channels.ParseStack(map[string]any{"runtimes": "mise", "vcs-host": "github"})
			Expect(err).NotTo(HaveOccurred())
			Expect(stack.Validate()).To(Succeed(), "install roles are not checked without install providers")
			stack, err = channels.ParseStack(map[string]any{"runtimes": "mise", "vcs-host": "gitea"})
			Expect(err).NotTo(HaveOccurred())
			Expect(stack.Validate()).To(MatchError(ContainSubstring(`stack.vcs-host: provider "gitea"`)))
		})

		It("lists the roles it could not check without a provider list (#934)", func() {
			stack, err := channels.ParseStack(map[string]any{"runtimes": "misee", "system-packages": "native", "desktop-apps": "official", "vcs-host": "github"})
			Expect(err).NotTo(HaveOccurred())
			Expect(stack.Unchecked()).To(BeEmpty())
			DeferCleanup(providers.PinForTesting())
			Expect(stack.Validate()).To(Succeed())
			Expect(stack.Unchecked()).To(Equal([]string{"runtimes", "vcs-host"}))
		})

		It("rejects malformed entries", func() {
			_, err := channels.ParseStack([]any{"mise"})
			Expect(err).To(MatchError(ContainSubstring("stack must be a map")))
			_, err = channels.ParseStack(map[string]any{"runtimes": []any{"mise"}})
			Expect(err).To(MatchError(ContainSubstring("stack.runtimes must name one provider")))
			_, err = channels.ParseStack(map[string]any{"default": map[string]any{"runtimes": "mise"}})
			Expect(err).To(MatchError(ContainSubstring("stack.default must be a list of providers")))
			_, err = channels.ParseStack(map[string]any{"default": []any{"official", 3}})
			Expect(err).To(MatchError(ContainSubstring("stack.default entries must be provider names")))
			// The MCP server shows these errors, so they leave the value out.
			for _, stack := range []map[string]any{
				{"runtimes": []any{"SAMPLESECRET"}},
				{"default": map[string]any{"access": "SAMPLESECRET"}},
				{"default": []any{map[string]any{"access": "SAMPLESECRET"}}},
			} {
				_, err = channels.ParseStack(stack)
				Expect(err).To(MatchError(Not(ContainSubstring("SAMPLESECRET"))))
			}
		})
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
			Stack:       channels.Stack{Default: []string{"mise"}},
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

		It("uses a new command name for status only when the recorded packages still match (#1785)", func() {
			repo := mocks.NewMockRepository()
			saved := newGit()
			data, err := json.Marshal(saved)
			Expect(err).NotTo(HaveOccurred())
			Expect(repo.Set("installed-app-definition:git", string(data))).To(Succeed())
			current := newGit()
			current.Verify.Binary = "git-cli"
			resolve := func() types.InstallOption {
				GinkgoHelper()
				definition, found, err := channels.StatusDefinition(repo, current, true, "git")
				Expect(err).NotTo(HaveOccurred())
				Expect(found).To(BeTrue())
				return definition.SelectedOption()
			}
			Expect(resolve().StatusCommand()).To(Equal("git-cli"))
			Expect(resolve().InstalledBinary()).To(BeEmpty())
			current.Install[0].Config = map[string]any{"packages": []string{"new-git"}}
			Expect(resolve().StatusCommand()).To(BeEmpty())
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
			Expect(channels.InferRecordedChannel(inventory.Receipt{Manager: "mise"}, app)).To(Equal("mise"))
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
		It("reads channel, channels map, and the stack with a comma-separated or list default", func() {
			viper.Set("channel", "mise")
			viper.Set("channels", map[string]any{"Kimi Code": "curlpipe"})
			viper.Set("stack", map[string]any{"runtimes": "mise", "default": "official, mise, brew"})

			prefs := channels.PreferencesFromViper()
			Expect(prefs.Channel).To(Equal("mise"))
			Expect(prefs.AppChannels).To(HaveKeyWithValue("kimi code", "curlpipe"))
			Expect(prefs.Stack.Roles).To(Equal(map[string]string{"runtimes": "mise"}))
			Expect(prefs.Stack.Default).To(Equal([]string{"official", "mise", "brew"}))
		})
	})
})
