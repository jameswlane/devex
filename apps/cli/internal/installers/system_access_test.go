package installers

import (
	"context"
	"encoding/json"
	"errors"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

type fakeSystemAccessDescriber struct {
	meta            sdk.PluginMetadata
	ensureErr       error
	desc            sdk.Description
	describeErr     error
	ensuredPlugin   string
	ensuredMinVer   string
	ensureCalls     int
	describedPlugin string
	describedReq    sdk.Request
	describeCalls   int
}

func (f *fakeSystemAccessDescriber) EnsurePluginVersionWithContext(_ context.Context, pluginName, minVersion string) (sdk.PluginMetadata, error) {
	f.ensureCalls++
	f.ensuredPlugin = pluginName
	f.ensuredMinVer = minVersion
	return f.meta, f.ensureErr
}

// InstalledPlugins reports meta as the installed copy of any plugin.
func (f *fakeSystemAccessDescriber) InstalledPlugins(context.Context) map[string]sdk.PluginMetadata {
	return map[string]sdk.PluginMetadata{"package-manager-docker": f.meta}
}

func (f *fakeSystemAccessDescriber) DescribePlugin(_ context.Context, pluginName string, req sdk.Request) (sdk.Description, error) {
	f.describeCalls++
	f.describedPlugin = pluginName
	f.describedReq = req
	return f.desc, f.describeErr
}

var _ = Describe("NeedsSystemAccess (#1265)", func() {
	BeforeEach(func() {
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
	})

	It("builds the plugin-step request with min version and reports true for a system action", func() {
		describer := &fakeSystemAccessDescriber{
			desc: sdk.Description{
				SchemaVersion: sdk.DescriptionSchemaVersion,
				Plugin:        "package-manager-docker",
				Command:       sdk.CommandEnsureInstalled,
				Actions: []sdk.PlannedAction{
					{Kind: sdk.ActionPackage, Target: "docker", Scope: sdk.ScopeSystem},
				},
			},
		}
		app := types.CrossPlatformApp{
			Name: "docker",
			Install: []types.InstallOption{{
				Provider:  types.InstallMethodPlugin,
				Platforms: []string{"linux"},
				Config: map[string]any{
					"packages": []string{"package-manager-docker@0.1.9", "ensure-installed"},
					"options":  map[string]any{"flags": []string{"--add-user"}},
				},
			}},
		}

		needs, err := needsSystemAccess(context.Background(), describer, app)
		Expect(err).NotTo(HaveOccurred())
		Expect(needs).To(BeTrue())
		Expect(describer.ensuredPlugin).To(Equal("package-manager-docker"))
		Expect(describer.ensuredMinVer).To(Equal("0.1.9"))
		Expect(describer.describedPlugin).To(Equal("package-manager-docker"))
		Expect(describer.describedReq.Command).To(Equal(sdk.CommandEnsureInstalled))
		var settings map[string]any
		Expect(json.Unmarshal(describer.describedReq.Settings, &settings)).To(Succeed())
		Expect(settings).To(Equal(map[string]any{"add_user": true}))
	})

	It("ensures the plugin before checking structured items and preserves user scope", func() {
		describer := &fakeSystemAccessDescriber{
			meta: sdk.PluginMetadata{
				PluginInfo: sdk.PluginInfo{
					Name:    "package-manager-flatpak",
					Schemas: []string{"item"},
				},
			},
			desc: sdk.Description{
				SchemaVersion: sdk.DescriptionSchemaVersion,
				Plugin:        "package-manager-flatpak",
				Command:       sdk.CommandInstall,
				Actions: []sdk.PlannedAction{
					{Kind: sdk.ActionPackage, Target: "app.zen_browser.zen", Scope: sdk.ScopeUser},
				},
			},
		}
		app := types.CrossPlatformApp{
			Name: "zen-browser",
			Install: []types.InstallOption{{
				Provider:  "flatpak",
				Scope:     "user",
				Platforms: []string{"linux"},
				Config: map[string]any{
					"packages": []string{"app.zen_browser.zen"},
				},
			}},
		}

		needs, err := needsSystemAccess(context.Background(), describer, app)
		Expect(err).NotTo(HaveOccurred())
		Expect(needs).To(BeFalse())
		Expect(describer.ensuredPlugin).To(Equal("package-manager-flatpak"))
		Expect(describer.describedReq.Command).To(Equal(sdk.CommandInstall))
		Expect(describer.describedReq.Options.Scope).To(Equal("user"))
		Expect(describer.describedReq.Items).To(HaveLen(1))
		var item map[string]any
		Expect(json.Unmarshal(describer.describedReq.Items[0], &item)).To(Succeed())
		Expect(item["id"]).To(Equal("zen-browser"))
		Expect(item["packages"]).To(Equal([]any{"app.zen_browser.zen"}))
	})

	It("builds a package-list request with option scope when flags carry none", func() {
		describer := &fakeSystemAccessDescriber{
			desc: sdk.Description{
				SchemaVersion: sdk.DescriptionSchemaVersion,
				Plugin:        "package-manager-flatpak",
				Command:       sdk.CommandInstall,
				Actions: []sdk.PlannedAction{
					{Kind: sdk.ActionPackage, Target: "app.zen_browser.zen", Scope: sdk.ScopeSystem},
				},
			},
		}
		app := types.CrossPlatformApp{
			Name: "zen-browser",
			Install: []types.InstallOption{{
				Provider:  "flatpak",
				Scope:     "user",
				Platforms: []string{"linux"},
				Config: map[string]any{
					"packages": []string{"app.zen_browser.zen"},
				},
			}},
		}

		needs, err := needsSystemAccess(context.Background(), describer, app)
		Expect(err).NotTo(HaveOccurred())
		Expect(needs).To(BeTrue())
		Expect(describer.describedPlugin).To(Equal("package-manager-flatpak"))
		Expect(describer.describedReq.Command).To(Equal(sdk.CommandInstall))
		Expect(describer.describedReq.Options.Scope).To(Equal("user"))
		Expect(describer.describedReq.Items).To(HaveLen(1))
		var item sdk.PackagesItem
		Expect(json.Unmarshal(describer.describedReq.Items[0], &item)).To(Succeed())
		Expect(item.ID).To(Equal("app.zen_browser.zen"))
		Expect(item.Packages).To(Equal([]string{"app.zen_browser.zen"}))
	})

	It("returns false without error when describe is unsupported", func() {
		describer := &fakeSystemAccessDescriber{describeErr: sdk.ErrDescribeUnsupported}
		app := types.CrossPlatformApp{
			Name: "aur-tool",
			Install: []types.InstallOption{{
				Provider:  "yay",
				Platforms: []string{"linux"},
				Config:    map[string]any{"packages": []string{"aur-tool"}},
			}},
		}

		needs, err := needsSystemAccess(context.Background(), describer, app)
		Expect(err).NotTo(HaveOccurred())
		Expect(needs).To(BeFalse())
	})

	It("returns other describe errors", func() {
		describer := &fakeSystemAccessDescriber{describeErr: errors.New("boom")}
		app := types.CrossPlatformApp{
			Name: "aur-tool",
			Install: []types.InstallOption{{
				Provider:  "yay",
				Platforms: []string{"linux"},
				Config:    map[string]any{"packages": []string{"aur-tool"}},
			}},
		}

		needs, err := needsSystemAccess(context.Background(), describer, app)
		Expect(err).To(MatchError("boom"))
		Expect(needs).To(BeFalse())
	})

	DescribeTable("returns false without asking plugins for skipped providers",
		func(app types.CrossPlatformApp) {
			describer := &fakeSystemAccessDescriber{}
			needs, err := needsSystemAccess(context.Background(), describer, app)
			Expect(err).NotTo(HaveOccurred())
			Expect(needs).To(BeFalse())
			Expect(describer.ensureCalls).To(Equal(0))
			Expect(describer.describeCalls).To(Equal(0))
		},
		Entry("empty provider", types.CrossPlatformApp{Name: "empty"}),
		Entry("script provider", types.CrossPlatformApp{
			Name:    "script-app",
			Install: []types.InstallOption{{Provider: "script", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"echo hi"}}}},
		}),
		Entry("docker provider", types.CrossPlatformApp{
			Name:    "postgres",
			Install: []types.InstallOption{{Provider: "docker", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"postgres:16"}}}},
		}),
		Entry("hook-driven curlpipe", types.CrossPlatformApp{
			Name: "hook-app",
			Install: []types.InstallOption{{
				Provider:  "curlpipe",
				Platforms: []string{"linux"},
				Hooks:     types.Hooks{PreInstall: []types.InstallCommand{{Shell: "echo install"}}},
			}},
		}),
		Entry("unknown catalog policy", types.CrossPlatformApp{
			Name:    "mystery",
			Install: []types.InstallOption{{Provider: "unknown-provider", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"foo"}}}},
		}),
	)

	It("returns false without asking when catalog policy is missing for a registered provider", func() {
		DeferCleanup(providers.PinForTesting(providers.Provider{Name: "unpolicied", Plugin: "package-manager-unpolicied", Platforms: []string{"linux"}}))
		describer := &fakeSystemAccessDescriber{}
		needs, err := needsSystemAccess(context.Background(), describer, types.CrossPlatformApp{
			Name:    "tool",
			Install: []types.InstallOption{{Provider: "unpolicied", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"tool"}}}},
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(needs).To(BeFalse())
		Expect(describer.ensureCalls).To(Equal(0))
		Expect(describer.describeCalls).To(Equal(0))
	})
})
