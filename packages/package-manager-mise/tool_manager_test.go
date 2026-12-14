package main_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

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

		It("writes a global: false item to the nearest project config directory (#907)", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "mise")
			home := GinkgoT().TempDir()
			project := filepath.Join(home, "proj")
			sub := filepath.Join(project, "sub")
			Expect(os.MkdirAll(sub, 0o755)).To(Succeed())
			chdir(sub)
			globalConfig := filepath.Join(home, ".config", "mise", "config.toml")
			recorder.Script("mise", []string{"-C", main.OutsideProjectDir(), "config", "ls", "--json"}, sdktest.Response{
				Stdout: configList(globalConfig),
			})
			recorder.Script("mise", []string{"config", "ls", "--json"}, sdktest.Response{
				Stdout: configList(filepath.Join(project, "mise.toml"), globalConfig),
			})

			_, err := sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandInstall, localGo()))
			Expect(err).NotTo(HaveOccurred())
			Expect(recorder.Calls("mise")).To(ContainElement(sdktest.Call{Args: []string{"use", "--path", project, "go@latest"}}))
		})

		It("writes a global: false item to the working directory outside any project (#907)", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "mise")
			home := GinkgoT().TempDir()
			GinkgoT().Setenv("HOME", home)
			GinkgoT().Setenv("USERPROFILE", home)
			dir := filepath.Join(home, "code")
			Expect(os.MkdirAll(dir, 0o755)).To(Succeed())
			chdir(dir)
			wd, err := os.Getwd()
			Expect(err).NotTo(HaveOccurred())
			globalConfig := filepath.Join(home, ".config", "mise", "config.toml")
			// A ~/mise.toml is not a project: mise ignores it as project config.
			recorder.Script("mise", []string{"-C", main.OutsideProjectDir(), "config", "ls", "--json"}, sdktest.Response{
				Stdout: configList(globalConfig),
			})
			recorder.Script("mise", []string{"config", "ls", "--json"}, sdktest.Response{
				Stdout: configList(filepath.Join(home, "mise.toml"), globalConfig),
			})

			_, err = sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandInstall, localGo()))
			Expect(err).NotTo(HaveOccurred())
			Expect(recorder.Calls("mise")).To(ContainElement(sdktest.Call{Args: []string{"use", "--path", wd, "go@latest"}}))
		})

		It("refuses a global: false item from the home directory instead of writing global config (#907)", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "mise")
			home := GinkgoT().TempDir()
			GinkgoT().Setenv("HOME", home)
			GinkgoT().Setenv("USERPROFILE", home)
			chdir(home)

			_, err := sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandInstall, localGo()))
			Expect(err).To(MatchError(ContainSubstring("need a project directory")))
			Expect(recorder.Calls("mise")).NotTo(ContainElement(HaveField("Args", ContainElement("use"))))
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
		It("removes a global: false item's pin from the project config that holds it (#907)", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "mise")
			projectConfig := filepath.Join(inProject(recorder), "mise.toml")
			recorder.Script("mise", []string{"ls", "--project", "--json"}, sdktest.Response{
				Stdout: `{"go":[{"version":"1.26.2","requested_version":"latest","installed":true,"source":{"type":"mise.toml","path":` + jsonString(projectConfig) + `}}]}`,
			})

			resp, err := sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandUninstall, localGo()))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusRemoved))
			Expect(recorder.Calls("mise")).To(Equal(append(projectLookupCalls(),
				sdktest.Call{Args: []string{"ls", "--project", "--json"}},
				sdktest.Call{Args: []string{"unuse", "--yes", "--path", projectConfig, "go"}},
			)))
		})

		It("leaves the global pin alone when a global: false item has no project pin (#907)", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "mise")
			inProject(recorder)
			recorder.Script("mise", []string{"ls", "--project", "--json"}, sdktest.Response{Stdout: `{}`})

			resp, err := sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandUninstall, localGo()))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{{Item: "Go", Status: sdk.StatusSkipped}}))
			Expect(recorder.Calls("mise")).To(Equal(append(projectLookupCalls(),
				sdktest.Call{Args: []string{"ls", "--project", "--json"}},
			)))
		})

		It("leaves a parent project's pin alone when the nearest project doesn't pin the tool (#907)", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "mise")
			project := inProject(recorder)
			parentConfig := filepath.Join(filepath.Dir(project), "mise.toml")
			recorder.Script("mise", []string{"ls", "--project", "--json"}, sdktest.Response{
				Stdout: `{"go":[{"version":"1.26.2","requested_version":"latest","installed":true,"source":{"type":"mise.toml","path":` + jsonString(parentConfig) + `}}]}`,
			})

			resp, err := sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandUninstall, localGo()))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{{Item: "Go", Status: sdk.StatusSkipped}}))
			Expect(recorder.Calls("mise")).NotTo(ContainElement(HaveField("Args", ContainElement("unuse"))))
		})

		It("never treats the write_targets.tools file as project config (#907)", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "mise")
			target := filepath.Join(inProject(recorder), "mise.toml")

			resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandUninstall).
				Item(localGo()).
				Settings(main.MiseSettings{WriteTargets: &main.MiseWriteTargets{Tools: target}}).
				Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{{Item: "Go", Status: sdk.StatusSkipped}}))
			Expect(recorder.Calls("mise")).To(Equal(projectLookupCalls()))
		})

		It("removes nothing outside a project for a global: false item (#907)", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "mise")
			chdir(GinkgoT().TempDir())

			resp, err := sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandUninstall, localGo()))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{{Item: "Go", Status: sdk.StatusSkipped}}))
			Expect(recorder.Calls("mise")).To(Equal(projectLookupCalls()))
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
			recorder.Script("mise", globalPinsArgs(), sdktest.Response{Stdout: `{"go":[{"version":"1.26.2","requested_version":"latest"}]}`})
			resp, err := sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandUpgrade,
				main.MiseItem{ID: "Runtime only", Tools: []main.MiseToolSpec{{Tool: "node", Version: "24", KeepOnUninstall: true}}},
				main.MiseItem{ID: "Go", Tools: []main.MiseToolSpec{{Tool: "go", Version: "latest"}}},
			))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusSkipped))
			Expect(resp.Results[1].Status).To(Equal(sdk.StatusUpgraded))
			Expect(recorder.Calls("mise")).To(Equal([]sdktest.Call{
				{Args: globalPinsArgs()},
				{Args: []string{"upgrade", "--global", "go"}},
			}))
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
			recorder.Script("mise", globalPinsArgs(), sdktest.Response{
				Stdout: `{"node":[{"version":"24.5.0","requested_version":"24"}],"npm:@google/gemini-cli":[{"version":"0.2.0","requested_version":"latest"}]}`,
			})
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
				{Args: globalPinsArgs()},
				{Args: []string{"upgrade", "--global", "node@24", "npm:@google/gemini-cli"}},
			}))
		})

		It("upgrades each scope's pins in its own call (#907)", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "mise")
			projectConfig := filepath.Join(inProject(recorder), "mise.toml")
			recorder.Script("mise", globalPinsArgs(), sdktest.Response{Stdout: `{"node":[{"version":"24.5.0","requested_version":"24"}]}`})
			recorder.Script("mise", []string{"ls", "--project", "--json"}, sdktest.Response{
				Stdout: `{"go":[{"version":"1.26.2","requested_version":"latest","source":{"path":` + jsonString(projectConfig) + `}}]}`,
			})
			resp, err := sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandUpgrade,
				main.MiseItem{ID: "Node.js", Tools: []main.MiseToolSpec{{Tool: "node", Version: "24"}}},
				localGo(),
			))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusUpgraded))
			Expect(resp.Results[1].Status).To(Equal(sdk.StatusUpgraded))
			Expect(recorder.Calls("mise")).To(ContainElements(
				sdktest.Call{Args: []string{"upgrade", "--global", "node@24"}},
				sdktest.Call{Args: []string{"upgrade", "--no-global", "go"}},
			))
		})

		It("skips a tool with no pin in the item's scope instead of upgrading it (#907)", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "mise")
			inProject(recorder)
			// node@20 is pinned only globally; a project item must not upgrade it.
			recorder.Script("mise", []string{"ls", "--project", "--json"}, sdktest.Response{Stdout: `{}`})
			local := false
			resp, err := sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandUpgrade,
				main.MiseItem{ID: "Node.js", Global: &local, Tools: []main.MiseToolSpec{{Tool: "node", Version: "20"}}},
			))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{{Item: "Node.js", Status: sdk.StatusSkipped}}))
			Expect(recorder.Calls("mise")).NotTo(ContainElement(HaveField("Args", ContainElement("upgrade"))))
		})

		It("lists and upgrades global items in the write_targets.tools file (#907)", func() {
			if runtime.GOOS == "windows" {
				Skip("uses a POSIX shell stand-in for mise")
			}
			binDir := GinkgoT().TempDir()
			logFile := filepath.Join(GinkgoT().TempDir(), "calls.log")
			script := fmt.Sprintf(`#!/bin/sh
printf '%%s|%%s\n' "${MISE_GLOBAL_CONFIG_FILE:-}" "$*" >> %q
case "$*" in *ls*) echo '{"node":[{"version":"24.5.0","requested_version":"24"}]}' ;; esac
`, logFile)
			Expect(os.WriteFile(filepath.Join(binDir, "mise"), []byte(script), 0o755)).To(Succeed())
			GinkgoT().Setenv("PATH", binDir)
			target := filepath.Join(GinkgoT().TempDir(), "work", "mise.toml")

			resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandUpgrade).
				Item(main.MiseItem{ID: "Node.js", Tools: []main.MiseToolSpec{{Tool: "node", Version: "24"}}}).
				Settings(main.MiseSettings{WriteTargets: &main.MiseWriteTargets{Tools: target}}).
				Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusUpgraded))
			calls, err := os.ReadFile(logFile)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(calls)).To(Equal(
				target + "|" + strings.Join(globalPinsArgs(), " ") + "\n" +
					target + "|upgrade --global node@24\n"))
		})
	})

	Describe("is-installed", func() {
		It("checks multiple global items in a single mise ls --global --installed --json call", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "mise")
			recorder.Script("mise", globalInstalledArgs(), sdktest.Response{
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
				{Args: globalInstalledArgs()},
			}))
		})

		It("reports an item not installed when its kept runtime is missing", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "mise")
			recorder.Script("mise", globalInstalledArgs(), sdktest.Response{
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

		It("checks each item against the config of its own scope (#907)", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "mise")
			projectConfig := filepath.Join(inProject(recorder), "mise.toml")
			// node is pinned only in the project, go only globally.
			recorder.Script("mise", globalInstalledArgs(), sdktest.Response{
				Stdout: `{"go":[{"version":"1.26.2","requested_version":"latest","installed":true}]}`,
			})
			recorder.Script("mise", []string{"ls", "--project", "--installed", "--json"}, sdktest.Response{
				Stdout: `{"node":[{"version":"24.5.0","requested_version":"24","installed":true,"source":{"path":` + jsonString(projectConfig) + `}}]}`,
			})
			local := false
			resp, err := sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandIsInstalled,
				main.MiseItem{ID: "Global node", Tools: []main.MiseToolSpec{{Tool: "node", Version: "24"}}},
				main.MiseItem{ID: "Project go", Global: &local, Tools: []main.MiseToolSpec{{Tool: "go", Version: "latest"}}},
				main.MiseItem{ID: "Project node", Global: &local, Tools: []main.MiseToolSpec{{Tool: "node", Version: "24"}}},
			))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{
				{Item: "Global node", Status: sdk.StatusNotInstalled},
				{Item: "Project go", Status: sdk.StatusNotInstalled},
				{Item: "Project node", Status: sdk.StatusInstalled},
			}))
			Expect(recorder.Calls("mise")).To(Equal(append([]sdktest.Call{{Args: globalInstalledArgs()}}, append(projectLookupCalls(),
				sdktest.Call{Args: []string{"ls", "--project", "--installed", "--json"}})...)))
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

func localGo() main.MiseItem {
	local := false
	return main.MiseItem{ID: "Go", Global: &local, Tools: []main.MiseToolSpec{{Tool: "go", Version: "latest"}}}
}

func globalPinsArgs() []string {
	return []string{"-C", main.OutsideProjectDir(), "ls", "--global", "--json"}
}

func projectLookupCalls() []sdktest.Call {
	return []sdktest.Call{
		{Args: []string{"-C", main.OutsideProjectDir(), "config", "ls", "--json"}},
		{Args: []string{"config", "ls", "--json"}},
	}
}

// inProject moves into a new project directory below a temporary home and
// scripts mise's config listing for it. It returns the project directory.
func inProject(recorder *sdktest.Recorder) string {
	home := GinkgoT().TempDir()
	project := filepath.Join(home, "proj")
	Expect(os.MkdirAll(project, 0o755)).To(Succeed())
	chdir(project)
	globalConfig := filepath.Join(home, ".config", "mise", "config.toml")
	recorder.Script("mise", projectLookupCalls()[0].Args, sdktest.Response{Stdout: configList(globalConfig)})
	recorder.Script("mise", projectLookupCalls()[1].Args, sdktest.Response{
		Stdout: configList(filepath.Join(project, "mise.toml"), globalConfig),
	})
	return project
}

func globalInstalledArgs() []string {
	return []string{"-C", main.OutsideProjectDir(), "ls", "--global", "--installed", "--json"}
}

func jsonString(s string) string {
	b, err := json.Marshal(s)
	Expect(err).NotTo(HaveOccurred())
	return string(b)
}

func configList(paths ...string) string {
	files := make([]map[string]string, 0, len(paths))
	for _, p := range paths {
		files = append(files, map[string]string{"path": p})
	}
	b, err := json.Marshal(files)
	Expect(err).NotTo(HaveOccurred())
	return string(b)
}

func chdir(dir string) {
	previous, err := os.Getwd()
	Expect(err).NotTo(HaveOccurred())
	Expect(os.Chdir(dir)).To(Succeed())
	DeferCleanup(func() { Expect(os.Chdir(previous)).To(Succeed()) })
}

var _ = DescribeTable("project root of a project config file (#907)",
	func(rel string) {
		project := filepath.Join(string(filepath.Separator), "work", "proj")
		Expect(main.ProjectRoot(filepath.Join(project, filepath.FromSlash(rel)))).To(Equal(project))
	},
	Entry("mise.toml", "mise.toml"),
	Entry(".mise.toml", ".mise.toml"),
	Entry("mise.local.toml", "mise.local.toml"),
	Entry(".tool-versions", ".tool-versions"),
	Entry("mise/config.toml", "mise/config.toml"),
	Entry(".mise/config.toml", ".mise/config.toml"),
	Entry(".config/mise.toml", ".config/mise.toml"),
	Entry(".config/mise/config.toml", ".config/mise/config.toml"),
	Entry(".config/mise/conf.d/tools.toml", ".config/mise/conf.d/tools.toml"),
	Entry("mise/conf.d/git/mise.toml", "mise/conf.d/git/mise.toml"),
)
