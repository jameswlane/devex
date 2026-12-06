package main_test

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	main "github.com/jameswlane/devex/packages/package-manager-mise"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

var _ = Describe("Tool Manager", func() {
	var plugin *main.MisePlugin

	BeforeEach(func() {
		plugin = main.NewMisePlugin()
		plugin.InitLogger(sdk.NewDefaultLogger(false))
	})

	Describe("install", func() {
		Context("with invalid tools", func() {
			It("should return error for empty tool list", func() {
				_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).Build())
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("no tools specified"))
			})

			It("should return error for invalid tool specification", func() {
				_, err := sdktest.RunProvider(context.Background(), plugin, miseToolsReq(sdk.CommandInstall, "tool;echo hacked"))
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("invalid tool specification"))
			})
		})

		It("reports planned results on dry-run without invoking mise", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "mise")
			req := sdktest.NewRequest(sdk.CommandInstall).
				Item(sdk.PackagesItem{ID: "node@24", Packages: []string{"node@24"}}).
				Item(sdk.PackagesItem{ID: "go@latest", Packages: []string{"go@latest"}}).
				DryRun(true).
				Build()

			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(2))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusPlanned))
			Expect(resp.Results[1].Status).To(Equal(sdk.StatusPlanned))
			Expect(recorder.Calls("mise")).To(BeEmpty())
		})

		It("honors local setting over default global flag", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "mise")
			GinkgoT().Setenv("MISE_LOCAL", "0")
			req := sdktest.NewRequest(sdk.CommandInstall).
				Item(sdk.PackagesItem{ID: "go@latest", Packages: []string{"go@latest"}}).
				Settings(map[string]any{"local": true}).
				Build()

			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(recorder.Calls("mise")).To(Equal([]sdktest.Call{
				{Args: []string{"use", "go@latest"}},
			}))
		})
	})

	Describe("uninstall", func() {
		Context("with invalid tools", func() {
			It("should return error for empty tool list", func() {
				_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandUninstall).Build())
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("no tools specified"))
			})

			It("should return error for invalid tool specification", func() {
				_, err := sdktest.RunProvider(context.Background(), plugin, miseToolsReq(sdk.CommandUninstall, "tool;rm -rf /"))
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("invalid tool specification"))
			})
		})
	})

	Describe("update and upgrade", func() {
		It("should return error for invalid tool specification", func() {
			_, err := sdktest.RunProvider(context.Background(), plugin, miseToolsReq(sdk.CommandUpgrade, "node;echo hacked"))
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("invalid tool specification"))
		})

		It("supports standard upgrade command as well as update", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "mise")
			resp, err := sdktest.RunProvider(context.Background(), plugin, miseToolsReq(sdk.CommandUpgrade, "node@24"))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(1))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusUpgraded))
			Expect(recorder.Calls("mise")).To(Equal([]sdktest.Call{
				{Args: []string{"upgrade", "node@24"}},
			}))
		})
	})

	Describe("search", func() {
		Context("with invalid search terms", func() {
			It("should return error for empty search term", func() {
				_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("search").Build())
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("no search term specified"))
			})

			It("should validate search term for dangerous characters", func() {
				_, err := sdktest.RunProvider(context.Background(), plugin, miseToolsReq("search", "node;echo"))
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("invalid search term"))
			})
		})
	})

	Describe("is-installed", func() {
		Context("with valid tool", func() {
			It("returns installed status when mise where reports an install path", func() {
				recorder := sdktest.NewRecorder(GinkgoT(), "mise")
				recorder.Script("mise", []string{"where", "node@24"}, sdktest.Response{
					ExitCode: 0,
					Stdout:   "/home/devex-test-user/.local/share/mise/installs/node/24.1.0\n",
				})

				resp, err := sdktest.RunProvider(context.Background(), plugin, miseToolsReq(sdk.CommandIsInstalled, "node@24"))
				Expect(err).NotTo(HaveOccurred())
				Expect(resp.Results).To(HaveLen(1))
				Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
				Expect(recorder.Calls("mise")).To(Equal([]sdktest.Call{
					{Args: []string{"where", "node@24"}},
				}))
			})

			It("passes backend tool specs through install, is-installed, and uninstall", func() {
				recorder := sdktest.NewRecorder(GinkgoT(), "mise")
				GinkgoT().Setenv("MISE_LOCAL", "0")
				recorder.Script("mise", []string{"where", "aqua:aaif-goose/goose"}, sdktest.Response{
					ExitCode: 0,
					Stdout:   "/home/devex-test-user/.local/share/mise/installs/aqua-aaif-goose-goose/1.61.0\n",
				})

				_, err := sdktest.RunProvider(context.Background(), plugin, miseToolsReq(sdk.CommandInstall, "aqua:aaif-goose/goose@latest"))
				Expect(err).To(Succeed())
				resp, err := sdktest.RunProvider(context.Background(), plugin, miseToolsReq(sdk.CommandIsInstalled, "aqua:aaif-goose/goose"))
				Expect(err).To(Succeed())
				Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
				_, err = sdktest.RunProvider(context.Background(), plugin, miseToolsReq(sdk.CommandUninstall, "aqua:aaif-goose/goose"))
				Expect(err).To(Succeed())
				_, err = sdktest.RunProvider(context.Background(), plugin, miseToolsReq(sdk.CommandInstall, "pipx:aider-chat[python=3.12]@latest"))
				Expect(err).To(Succeed())
				_, err = sdktest.RunProvider(context.Background(), plugin, miseToolsReq(sdk.CommandUninstall, "pipx:aider-chat"))
				Expect(err).To(Succeed())

				Expect(recorder.Calls("mise")).To(Equal([]sdktest.Call{
					{Args: []string{"use", "--global", "aqua:aaif-goose/goose@latest"}},
					{Args: []string{"where", "aqua:aaif-goose/goose"}},
					{Args: []string{"unuse", "--global", "aqua:aaif-goose/goose"}},
					{Args: []string{"prune", "--yes", "aqua:aaif-goose/goose"}},
					{Args: []string{"use", "--global", "pipx:aider-chat[python=3.12]@latest"}},
					{Args: []string{"unuse", "--global", "pipx:aider-chat"}},
					{Args: []string{"prune", "--yes", "pipx:aider-chat"}},
				}))
			})

			It("passes a version alias such as node@lts through to mise where", func() {
				recorder := sdktest.NewRecorder(GinkgoT(), "mise")
				recorder.Script("mise", []string{"where", "node@lts"}, sdktest.Response{
					ExitCode: 0,
					Stdout:   "/home/devex-test-user/.local/share/mise/installs/node/24.1.0\n",
				})

				resp, err := sdktest.RunProvider(context.Background(), plugin, miseToolsReq(sdk.CommandIsInstalled, "node@lts"))
				Expect(err).To(Succeed())
				Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
				Expect(recorder.Calls("mise")).To(Equal([]sdktest.Call{
					{Args: []string{"where", "node@lts"}},
				}))
			})

			It("returns not_installed with exit 0 when mise where exits non-zero for a missing tool", func() {
				recorder := sdktest.NewRecorder(GinkgoT(), "mise")
				recorder.Script("mise", []string{"where", "node@24"}, sdktest.Response{
					ExitCode: 1,
					Stderr:   "mise ERROR node@24 not installed\n",
				})

				resp, err := sdktest.RunProvider(context.Background(), plugin, miseToolsReq(sdk.CommandIsInstalled, "node@24"))
				Expect(err).NotTo(HaveOccurred())
				Expect(resp.Results).To(HaveLen(1))
				Expect(resp.Results[0].Item).To(Equal("node@24"))
				Expect(resp.Results[0].Status).To(Equal(sdk.StatusNotInstalled))
				Expect(recorder.Calls("mise")).To(Equal([]sdktest.Call{
					{Args: []string{"where", "node@24"}},
				}))
			})

			It("reports per-item installed and not_installed when only runtime is installed", func() {
				recorder := sdktest.NewRecorder(GinkgoT(), "mise")
				recorder.Script("mise", []string{"where", "uv@latest"}, sdktest.Response{
					ExitCode: 0,
					Stdout:   "/home/devex-test-user/.local/share/mise/installs/uv/0.13.10\n",
				})
				recorder.Script("mise", []string{"where", "pipx:aider-chat[python=3.12]@latest"}, sdktest.Response{
					ExitCode: 1,
					Stderr:   "mise ERROR pipx:aider-chat@latest not installed\n",
				})

				resp, err := sdktest.RunProvider(context.Background(), plugin, miseToolsReq(sdk.CommandIsInstalled, "uv@latest", "pipx:aider-chat[python=3.12]@latest"))
				Expect(err).NotTo(HaveOccurred())
				Expect(resp.Results).To(HaveLen(2))
				Expect(resp.Results[0].Item).To(Equal("uv@latest"))
				Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
				Expect(resp.Results[1].Item).To(Equal("pipx:aider-chat[python=3.12]@latest"))
				Expect(resp.Results[1].Status).To(Equal(sdk.StatusNotInstalled))
			})

			It("returns a wrapped error when mise where fails for another reason", func() {
				recorder := sdktest.NewRecorder(GinkgoT(), "mise")
				recorder.Script("mise", []string{"where", "node@24"}, sdktest.Response{
					ExitCode: 1,
					Stderr:   "mise ERROR Invalid TOML in config file\n",
				})

				_, err := sdktest.RunProvider(context.Background(), plugin, miseToolsReq(sdk.CommandIsInstalled, "node@24"))
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("failed to check whether tool 'node@24' is installed"))
			})

			It("returns not_installed with exit 0 when mise where prints empty output", func() {
				recorder := sdktest.NewRecorder(GinkgoT(), "mise")
				recorder.Script("mise", []string{"where", "node@24"}, sdktest.Response{
					ExitCode: 0,
					Stdout:   "   \n",
				})

				resp, err := sdktest.RunProvider(context.Background(), plugin, miseToolsReq(sdk.CommandIsInstalled, "node@24"))
				Expect(err).NotTo(HaveOccurred())
				Expect(resp.Results).To(HaveLen(1))
				Expect(resp.Results[0].Status).To(Equal(sdk.StatusNotInstalled))
			})

			It("returns a wrapped error when mise cannot be executed", func() {
				sdktest.NewRecorder(GinkgoT())

				_, err := sdktest.RunProvider(context.Background(), plugin, miseToolsReq(sdk.CommandIsInstalled, "node@24"))
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("failed to check whether tool 'node@24' is installed"))
			})
		})

		Context("with invalid tool", func() {
			It("should return error for empty tool", func() {
				_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandIsInstalled).Build())
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("no tool specified"))
			})

			It("should validate tool specification", func() {
				_, err := sdktest.RunProvider(context.Background(), plugin, miseToolsReq(sdk.CommandIsInstalled, "tool;echo"))
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("invalid tool specification"))
			})
		})
	})

	Describe("protocol v2 metadata and schema", func() {
		It("exposes v2 manifest metadata", func() {
			info := plugin.Info()
			Expect(info.APIVersion).To(Equal(sdk.APIVersion))
			Expect(info.Provides).To(ContainElement("mise"))
			Expect(info.Roles).To(ContainElement("package-manager"))
		})

		It("refuses unsupported protocol versions", func() {
			req := sdktest.NewRequest(sdk.CommandInstall).
				APIVersion(1).
				Item(sdk.PackagesItem{ID: "node@24", Packages: []string{"node@24"}}).
				Build()
			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).To(HaveOccurred())
		})

		It("serves schema for items and settings", func() {
			resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandSchema).Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(1))
		})
	})
})
