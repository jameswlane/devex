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
		GinkgoT().Setenv("MISE_LOCAL", "0")
	})

	Describe("install", func() {
		Context("with invalid tools", func() {
			It("should return error for empty tool list", func() {
				_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).Build())
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("no tools specified"))
			})

			It("should return error for invalid tool specification", func() {
				_, err := sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandInstall, main.MiseItem{
					ID:    "bad",
					Tools: []main.MiseToolSpec{{Tool: "tool;echo hacked"}},
				}))
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("invalid tool specification"))
			})

			It("rejects string backend prefix inside tool when backend field is unset", func() {
				_, err := sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandInstall, main.MiseItem{
					ID:    "bad-backend",
					Tools: []main.MiseToolSpec{{Tool: "npm:foo", Version: "latest"}},
				}))
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("structured backend field"))
			})

			It("rejects inline @version inside tool field", func() {
				_, err := sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandInstall, main.MiseItem{
					ID:    "bad-ver",
					Tools: []main.MiseToolSpec{{Tool: "node@24"}},
				}))
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("structured version field"))
			})
		})

		It("reports planned results on dry-run without invoking mise", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "mise")
			req := sdktest.NewRequest(sdk.CommandInstall).
				Item(main.MiseItem{ID: "Node.js", Tools: []main.MiseToolSpec{{Tool: "node", Version: "24"}}}).
				Item(main.MiseItem{ID: "Go", Tools: []main.MiseToolSpec{{Tool: "go", Version: "latest"}}}).
				DryRun(true).
				Build()

			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(2))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusPlanned))
			Expect(resp.Results[1].Status).To(Equal(sdk.StatusPlanned))
			Expect(recorder.Calls("mise")).To(BeEmpty())
		})

		It("batches multiple items into ONE mise use call", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "mise")
			req := miseItemReq(sdk.CommandInstall,
				main.MiseItem{ID: "Node.js", Tools: []main.MiseToolSpec{{Tool: "node", Version: "lts"}}},
				main.MiseItem{ID: "Go", Tools: []main.MiseToolSpec{{Tool: "go", Version: "latest"}}},
				main.MiseItem{ID: "Python", Tools: []main.MiseToolSpec{{Tool: "python", Version: "latest"}}},
			)

			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(3))
			for _, res := range resp.Results {
				Expect(res.Status).To(Equal(sdk.StatusInstalled))
			}
			Expect(recorder.Calls("mise")).To(Equal([]sdktest.Call{
				{Args: []string{"use", "--global", "node@lts", "go@latest", "python@latest"}},
			}))
		})

		It("formats backend, backend_options, and version into a single mise use call", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "mise")
			req := miseItemReq(sdk.CommandInstall,
				main.MiseItem{
					ID: "Aider",
					Tools: []main.MiseToolSpec{
						{Tool: "uv", Version: "latest", KeepOnUninstall: true},
						{Backend: "pipx", Tool: "aider-chat", Version: "latest", BackendOptions: map[string]string{"python": "3.12"}},
					},
				},
			)

			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(recorder.Calls("mise")).To(Equal([]sdktest.Call{
				{Args: []string{"use", "--global", "uv@latest", "pipx:aider-chat[python=3.12]@latest"}},
			}))
		})

		It("honors global: false on an item", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "mise")
			local := false
			req := miseItemReq(sdk.CommandInstall, main.MiseItem{
				ID:     "Go",
				Global: &local,
				Tools:  []main.MiseToolSpec{{Tool: "go", Version: "latest"}},
			})

			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(recorder.Calls("mise")).To(Equal([]sdktest.Call{
				{Args: []string{"use", "go@latest"}},
			}))
		})
	})

	Describe("uninstall", func() {
		It("returns error for empty tool list", func() {
			_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandUninstall).Build())
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("no tools specified"))
		})

		It("keeps keep_on_uninstall prerequisite runtimes and removes only primary tools in one call", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "mise")
			req := miseItemReq(sdk.CommandUninstall,
				main.MiseItem{
					ID: "Gemini CLI",
					Tools: []main.MiseToolSpec{
						{Tool: "node", Version: "24", KeepOnUninstall: true},
						{Backend: "npm", Tool: "@google/gemini-cli", Version: "latest"},
					},
				},
				main.MiseItem{
					ID: "Aider",
					Tools: []main.MiseToolSpec{
						{Tool: "uv", Version: "latest", KeepOnUninstall: true},
						{Backend: "pipx", Tool: "aider-chat", Version: "latest", BackendOptions: map[string]string{"python": "3.12"}},
					},
				},
			)

			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(2))
			Expect(recorder.Calls("mise")).To(Equal([]sdktest.Call{
				{Args: []string{"ls", "--global", "--json"}},
				{Args: []string{"unuse", "--yes", "--global", "npm:@google/gemini-cli", "pipx:aider-chat"}},
			}))
		})
	})

	Describe("items whose tools are all kept or absent", func() {
		It("removes nothing and upgrades nothing when every tool is a kept runtime", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "mise")
			item := main.MiseItem{ID: "Runtime only", Tools: []main.MiseToolSpec{{Tool: "node", Version: "24", KeepOnUninstall: true}}}

			resp, err := sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandUninstall, item))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{{Item: "Runtime only", Status: sdk.StatusSkipped}}))
			resp, err = sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandUpgrade, item))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{{Item: "Runtime only", Status: sdk.StatusSkipped}}))
			Expect(recorder.Calls("mise")).To(BeEmpty())
		})

		It("skips a kept-only item in a mixed upgrade batch and upgrades the rest", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "mise")
			resp, err := sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandUpgrade,
				main.MiseItem{ID: "Runtime only", Tools: []main.MiseToolSpec{{Tool: "node", Version: "24", KeepOnUninstall: true}}},
				main.MiseItem{ID: "Go", Tools: []main.MiseToolSpec{{Tool: "go", Version: "latest"}}},
			))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusSkipped))
			Expect(resp.Results[1].Status).To(Equal(sdk.StatusUpgraded))
			Expect(recorder.Calls("mise")).To(Equal([]sdktest.Call{{Args: []string{"upgrade", "go"}}}))
		})

		It("removes nothing without mise when every item is kept-only", func() {
			GinkgoT().Setenv("PATH", GinkgoT().TempDir())
			GinkgoT().Setenv("HOME", GinkgoT().TempDir())
			resp, err := sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandUninstall,
				main.MiseItem{ID: "Runtime only", Tools: []main.MiseToolSpec{{Tool: "node", KeepOnUninstall: true}}}))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{{Item: "Runtime only", Status: sdk.StatusSkipped}}))
		})

		It("rejects a catalog item with an empty tools list instead of reading its id as a tool", func() {
			_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).
				Item(map[string]any{"id": "python", "tools": []any{}}).Build())
			Expect(err).To(MatchError(ContainSubstring("lists no tools")))
		})
	})

	Describe("upgrade", func() {
		It("upgrades multiple structured items in one mise upgrade call without upgrading keep_on_uninstall runtimes", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "mise")
			req := miseItemReq(sdk.CommandUpgrade,
				main.MiseItem{ID: "Node.js", Tools: []main.MiseToolSpec{{Tool: "node", Version: "24"}}},
				main.MiseItem{
					ID: "Gemini CLI",
					Tools: []main.MiseToolSpec{
						{Tool: "node", Version: "24", KeepOnUninstall: true},
						{Backend: "npm", Tool: "@google/gemini-cli", Version: "latest"},
					},
				},
			)

			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(2))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusUpgraded))
			Expect(resp.Results[1].Status).To(Equal(sdk.StatusUpgraded))
			Expect(recorder.Calls("mise")).To(Equal([]sdktest.Call{
				{Args: []string{"upgrade", "node@24", "npm:@google/gemini-cli"}},
			}))
		})
	})

	Describe("is-installed", func() {
		It("checks multiple items in a single mise ls --installed --json call", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "mise")
			recorder.Script("mise", []string{"ls", "--installed", "--json"}, sdktest.Response{
				Stdout: `{"node":[{"version":"24.5.0","requested_version":"24","installed":true}],"go":[{"version":"1.26.2","requested_version":"latest","installed":true}],"npm:@google/gemini-cli":[{"version":"0.2.0","requested_version":"latest","installed":true}]}`,
			})

			req := miseItemReq(sdk.CommandIsInstalled,
				main.MiseItem{ID: "Node.js", Tools: []main.MiseToolSpec{{Tool: "node", Version: "24"}}},
				main.MiseItem{ID: "Go", Tools: []main.MiseToolSpec{{Tool: "go", Version: "latest"}}},
				main.MiseItem{ID: "Python", Tools: []main.MiseToolSpec{{Tool: "python", Version: "latest"}}},
				main.MiseItem{ID: "Gemini CLI", Tools: []main.MiseToolSpec{
					{Tool: "node", Version: "24", KeepOnUninstall: true},
					{Backend: "npm", Tool: "@google/gemini-cli", Version: "latest"},
				}},
			)

			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{
				{Item: "Node.js", Status: sdk.StatusInstalled},
				{Item: "Go", Status: sdk.StatusInstalled},
				{Item: "Python", Status: sdk.StatusNotInstalled},
				{Item: "Gemini CLI", Status: sdk.StatusInstalled},
			}))
			Expect(recorder.Calls("mise")).To(Equal([]sdktest.Call{
				{Args: []string{"ls", "--installed", "--json"}},
			}))
		})

		It("reports an item not installed when its kept runtime is missing", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "mise")
			recorder.Script("mise", []string{"ls", "--installed", "--json"}, sdktest.Response{
				Stdout: `{"npm:@google/gemini-cli":[{"version":"0.2.0","requested_version":"latest","installed":true}]}`,
			})
			resp, err := sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandIsInstalled,
				main.MiseItem{ID: "Gemini CLI", Tools: []main.MiseToolSpec{
					{Tool: "node", Version: "24", KeepOnUninstall: true},
					{Backend: "npm", Tool: "@google/gemini-cli", Version: "latest"},
				}}))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{{Item: "Gemini CLI", Status: sdk.StatusNotInstalled}}))
		})

		It("reports not_installed without error when mise is absent", func() {
			GinkgoT().Setenv("PATH", GinkgoT().TempDir())
			GinkgoT().Setenv("HOME", GinkgoT().TempDir())

			req := miseItemReq(sdk.CommandIsInstalled,
				main.MiseItem{ID: "Node.js", Tools: []main.MiseToolSpec{{Tool: "node", Version: "lts"}}},
			)
			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{
				{Item: "Node.js", Status: sdk.StatusNotInstalled},
			}))
		})
	})

	Describe("search and list", func() {
		It("rejects empty search term", func() {
			_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("search").Build())
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("no search term specified"))
		})

		It("runs list in one mise ls call", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "mise")
			_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandList).Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(recorder.Calls("mise")).To(Equal([]sdktest.Call{
				{Args: []string{"ls"}},
			}))
		})
	})
})
