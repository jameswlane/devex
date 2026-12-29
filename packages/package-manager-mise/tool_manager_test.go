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
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
)

var _ = Describe("Tool Manager", func() {
	var plugin *main.MisePlugin

	BeforeEach(func() {
		plugin = main.NewMisePlugin()
		plugin.InitLogger(sdk.NewDefaultLogger(false))
		GinkgoT().Setenv("MISE_LOCAL", "0")
		GinkgoT().Setenv("MISE_GLOBAL_CONFIG_FILE", "")
		GinkgoT().Setenv("MISE_IGNORED_CONFIG_PATHS", "")
		GinkgoT().Setenv("MISE_CD", "")
	})

	DescribeTable("rejects names before listing", func(ctx SpecContext, dryRun bool) {
		recorder := sdktest.NewRecorder(GinkgoT(), "mise")
		req := sdktest.NewRequest(sdk.CommandList).Item(sdk.PackagesItem{ID: "tool"}).DryRun(dryRun).Build()
		_, err := sdktest.RunProvider(ctx, plugin, req)
		Expect(err).To(MatchError(ContainSubstring("list takes no arguments")))
		Expect(recorder.Calls("mise")).To(BeEmpty())

	}, Entry("execute", false), Entry("dry run", true))

	Describe("per-file pins (#1028)", func() {
		It("refuses to install into a custom global mise.toml in the project directory", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "mise")
			target := filepath.Join(inProject(recorder), "mise.toml")
			GinkgoT().Setenv("MISE_GLOBAL_CONFIG_FILE", target)
			recorder.Script("mise", globalPinsArgs(), sdktest.Response{Stdout: configList(target)})
			recorder.Script("mise", projectLookupCalls()[1].Args, sdktest.Response{Stdout: configList(target)})

			_, err := sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandInstall, localGo()))
			Expect(err).To(MatchError(ContainSubstring("global mise config")))
			Expect(recorder.Calls("mise")).NotTo(ContainElement(HaveField("Args", ContainElement("use"))))
		})

		It("finds an installed global pin hidden by MISE_NODE_VERSION", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "mise")
			GinkgoT().Setenv("MISE_NODE_VERSION", "20")
			recorder.Script("mise", globalPinsArgs(), sdktest.Response{Stdout: configWithTools("config.toml", "node")})
			recorder.Script("mise", globalInstalledArgs(), sdktest.Response{
				Stdout: `{"node":[{"version":"22.12.0","installed":true,"sources":[{"path":"config.toml","requested_version":"22"}]}]}`,
			})

			node := main.MiseItem{ID: "Node", Tools: []main.MiseToolSpec{{Tool: "nodejs", Version: "22"}}}
			resp, err := sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandIsInstalled, node,
				main.MiseItem{ID: "Other", Tools: []main.MiseToolSpec{{Tool: "node", Version: "24"}}}))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{
				{Item: "Node", Status: sdk.StatusInstalled},
				{Item: "Other", Status: sdk.StatusNotInstalled},
			}))
			resp, err = sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandEnsureInstalled, node))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusAlreadyInstalled))
			resp, err = sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandUpgrade, node))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusUpgraded))
		})

		It("removes each project pin hidden by a write target without changing the target", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "mise")
			project := inProject(recorder)
			target := filepath.Join(project, "mise.local.toml")
			base := filepath.Join(project, "mise.toml")
			fragment := filepath.Join(project, ".config", "mise", "conf.d", "tools.toml")
			recorder.Script("mise", projectLookupCalls()[1].Args, sdktest.Response{
				Stdout: fmt.Sprintf(`[{"path":%s,"tools":["go"]},{"path":%s,"tools":["go"]},{"path":%s,"tools":["go"]}]`,
					jsonString(target), jsonString(base), jsonString(fragment)),
			})

			resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandUninstall).
				Item(localGo()).Settings(main.MiseSettings{WriteTargets: &main.MiseWriteTargets{Tools: "./mise.local.toml"}}).Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusRemoved))
			Expect(recorder.Calls("mise")).To(Equal(append(projectLookupCalls(),
				sdktest.Call{Args: []string{"unuse", "--yes", "--path", base, "go"}},
				sdktest.Call{Args: []string{"unuse", "--yes", "--path", fragment, "go"}},
			)))
		})

		It("upgrades and removes the global .tool-versions pin by file", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "mise")
			target := filepath.Join(GinkgoT().TempDir(), ".tool-versions")
			GinkgoT().Setenv("MISE_GLOBAL_CONFIG_FILE", target)
			recorder.Script("mise", globalPinsArgs(), sdktest.Response{Stdout: configWithTools(target, "node")})
			node := main.MiseItem{ID: "Node", Tools: []main.MiseToolSpec{{Tool: "node"}}}

			resp, err := sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandUpgrade, node))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusUpgraded))
			_, err = sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandUninstall, node))
			Expect(err).NotTo(HaveOccurred())
			Expect(recorder.Calls("mise")).To(ContainElements(
				sdktest.Call{Args: []string{"upgrade", "--global", "node"}},
				sdktest.Call{Args: []string{"unuse", "--yes", "--path", target, "node"}},
			))
		})

		It("finds a project pin in .config/mise/mise.toml (#1088)", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "mise")
			project := inProject(recorder)
			config := filepath.Join(project, ".config", "mise", "mise.toml")
			recorder.Script("mise", projectLookupCalls()[1].Args, sdktest.Response{
				Stdout: configWithTools(config, "go"),
			})
			recorder.Script("mise", installedArgs(), sdktest.Response{
				Stdout: fmt.Sprintf(`{"go":[{"version":"1.26.2","installed":true,"sources":[{"path":%s,"requested_version":"latest"}]}]}`,
					jsonString(config)),
			})

			resp, err := sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandIsInstalled, localGo()))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{{Item: "Go", Status: sdk.StatusInstalled}}))
		})
	})

	Describe("scope isolation (#1028 round 2)", func() {
		It("checks global installs from outside an untrusted project", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "mise")
			recorder.Script("mise", installedArgs(), sdktest.Response{ExitCode: 1, Stderr: "untrusted project"})
			recorder.Script("mise", globalInstalledArgs(), sdktest.Response{
				Stdout: `{"node":[{"version":"22.12.0","installed":true,"sources":[{"path":"config.toml","requested_version":"22"}]}]}`,
			})
			recorder.Script("mise", globalPinsArgs(), sdktest.Response{Stdout: configWithTools("config.toml", "node")})
			node := main.MiseItem{ID: "Node", Tools: []main.MiseToolSpec{{Tool: "node", Version: "22"}}}

			resp, err := sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandEnsureInstalled, node))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusAlreadyInstalled))
			Expect(recorder.Calls("mise")).To(Equal([]sdktest.Call{
				{Args: []string{"--version"}},
				{Args: globalPinsArgs()},
				{Args: trackedConfigsArgs()},
				{Args: globalInstalledArgs()},
			}))
		})

		DescribeTable("chooses a writable project base beside a global override",
			func(rel string, hasBase bool) {
				recorder := sdktest.NewRecorder(GinkgoT(), "mise")
				project := inProject(recorder)
				base := filepath.Join(project, "mise.toml")
				other := filepath.Join(project, filepath.FromSlash(rel))
				files := configWithTools(other, "go")
				if hasBase {
					files = configList(base, other)
				}
				recorder.Script("mise", projectLookupCalls()[1].Args, sdktest.Response{Stdout: files})
				settings := main.MiseSettings{WriteTargets: &main.MiseWriteTargets{Tools: "./mise.local.toml"}}

				_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).
					Item(localGo()).Settings(settings).Build())
				Expect(err).NotTo(HaveOccurred())
				Expect(recorder.Calls("mise")).To(ContainElement(sdktest.Call{Args: []string{"use", "--path", base, "go@latest"}}))
			},
			Entry("ignores env files", ".env", true),
			Entry("ignores TOML env files named config.toml", "config.toml", true),
			Entry("skips idiomatic files", ".node-version", false),
			Entry("skips conf.d fragments", ".config/mise/conf.d/a.toml", false),
			Entry("skips folder fragments", "mise/conf.d/git/mise.toml", false),
		)

		It("finds the project pin from a subdirectory containing only an env file", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "mise")
			project := inProject(recorder)
			sub := filepath.Join(project, "sub")
			Expect(os.Mkdir(sub, 0o755)).To(Succeed())
			chdir(sub)
			base := filepath.Join(project, "mise.toml")
			recorder.Script("mise", projectLookupCalls()[1].Args, sdktest.Response{
				Stdout: fmt.Sprintf(`[{"path":%s,"tools":["go"]},{"path":%s,"tools":[]}]`,
					jsonString(base), jsonString(filepath.Join(sub, ".env"))),
			})

			resp, err := sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandUninstall, localGo()))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusRemoved))
			Expect(recorder.Calls("mise")).To(ContainElement(sdktest.Call{Args: []string{"unuse", "--yes", "--path", base, "go"}}))
		})

		It("reserves a missing global file through a symlinked parent", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "mise")
			project := GinkgoT().TempDir()
			alias := filepath.Join(GinkgoT().TempDir(), "link")
			testhost.Symlink(GinkgoT(), project, alias)
			chdir(project)
			GinkgoT().Setenv("MISE_GLOBAL_CONFIG_FILE", filepath.Join(alias, "mise.toml"))

			_, err := sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandInstall, localGo()))
			Expect(err).To(MatchError(ContainSubstring("global mise config")))
			Expect(recorder.Calls("mise")).NotTo(ContainElement(HaveField("Args", ContainElement("use"))))
		})

		DescribeTable("suggests an upgrade if mise rejects --all-sources", func(settings main.MiseSettings, stderr string) {
			recorder := sdktest.NewRecorder(GinkgoT(), "mise")
			recorder.Script("mise", installedArgs(), sdktest.Response{ExitCode: 2, Stderr: stderr})

			_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandIsInstalled).
				Item(localGo()).Settings(settings).Build())
			Expect(err).To(MatchError(And(ContainSubstring("2026.11.10"), ContainSubstring("mise self-update"))))
		},
			Entry("default environment", main.MiseSettings{}, "error: unexpected argument '--all-sources' found"),
			Entry("custom environment", main.MiseSettings{Settings: map[string]any{"jobs": 2}}, "error: unexpected argument '--all-sources' found"),
			Entry("colored error", main.MiseSettings{}, "error: unexpected argument '\x1b[33m--all-sources\x1b[0m' found"),
		)
	})

	Describe("mise whose ls --all-sources drops tools that share a version (#1077)", func() {
		// Two tools pinned at the same version, both listed.
		sharedVersionPins := func(recorder *sdktest.Recorder) {
			recorder.Script("mise", globalPinsArgs(), sdktest.Response{Stdout: configWithTools("config.toml", "npm:a", "npm:b")})
			recorder.Script("mise", globalInstalledArgs(), sdktest.Response{
				Stdout: `{"npm:a":[{"version":"1.0.0","installed":true,"sources":[{"path":"config.toml","requested_version":"1.0.0"}]}],` +
					`"npm:b":[{"version":"1.0.0","installed":true,"sources":[{"path":"config.toml","requested_version":"1.0.0"}]}]}`,
			})
		}
		items := []main.MiseItem{
			{ID: "A", Tools: []main.MiseToolSpec{{Backend: "npm", Tool: "a", Version: "1.0.0"}}},
			{ID: "B", Tools: []main.MiseToolSpec{{Backend: "npm", Tool: "b", Version: "1.0.0"}}},
		}

		DescribeTable("refuses installed checks with an upgrade hint", func(command string, version string) {
			recorder := sdktest.NewRecorder(GinkgoT(), "mise")
			recorder.Script("mise", []string{"--version"}, sdktest.Response{Stdout: version})

			_, err := sdktest.RunProvider(context.Background(), plugin, miseItemReq(command, items...))
			Expect(err).To(MatchError(And(ContainSubstring("2026.11.10"), ContainSubstring("mise self-update"))))
			Expect(recorder.Calls("mise")).To(Equal([]sdktest.Call{{Args: []string{"--version"}}}))
		},
			Entry("is-installed on the last buggy release", sdk.CommandIsInstalled, "2026.11.9 linux-x64 (2026-11-16)\n"),
			Entry("ensure-installed on the first buggy release", sdk.CommandEnsureInstalled, "2026.2.7 macos-arm64 (2026-02-20)\n"),
		)

		DescribeTable("reports both tools on a fixed or unreadable version", func(version string) {
			recorder := sdktest.NewRecorder(GinkgoT(), "mise")
			sharedVersionPins(recorder)
			recorder.Script("mise", []string{"--version"}, sdktest.Response{Stdout: version})

			resp, err := sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandIsInstalled, items...))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{
				{Item: "A", Status: sdk.StatusInstalled},
				{Item: "B", Status: sdk.StatusInstalled},
			}))
			Expect(recorder.Calls("mise")).To(ContainElement(sdktest.Call{Args: []string{"--version"}}))
		},
			Entry("first fixed release", "2026.11.10 linux-x64 (2026-11-18)\n"),
			Entry("newer release", "2026.12.3 linux-x64 (2026-12-04)\n"),
			Entry("unreadable output", "mise dev build\n"),
		)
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

		DescribeTable("uses a separate project file when the global target is a local override", func(existing bool) {
			recorder := sdktest.NewRecorder(GinkgoT(), "mise")
			inProject(recorder)
			// A new file goes in the working directory as the host reports it: macOS resolves
			// symlinks such as /var, and Windows keeps short names such as RUNNER~1.
			project, err := os.Getwd()
			Expect(err).NotTo(HaveOccurred())
			base := filepath.Join(project, "mise.toml")
			target := filepath.Join(project, "mise.local.toml")
			files := configList(target)
			if existing {
				files = configList(target, base)
			}
			recorder.Script("mise", projectLookupCalls()[1].Args, sdktest.Response{Stdout: files})

			_, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).
				Item(localGo()).Settings(main.MiseSettings{WriteTargets: &main.MiseWriteTargets{Tools: target}}).Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(recorder.Calls("mise")).To(ContainElement(sdktest.Call{Args: []string{"use", "--path", base, "go@latest"}}))
		},
			Entry("existing project config", true),
			Entry("new project config", false),
		)

		It("reserves the global file before its first write", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "mise")
			chdir(GinkgoT().TempDir())
			_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).
				Item(localGo()).Settings(main.MiseSettings{Settings: map[string]any{"global_config_file": "./mise.toml"}}).Build())
			Expect(err).To(MatchError(ContainSubstring("global mise config")))
			Expect(recorder.Calls("mise")).NotTo(ContainElement(HaveField("Args", ContainElement("use"))))
		})

		It("stops a project write when mise returns malformed config data", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "mise")
			recorder.Script("mise", projectLookupCalls()[1].Args, sdktest.Response{Stdout: `[{"tools":true}]`})
			_, err := sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandInstall, localGo()))
			Expect(err).To(MatchError(ContainSubstring("failed to parse mise config ls")))
			Expect(recorder.Calls("mise")).NotTo(ContainElement(HaveField("Args", ContainElement("use"))))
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
			testhost.SetHome(GinkgoT(), home)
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
			testhost.SetHome(GinkgoT(), home)
			chdir(home)

			_, err := sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandInstall, localGo()))
			Expect(err).To(MatchError(ContainSubstring("need a project directory")))
			Expect(recorder.Calls("mise")).NotTo(ContainElement(HaveField("Args", ContainElement("use"))))

			// Not even a global item earlier in the same request (#1134).
			target := filepath.Join(home, "targets", "tools.toml")
			_, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).
				Item(main.MiseItem{ID: "Node.js", Tools: []main.MiseToolSpec{{Tool: "node", Version: "24"}}}).
				Item(localGo()).
				Settings(main.MiseSettings{WriteTargets: &main.MiseWriteTargets{Tools: target}}).
				Build())
			Expect(err).To(MatchError(ContainSubstring("need a project directory")))
			Expect(recorder.Calls("mise")).NotTo(ContainElement(HaveField("Args", ContainElement("use"))))
			Expect(filepath.Dir(target)).NotTo(BeADirectory())
		})

		It("installs into the project MISE_CD names, not DevEx's own directory (#1131)", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "mise")
			inProject(recorder)
			other, err := filepath.EvalSymlinks(GinkgoT().TempDir())
			Expect(err).NotTo(HaveOccurred())
			GinkgoT().Setenv("MISE_CD", other)

			_, err = sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandInstall, localGo()))
			Expect(err).NotTo(HaveOccurred())
			Expect(recorder.Calls("mise")).To(ContainElement(sdktest.Call{Args: []string{"use", "--path", other, "go@latest"}}))
		})

		It("creates and names a relative write target in the directory MISE_CD names (#1131)", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "mise")
			project := inProject(recorder)
			other, err := filepath.EvalSymlinks(GinkgoT().TempDir())
			Expect(err).NotTo(HaveOccurred())
			GinkgoT().Setenv("MISE_CD", other)

			_, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).
				Item(main.MiseItem{ID: "Go", Tools: []main.MiseToolSpec{{Tool: "go"}}}).
				Settings(main.MiseSettings{WriteTargets: &main.MiseWriteTargets{Tools: "targets/tools.toml"}}).
				Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(recorder.Calls("mise")).To(ContainElement(sdktest.Call{
				Args: []string{"use", "--path", filepath.Join(other, "targets", "tools.toml"), "go"},
			}))
			Expect(filepath.Join(other, "targets")).To(BeADirectory())
			Expect(filepath.Join(project, "targets")).NotTo(BeADirectory())
		})
	})

	Describe("uninstall", func() {
		It("removes no global tool when mise can't read the project (#1134)", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "mise")
			inProject(recorder)
			recorder.Script("mise", projectLookupCalls()[1].Args, sdktest.Response{Stderr: "not trusted", ExitCode: 1})

			_, err := sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandUninstall,
				main.MiseItem{ID: "Node.js", Tools: []main.MiseToolSpec{{Tool: "node"}}}, localGo()))
			Expect(err).To(MatchError(ContainSubstring("failed to list mise config files")))
			Expect(recorder.Calls("mise")).NotTo(ContainElement(HaveField("Args", ContainElement("unuse"))))
		})

		DescribeTable("keeps a relative global config's pin out of a project uninstall under MISE_CD (#1131)", func(cd func(root string) string) {
			if runtime.GOOS == "windows" {
				Skip("uses a POSIX shell stand-in for mise")
			}
			root, err := filepath.EvalSymlinks(GinkgoT().TempDir())
			Expect(err).NotTo(HaveOccurred())
			Expect(os.MkdirAll(filepath.Join(root, "project", "sub"), 0o755)).To(Succeed())
			testhost.Symlink(GinkgoT(), filepath.Join(root, "project", "sub"), filepath.Join(root, "link"))
			chdir(root)
			GinkgoT().Setenv("MISE_CD", cd(root))
			GinkgoT().Setenv("MISE_GLOBAL_CONFIG_FILE", "../global.toml")
			// mise lists the global config under the name it was given.
			bin := GinkgoT().TempDir()
			logFile := filepath.Join(bin, "calls.log")
			script := fmt.Sprintf(`#!/bin/sh
echo "$MISE_GLOBAL_CONFIG_FILE|$*" >> %q
case "$MISE_GLOBAL_CONFIG_FILE|$*" in
"../global.toml|-C "*) echo '[]' ;;
*"config ls --json") echo "[{\"path\":\"$MISE_GLOBAL_CONFIG_FILE\",\"tools\":[\"go\"]}]" ;;
esac
`, logFile)
			Expect(os.WriteFile(filepath.Join(bin, "mise"), []byte(script), 0o755)).To(Succeed())
			GinkgoT().Setenv("PATH", bin)

			resp, err := sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandUninstall, localGo()))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusSkipped))
			calls, err := os.ReadFile(logFile)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(calls)).NotTo(ContainSubstring("unuse"))
			Expect(string(calls)).To(ContainSubstring(filepath.Join(root, "project", "global.toml") + "|config ls --json\n"))
		},
			Entry("relative", func(string) string { return "project/sub" }),
			Entry("absolute", func(root string) string { return filepath.Join(root, "project", "sub") }),
			Entry("through a symlink", func(root string) string { return filepath.Join(root, "link") }),
		)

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
				{Args: globalPinsArgs()},
				{Args: []string{"unuse", "--yes", "--global", "npm:@google/gemini-cli", "pipx:aider-chat"}},
			}))
		})
		It("removes a global: false item's pin from the project config that holds it (#907)", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "mise")
			projectConfig := filepath.Join(inProject(recorder), "mise.toml")
			recorder.Script("mise", projectLookupCalls()[1].Args, sdktest.Response{Stdout: configWithTools(projectConfig, "go")})

			resp, err := sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandUninstall, localGo()))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusRemoved))
			Expect(recorder.Calls("mise")).To(Equal(append(projectLookupCalls(),
				sdktest.Call{Args: []string{"unuse", "--yes", "--path", projectConfig, "go"}},
			)))
		})

		It("leaves the global pin alone when a global: false item has no project pin (#907)", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "mise")
			inProject(recorder)
			recorder.Script("mise", globalPinsArgs(), sdktest.Response{Stdout: configWithTools("config.toml", "go")})

			resp, err := sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandUninstall, localGo()))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{{Item: "Go", Status: sdk.StatusSkipped}}))
			Expect(recorder.Calls("mise")).To(Equal(projectLookupCalls()))
		})

		It("leaves a parent project's pin alone when the nearest project doesn't pin the tool (#907)", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "mise")
			project := inProject(recorder)
			parentConfig := filepath.Join(filepath.Dir(project), "mise.toml")
			recorder.Script("mise", projectLookupCalls()[1].Args, sdktest.Response{
				Stdout: fmt.Sprintf(`[{"path":%s,"tools":["go"]},{"path":%s,"tools":[]}]`,
					jsonString(parentConfig), jsonString(filepath.Join(project, "mise.toml"))),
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
			recorder.Script("mise", globalPinsArgs(), sdktest.Response{Stdout: configWithTools("config.toml", "go")})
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
			testhost.SetHome(GinkgoT(), GinkgoT().TempDir())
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
				Stdout: configWithTools("config.toml", "node", "npm:@google/gemini-cli"),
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
			recorder.Script("mise", globalPinsArgs(), sdktest.Response{Stdout: configWithTools("config.toml", "node")})
			recorder.Script("mise", projectLookupCalls()[1].Args, sdktest.Response{Stdout: configWithTools(projectConfig, "go")})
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
			recorder.Script("mise", globalPinsArgs(), sdktest.Response{Stdout: configWithTools("config.toml", "node")})
			// node@20 is pinned only globally; a project item must not upgrade it.
			local := false
			resp, err := sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandUpgrade,
				main.MiseItem{ID: "Node.js", Global: &local, Tools: []main.MiseToolSpec{{Tool: "node", Version: "20"}}},
			))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{{Item: "Node.js", Status: sdk.StatusSkipped}}))
			Expect(recorder.Calls("mise")).NotTo(ContainElement(HaveField("Args", ContainElement("upgrade"))))
		})

		It("tells both upgrade scopes which file holds global pins (#907)", func() {
			if runtime.GOOS == "windows" {
				Skip("uses a POSIX shell stand-in for mise")
			}
			binDir := GinkgoT().TempDir()
			logFile := filepath.Join(GinkgoT().TempDir(), "calls.log")
			project := GinkgoT().TempDir()
			chdir(project)
			target := filepath.Join(project, "mise.local.toml")
			base := filepath.Join(project, "mise.toml")
			script := fmt.Sprintf(`#!/bin/sh
printf '%%s|%%s\n' "${MISE_GLOBAL_CONFIG_FILE:-}" "$*" >> %q
case "$*" in
  "config ls --json") echo '%s' ;;
  *ls*) if [ -n "$MISE_GLOBAL_CONFIG_FILE" ]; then echo '%s'; fi ;;
esac
`, logFile, configs(pin{base, []string{"go"}}, pin{target, []string{"node"}}), configWithTools(target, "node"))
			Expect(os.WriteFile(filepath.Join(binDir, "mise"), []byte(script), 0o755)).To(Succeed())
			GinkgoT().Setenv("PATH", binDir)

			resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandUpgrade).
				Item(main.MiseItem{ID: "Node.js", Tools: []main.MiseToolSpec{{Tool: "node", Version: "24"}}}).
				Item(localGo()).
				Settings(main.MiseSettings{WriteTargets: &main.MiseWriteTargets{Tools: target}}).
				Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusUpgraded))
			calls, err := os.ReadFile(logFile)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(calls)).To(Equal(
				target + "|" + strings.Join(globalPinsArgs(), " ") + "\n" +
					"|" + strings.Join(globalPinsArgs(), " ") + "\n" +
					"|config ls --json\n" +
					"|" + strings.Join(globalPinsArgs(), " ") + "\n" +
					"|config ls --json\n" +
					target + "|" + strings.Join(globalPinsArgs(), " ") + "\n" +
					target + "|config ls --json\n" +
					target + "|upgrade --global node@24\n" +
					target + "|upgrade --no-global go\n"))
		})

		Describe("with the user's MISE_GLOBAL_CONFIG_FILE in the project (#1078)", func() {
			var (
				home, project, userGlobal, local string
				logFile                          string
			)

			// fakeMise installs a POSIX stand-in for mise. listings maps
			// "<MISE_GLOBAL_CONFIG_FILE>|<args>" to the JSON that call prints.
			fakeMise := func(listings map[string]string) {
				binDir := GinkgoT().TempDir()
				var arms strings.Builder
				for key, out := range listings {
					fmt.Fprintf(&arms, "  %q) echo '%s' ;;\n", key, out)
				}
				script := fmt.Sprintf("#!/bin/sh\nprintf '%%s|%%s\\n' \"${MISE_GLOBAL_CONFIG_FILE:-}\" \"$*\" >> %q\ncase \"${MISE_GLOBAL_CONFIG_FILE:-}|$*\" in\n%sesac\n", logFile, arms.String())
				Expect(os.WriteFile(filepath.Join(binDir, "mise"), []byte(script), 0o755)).To(Succeed())
				GinkgoT().Setenv("PATH", binDir)
			}
			upgrade := func(writeTarget string, globals ...main.MiseItem) (sdk.Response, error) {
				req := sdktest.NewRequest(sdk.CommandUpgrade)
				for _, item := range globals {
					req.Item(item)
				}
				return sdktest.RunProvider(context.Background(), plugin, req.
					Item(localGo()).
					Settings(main.MiseSettings{WriteTargets: &main.MiseWriteTargets{Tools: writeTarget}}).
					Build())
			}
			upgradeCalls := func() []string {
				calls, err := os.ReadFile(logFile)
				Expect(err).NotTo(HaveOccurred())
				var upgrades []string
				for line := range strings.Lines(string(calls)) {
					if strings.Contains(line, "|upgrade ") {
						upgrades = append(upgrades, strings.TrimSpace(line))
					}
				}
				return upgrades
			}
			rootLs := strings.Join(globalPinsArgs(), " ")

			BeforeEach(func() {
				if runtime.GOOS == "windows" {
					Skip("uses a POSIX shell stand-in for mise")
				}
				home = GinkgoT().TempDir()
				project = filepath.Join(home, "proj")
				Expect(os.MkdirAll(project, 0o755)).To(Succeed())
				chdir(project)
				logFile = filepath.Join(GinkgoT().TempDir(), "calls.log")
				userGlobal = filepath.Join(project, "mise.toml")
				local = filepath.Join(project, "mise.local.toml")
				GinkgoT().Setenv("MISE_GLOBAL_CONFIG_FILE", userGlobal)
			})

			It("keeps the user's global file masked when write_targets.tools is outside the project", func() {
				target := filepath.Join(home, ".config", "mise", "conf.d", "devex.toml")
				// mise reads the conf.d write target as global either way.
				fakeMise(map[string]string{
					userGlobal + "|" + rootLs:        configs(pin{userGlobal, []string{"go"}}, pin{path: target}),
					userGlobal + "|config ls --json": configs(pin{userGlobal, []string{"go"}}, pin{path: target}, pin{local, []string{"go"}}),
					target + "|" + rootLs:            configs(pin{path: target}),
					target + "|config ls --json":     configs(pin{path: target}, pin{userGlobal, []string{"go"}}, pin{local, []string{"go"}}),
				})

				resp, err := upgrade(target)
				Expect(err).NotTo(HaveOccurred())
				Expect(resp.Results[0].Status).To(Equal(sdk.StatusUpgraded))
				Expect(upgradeCalls()).To(Equal([]string{userGlobal + "|upgrade --no-global go"}))
			})

			It("refuses when the in-project write target pins the tool too", func() {
				target := filepath.Join(project, ".mise", "config.toml")
				fakeMise(map[string]string{
					userGlobal + "|" + rootLs:        configs(pin{userGlobal, []string{"go"}}),
					userGlobal + "|config ls --json": configs(pin{userGlobal, []string{"go"}}, pin{local, []string{"go"}}, pin{target, []string{"go"}}),
					target + "|" + rootLs:            configs(pin{target, []string{"go"}}),
					target + "|config ls --json":     configs(pin{target, []string{"go"}}, pin{userGlobal, []string{"go"}}, pin{local, []string{"go"}}),
				})

				_, err := upgrade(target)
				Expect(err).To(MatchError(And(ContainSubstring("would change global mise config"), ContainSubstring(userGlobal))))
				Expect(upgradeCalls()).To(BeEmpty())
			})

			It("refuses before upgrading a global item in the same request (#1134)", func() {
				target := filepath.Join(project, ".mise", "config.toml")
				fakeMise(map[string]string{
					userGlobal + "|" + rootLs:        configs(pin{userGlobal, []string{"go"}}),
					userGlobal + "|config ls --json": configs(pin{userGlobal, []string{"go"}}, pin{local, []string{"go"}}, pin{target, []string{"node", "go"}}),
					target + "|" + rootLs:            configs(pin{target, []string{"node", "go"}}),
					target + "|config ls --json":     configs(pin{target, []string{"node", "go"}}, pin{userGlobal, []string{"go"}}, pin{local, []string{"go"}}),
				})

				_, err := upgrade(target, main.MiseItem{ID: "Node.js", Tools: []main.MiseToolSpec{{Tool: "node", Version: "24"}}})
				Expect(err).To(MatchError(ContainSubstring("would change global mise config")))
				Expect(upgradeCalls()).To(BeEmpty())
			})

			It("probes a relative MISE_GLOBAL_CONFIG_FILE from the directory MISE_CD names (#1131)", func() {
				sub := filepath.Join(project, "sub")
				Expect(os.MkdirAll(sub, 0o755)).To(Succeed())
				chdir(sub)
				GinkgoT().Setenv("MISE_CD", "..")
				GinkgoT().Setenv("MISE_GLOBAL_CONFIG_FILE", "mise.toml")
				// MISE_CD resolves symlinks such as macOS's /var.
				realGlobal, err := filepath.EvalSymlinks(project)
				Expect(err).NotTo(HaveOccurred())
				realGlobal = filepath.Join(realGlobal, "mise.toml")
				target := filepath.Join(project, ".mise", "config.toml")
				projectFiles := configs(pin{userGlobal, []string{"go"}}, pin{local, []string{"go"}}, pin{target, []string{"node"}})
				fakeMise(map[string]string{
					"mise.toml|" + rootLs:        "[]",
					"mise.toml|config ls --json": projectFiles,
					// DevEx's own directory has no such file, so mise would read
					// the user's global file as project config.
					filepath.Join(sub, "mise.toml") + "|" + rootLs:        "[]",
					filepath.Join(sub, "mise.toml") + "|config ls --json": projectFiles,

					realGlobal + "|" + rootLs:        configs(pin{userGlobal, []string{"go"}}),
					realGlobal + "|config ls --json": projectFiles,
					target + "|" + rootLs:            configs(pin{target, []string{"node"}}),
					target + "|config ls --json":     configs(pin{target, []string{"node"}}, pin{userGlobal, []string{"go"}}, pin{local, []string{"go"}}),
				})

				resp, err := upgrade(target)
				Expect(err).NotTo(HaveOccurred())
				Expect(resp.Results[0].Status).To(Equal(sdk.StatusUpgraded))
				Expect(upgradeCalls()).To(Equal([]string{"mise.toml|upgrade --no-global go"}))
			})

			It("probes a relative MISE_GLOBAL_CONFIG_FILE from the project, not the root", func() {
				GinkgoT().Setenv("MISE_GLOBAL_CONFIG_FILE", "mise.toml")
				// The working directory has symlinks such as macOS's /var resolved.
				realGlobal, err := filepath.EvalSymlinks(project)
				Expect(err).NotTo(HaveOccurred())
				realGlobal = filepath.Join(realGlobal, "mise.toml")
				target := filepath.Join(project, ".mise", "config.toml")
				projectFiles := configs(pin{userGlobal, []string{"go"}}, pin{local, []string{"go"}}, pin{target, []string{"node"}})
				fakeMise(map[string]string{
					// From the root, a relative path names a file mise doesn't find.
					"mise.toml|" + rootLs:            "[]",
					"mise.toml|config ls --json":     projectFiles,
					realGlobal + "|" + rootLs:        configs(pin{userGlobal, []string{"go"}}),
					realGlobal + "|config ls --json": projectFiles,
					target + "|" + rootLs:            configs(pin{target, []string{"node"}}),
					target + "|config ls --json":     configs(pin{target, []string{"node"}}, pin{userGlobal, []string{"go"}}, pin{local, []string{"go"}}),
				})

				resp, err := upgrade(target)
				Expect(err).NotTo(HaveOccurred())
				Expect(resp.Results[0].Status).To(Equal(sdk.StatusUpgraded))
				Expect(upgradeCalls()).To(Equal([]string{"mise.toml|upgrade --no-global go"}))
			})

			It("keeps the user's global file masked when the in-project write target doesn't pin the tool", func() {
				target := filepath.Join(project, ".mise", "config.toml")
				fakeMise(map[string]string{
					userGlobal + "|" + rootLs:        configs(pin{userGlobal, []string{"go"}}),
					userGlobal + "|config ls --json": configs(pin{userGlobal, []string{"go"}}, pin{local, []string{"go"}}, pin{target, []string{"node"}}),
					target + "|" + rootLs:            configs(pin{target, []string{"node"}}),
					target + "|config ls --json":     configs(pin{target, []string{"node"}}, pin{userGlobal, []string{"go"}}, pin{local, []string{"go"}}),
				})

				resp, err := upgrade(target)
				Expect(err).NotTo(HaveOccurred())
				Expect(resp.Results[0].Status).To(Equal(sdk.StatusUpgraded))
				Expect(upgradeCalls()).To(Equal([]string{userGlobal + "|upgrade --no-global go"}))
			})
		})
	})

	Describe("is-installed", func() {
		DescribeTable("requires the installed version to come from the requested scope (#1028 R1)",
			func(global bool, pinned string) {
				recorder := sdktest.NewRecorder(GinkgoT(), "mise")
				project := inProject(recorder)
				projectFile := filepath.Join(project, "mise.toml")
				globalFile := filepath.Join(filepath.Dir(project), ".config", "mise", "config.toml")
				recorder.Script("mise", globalPinsArgs(), sdktest.Response{Stdout: configWithTools(globalFile, "node")})
				recorder.Script("mise", projectLookupCalls()[1].Args, sdktest.Response{Stdout: configWithTools(projectFile, "node")})
				selected, other := projectFile, globalFile
				lookup := installedArgs()
				use := []string{"use", "--path", project, "node@22"}
				if global {
					lookup = globalInstalledArgs()
					selected, other = globalFile, projectFile
					use = []string{"use", "--global", "node@22"}
				}
				recorder.Script("mise", lookup, sdktest.Response{
					Stdout: fmt.Sprintf(`{"node":[
						{"version":"%s.1.0","installed":true,"sources":[{"path":%s,"requested_version":"%s"}]},
						{"version":"22.12.0","installed":true,"sources":[{"path":%s,"requested_version":"22"}]}
					]}`, pinned, jsonString(selected), pinned, jsonString(other)),
				})
				item := main.MiseItem{ID: "Node", Global: &global, Tools: []main.MiseToolSpec{{Tool: "node", Version: "22"}}}

				resp, err := sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandIsInstalled, item))
				Expect(err).NotTo(HaveOccurred())
				Expect(resp.Results[0].Status).To(Equal(sdk.StatusNotInstalled))
				resp, err = sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandEnsureInstalled, item))
				Expect(err).NotTo(HaveOccurred())
				Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
				Expect(recorder.Calls("mise")).To(ContainElement(sdktest.Call{Args: use}))
			},
			Entry("global node 20 with node 22 in a project", true, "20"),
			Entry("project node 18 with node 22 globally", false, "18"),
		)

		It("matches aliases only against the in-scope request for a shared version", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "mise")
			recorder.Script("mise", globalPinsArgs(), sdktest.Response{Stdout: configWithTools("config.toml", "node")})
			recorder.Script("mise", globalInstalledArgs(), sdktest.Response{Stdout: `{"node":[
				{"version":"22.12.0","installed":true,"sources":[
					{"path":"other.toml","requested_version":"stable"},
					{"path":"config.toml","requested_version":"lts-jod"}
				]},
				{"version":"24.0.0","installed":false,"sources":[{"path":"config.toml","requested_version":"24"}]}
			]}`})

			resp, err := sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandIsInstalled,
				main.MiseItem{ID: "Alias", Tools: []main.MiseToolSpec{{Tool: "node", Version: "lts-jod"}}},
				main.MiseItem{ID: "Other", Tools: []main.MiseToolSpec{{Tool: "node", Version: "stable"}}},
				main.MiseItem{ID: "Prefix", Tools: []main.MiseToolSpec{{Tool: "node", Version: "v22"}}},
				main.MiseItem{ID: "Missing", Tools: []main.MiseToolSpec{{Tool: "node", Version: "24"}}},
			))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{
				{Item: "Alias", Status: sdk.StatusInstalled},
				{Item: "Other", Status: sdk.StatusNotInstalled},
				{Item: "Prefix", Status: sdk.StatusInstalled},
				{Item: "Missing", Status: sdk.StatusNotInstalled},
			}))
		})

		It("checks multiple global items with one installed and one config listing", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "mise")
			recorder.Script("mise", globalPinsArgs(), sdktest.Response{Stdout: configWithTools("config.toml", "node", "go", "npm:@google/gemini-cli")})
			recorder.Script("mise", globalInstalledArgs(), sdktest.Response{
				Stdout: `{
					"node":[{"version":"24.5.0","installed":true,"sources":[{"path":"config.toml","requested_version":"24"}]}],
					"go":[{"version":"1.26.2","installed":true,"sources":[{"path":"config.toml","requested_version":"latest"}]}],
					"npm:@google/gemini-cli":[{"version":"0.2.0","installed":true,"sources":[{"path":"config.toml","requested_version":"latest"}]}]
				}`,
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
				{Args: []string{"--version"}},
				{Args: globalPinsArgs()},
				{Args: trackedConfigsArgs()},
				{Args: globalInstalledArgs()},
			}))
		})

		It("reports an item not installed when its kept runtime is missing", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "mise")
			recorder.Script("mise", globalPinsArgs(), sdktest.Response{Stdout: configWithTools("config.toml", "node", "npm:@google/gemini-cli")})
			recorder.Script("mise", globalInstalledArgs(), sdktest.Response{
				Stdout: `{"npm:@google/gemini-cli":[{"version":"0.2.0","installed":true,"sources":[{"path":"config.toml","requested_version":"latest"}]}]}`,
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
			recorder.Script("mise", globalPinsArgs(), sdktest.Response{Stdout: configWithTools("config.toml", "go")})
			recorder.Script("mise", projectLookupCalls()[1].Args, sdktest.Response{Stdout: configWithTools(projectConfig, "node")})
			recorder.Script("mise", installedArgs(), sdktest.Response{
				Stdout: fmt.Sprintf(`{
					"go":[{"version":"1.26.2","installed":true,"sources":[{"path":"config.toml","requested_version":"latest"}]}],
					"node":[{"version":"24.5.0","installed":true,"sources":[{"path":%s,"requested_version":"24"}]}]
				}`, jsonString(projectConfig)),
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
			Expect(recorder.Calls("mise")).To(Equal(append(
				append([]sdktest.Call{
					{Args: []string{"--version"}},
					{Args: globalPinsArgs()},
					{Args: trackedConfigsArgs()},
					{Args: globalInstalledArgs()},
				}, projectLookupCalls()...),
				sdktest.Call{Args: installedArgs()},
			)))
		})

		It("reports not_installed without error when mise is absent", func() {
			GinkgoT().Setenv("PATH", GinkgoT().TempDir())
			testhost.SetHome(GinkgoT(), GinkgoT().TempDir())

			req := miseItemReq(sdk.CommandIsInstalled,
				main.MiseItem{ID: "Node.js", Tools: []main.MiseToolSpec{{Tool: "node", Version: "lts"}}},
			)
			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{
				{Item: "Node.js", Status: sdk.StatusNotInstalled},
			}))
		})

		Describe("hides unrelated tracked configs (#1079)", func() {
			var (
				logFile  string
				nodeItem main.MiseItem
			)

			// installFakeMise writes a POSIX stand-in for mise that logs
			// "<MISE_IGNORED_CONFIG_PATHS or <unset>>|<args>" for each call.
			installFakeMise := func(body string) {
				binDir := GinkgoT().TempDir()
				script := fmt.Sprintf("#!/bin/sh\nprintf '%%s|%%s\\n' \"${MISE_IGNORED_CONFIG_PATHS-<unset>}\" \"$*\" >> %q\n%s\n", logFile, body)
				Expect(os.WriteFile(filepath.Join(binDir, "mise"), []byte(script), 0o755)).To(Succeed())
				GinkgoT().Setenv("PATH", binDir)
			}

			lsIgnoredValues := func(lsArgs string) []string {
				data, err := os.ReadFile(logFile)
				Expect(err).NotTo(HaveOccurred())
				var vals []string
				for line := range strings.Lines(string(data)) {
					envVal, args, ok := strings.Cut(strings.TrimRight(line, "\r\n"), "|")
					if ok && args == lsArgs {
						vals = append(vals, envVal)
					}
				}
				return vals
			}

			BeforeEach(func() {
				if runtime.GOOS == "windows" {
					Skip("uses a POSIX shell stand-in for mise")
				}
				// Ensure MISE_IGNORED_CONFIG_PATHS is genuinely unset (not empty) so
				// we can distinguish unset from an empty override.
				Expect(os.Unsetenv("MISE_IGNORED_CONFIG_PATHS")).To(Succeed())
				logFile = filepath.Join(GinkgoT().TempDir(), "calls.log")
				nodeItem = main.MiseItem{ID: "Node", Tools: []main.MiseToolSpec{{Tool: "node", Version: "22"}}}
			})

			It("ignores an unrelated tracked file on a global check while keeping loaded and symlinked files", func() {
				dir := GinkgoT().TempDir()
				realGlobal := filepath.Join(dir, "dotfiles", "config.toml")
				Expect(os.MkdirAll(filepath.Dir(realGlobal), 0o755)).To(Succeed())
				Expect(os.WriteFile(realGlobal, []byte(""), 0o644)).To(Succeed())
				linkGlobal := filepath.Join(dir, "home", ".config", "mise", "config.toml")
				Expect(os.MkdirAll(filepath.Dir(linkGlobal), 0o755)).To(Succeed())
				testhost.Symlink(GinkgoT(), realGlobal, linkGlobal)
				unrelated := filepath.Join(dir, "other", "mise.toml")

				globalLs := strings.Join(globalInstalledArgs(), " ")
				installFakeMise(fmt.Sprintf(`case "$*" in
  "--version") echo "2026.12.3 linux-x64 (2026-12-04)" ;;
  %q) echo '%s' ;;
  %q) printf '%%s\n%%s\n' %q %q ;;
  %q) echo '{"node":[{"version":"22.12.0","installed":true,"sources":[{"path":%s,"requested_version":"22"}]}]}' ;;
esac`,
					strings.Join(globalPinsArgs(), " "), configWithTools(linkGlobal, "node"),
					strings.Join(trackedConfigsArgs(), " "), realGlobal, unrelated,
					globalLs, jsonString(linkGlobal)))

				resp, err := sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandIsInstalled, nodeItem))
				Expect(err).NotTo(HaveOccurred())
				Expect(resp.Results).To(Equal([]sdk.Result{{Item: "Node", Status: sdk.StatusInstalled}}))
				Expect(lsIgnoredValues(globalLs)).To(Equal([]string{unrelated}))
			})

			It("keeps parent and global files on a project check while ignoring unrelated tracked files", func() {
				home := GinkgoT().TempDir()
				globalFile := filepath.Join(home, ".config", "mise", "config.toml")
				parentDir := filepath.Join(home, "workspace")
				parentFile := filepath.Join(parentDir, "mise.toml")
				projectDir := filepath.Join(parentDir, "proj")
				projectFile := filepath.Join(projectDir, "mise.toml")
				unrelated := filepath.Join(home, "other", "mise.toml")
				Expect(os.MkdirAll(projectDir, 0o755)).To(Succeed())
				chdir(projectDir)

				projectLs := strings.Join(installedArgs(), " ")
				installFakeMise(fmt.Sprintf(`case "$*" in
  "--version") echo "2026.12.3 linux-x64 (2026-12-04)" ;;
  %q) echo '%s' ;;
  "config ls --json") echo '%s' ;;
  %q) printf '%%s\n%%s\n%%s\n%%s\n' %q %q %q %q ;;
  %q) echo '{"go":[{"version":"1.26.2","installed":true,"sources":[{"path":%s,"requested_version":"latest"}]}]}' ;;
esac`,
					strings.Join(globalPinsArgs(), " "), configList(globalFile),
					configs(pin{projectFile, []string{"go"}}, pin{parentFile, nil}, pin{globalFile, nil}),
					strings.Join(trackedConfigsArgs(), " "), globalFile, parentFile, projectFile, unrelated,
					projectLs, jsonString(projectFile)))

				resp, err := sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandIsInstalled, localGo()))
				Expect(err).NotTo(HaveOccurred())
				Expect(resp.Results).To(Equal([]sdk.Result{{Item: "Go", Status: sdk.StatusInstalled}}))
				Expect(lsIgnoredValues(projectLs)).To(Equal([]string{unrelated}))
			})

			It("keeps an existing MISE_IGNORED_CONFIG_PATHS from the environment without rewriting it", func() {
				dir := GinkgoT().TempDir()
				globalFile := filepath.Join(dir, "config.toml")
				unrelated := filepath.Join(dir, "other", "mise.toml")
				GinkgoT().Setenv("MISE_IGNORED_CONFIG_PATHS", "/user/[glob]/*")

				globalLs := strings.Join(globalInstalledArgs(), " ")
				installFakeMise(fmt.Sprintf(`case "$*" in
  "--version") echo "2026.12.3 linux-x64 (2026-12-04)" ;;
  %q) echo '%s' ;;
  %q) printf '%%s\n%%s\n' %q %q ;;
  %q) echo '{"node":[{"version":"22.12.0","installed":true,"sources":[{"path":%s,"requested_version":"22"}]}]}' ;;
esac`,
					strings.Join(globalPinsArgs(), " "), configWithTools(globalFile, "node"),
					strings.Join(trackedConfigsArgs(), " "), globalFile, unrelated,
					globalLs, jsonString(globalFile)))

				resp, err := sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandIsInstalled, nodeItem))
				Expect(err).NotTo(HaveOccurred())
				Expect(resp.Results).To(Equal([]sdk.Result{{Item: "Node", Status: sdk.StatusInstalled}}))
				Expect(lsIgnoredValues(globalLs)).To(Equal([]string{"/user/[glob]/*" + string(os.PathListSeparator) + unrelated}))
			})

			It("keeps an existing ignored_config_paths from settings over the process environment", func() {
				dir := GinkgoT().TempDir()
				globalFile := filepath.Join(dir, "config.toml")
				unrelated := filepath.Join(dir, "other", "mise.toml")
				GinkgoT().Setenv("MISE_IGNORED_CONFIG_PATHS", "/from/env")

				globalLs := strings.Join(globalInstalledArgs(), " ")
				installFakeMise(fmt.Sprintf(`case "$*" in
  "--version") echo "2026.12.3 linux-x64 (2026-12-04)" ;;
  %q) echo '%s' ;;
  %q) printf '%%s\n%%s\n' %q %q ;;
  %q) echo '{"node":[{"version":"22.12.0","installed":true,"sources":[{"path":%s,"requested_version":"22"}]}]}' ;;
esac`,
					strings.Join(globalPinsArgs(), " "), configWithTools(globalFile, "node"),
					strings.Join(trackedConfigsArgs(), " "), globalFile, unrelated,
					globalLs, jsonString(globalFile)))

				resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandIsInstalled).
					Item(nodeItem).
					Settings(main.MiseSettings{Settings: map[string]any{"ignored_config_paths": "/from/[settings]/*"}}).
					Build())
				Expect(err).NotTo(HaveOccurred())
				Expect(resp.Results).To(Equal([]sdk.Result{{Item: "Node", Status: sdk.StatusInstalled}}))
				Expect(lsIgnoredValues(globalLs)).To(Equal([]string{"/from/[settings]/*" + string(os.PathListSeparator) + unrelated}))
			})

			It("escapes glob metacharacters in unrelated paths and skips paths with the list separator", func() {
				dir := GinkgoT().TempDir()
				globalFile := filepath.Join(dir, "config.toml")
				globPath := filepath.Join(dir, "app", "[slug]", "{a,b}", "v*", "x?y", "mise.toml")
				escapedPath := filepath.Join(dir, "app", "[[]slug[]]", "[{]a,b[}]", "v[*]", "x[?]y", "mise.toml")
				sepPath := filepath.Join(dir, "a"+string(os.PathListSeparator)+"b", "mise.toml")

				globalLs := strings.Join(globalInstalledArgs(), " ")
				installFakeMise(fmt.Sprintf(`case "$*" in
  "--version") echo "2026.12.3 linux-x64 (2026-12-04)" ;;
  %q) echo '%s' ;;
  %q) printf '%%s\n%%s\n%%s\n' %q %q %q ;;
  %q) echo '{"node":[{"version":"22.12.0","installed":true,"sources":[{"path":%s,"requested_version":"22"}]}]}' ;;
esac`,
					strings.Join(globalPinsArgs(), " "), configWithTools(globalFile, "node"),
					strings.Join(trackedConfigsArgs(), " "), globalFile, globPath, sepPath,
					globalLs, jsonString(globalFile)))

				resp, err := sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandIsInstalled, nodeItem))
				Expect(err).NotTo(HaveOccurred())
				Expect(resp.Results).To(Equal([]sdk.Result{{Item: "Node", Status: sdk.StatusInstalled}}))
				Expect(lsIgnoredValues(globalLs)).To(Equal([]string{escapedPath}))
			})

			DescribeTable("keeps a miserc ignore list by not narrowing", func(rel, configDirSetting string) {
				home := GinkgoT().TempDir()
				project := filepath.Join(home, "ws", "app")
				Expect(os.MkdirAll(project, 0o755)).To(Succeed())
				chdir(project)
				GinkgoT().Setenv("MISE_CONFIG_DIR", filepath.Join(home, "mise-config"))
				miserc := filepath.Join(home, filepath.FromSlash(rel))
				Expect(os.MkdirAll(filepath.Dir(miserc), 0o755)).To(Succeed())
				Expect(os.WriteFile(miserc, []byte("ignored_config_paths = [\"../legacy\"]\n"), 0o600)).To(Succeed())
				globalFile := filepath.Join(home, "config.toml")

				globalLs := strings.Join(globalInstalledArgs(), " ")
				installFakeMise(fmt.Sprintf(`case "$*" in
  %q) echo '%s' ;;
  %q) echo %q ;;
  %q) echo '{"node":[{"version":"22.12.0","installed":true,"sources":[{"path":%s,"requested_version":"22"}]}]}' ;;
esac`,
					strings.Join(globalPinsArgs(), " "), configWithTools(globalFile, "node"),
					strings.Join(trackedConfigsArgs(), " "), filepath.Join(home, "other", "mise.toml"),
					globalLs, jsonString(globalFile)))

				settings := main.MiseSettings{}
				if configDirSetting != "" {
					settings.Settings = map[string]any{"config_dir": filepath.Join(home, configDirSetting)}
				}
				resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandIsInstalled).
					Item(nodeItem).Settings(settings).Build())
				Expect(err).NotTo(HaveOccurred())
				Expect(resp.Results).To(Equal([]sdk.Result{{Item: "Node", Status: sdk.StatusInstalled}}))
				Expect(lsIgnoredValues(globalLs)).To(Equal([]string{"<unset>"}))
			},
				Entry("in the project", "ws/app/.miserc.toml", ""),
				Entry("in a parent directory", "ws/.config/miserc.toml", ""),
				Entry("in mise's config directory", "mise-config/miserc.toml", ""),
				Entry("in a config directory from plugin settings", "set-config/miserc.toml", "set-config"),
			)

			It("retries without narrowing when the narrowed ls call fails", func() {
				dir := GinkgoT().TempDir()
				globalFile := filepath.Join(dir, "config.toml")
				unrelated := filepath.Join(dir, "other", "mise.toml")

				globalLs := strings.Join(globalInstalledArgs(), " ")
				installFakeMise(fmt.Sprintf(`case "$*" in
  "--version") echo "2026.12.3 linux-x64 (2026-12-04)" ;;
  %q) echo '%s' ;;
  %q) printf '%%s\n%%s\n' %q %q ;;
  %q)
    if [ -n "${MISE_IGNORED_CONFIG_PATHS:-}" ]; then
      echo "narrowed failed" >&2
      exit 1
    fi
    echo '{"node":[{"version":"22.12.0","installed":true,"sources":[{"path":%s,"requested_version":"22"}]}]}'
    ;;
esac`,
					strings.Join(globalPinsArgs(), " "), configWithTools(globalFile, "node"),
					strings.Join(trackedConfigsArgs(), " "), globalFile, unrelated,
					globalLs, jsonString(globalFile)))

				resp, err := sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandIsInstalled, nodeItem))
				Expect(err).NotTo(HaveOccurred())
				Expect(resp.Results).To(Equal([]sdk.Result{{Item: "Node", Status: sdk.StatusInstalled}}))
				Expect(lsIgnoredValues(globalLs)).To(Equal([]string{unrelated, "<unset>"}))
			})

			It("leaves the ls call un-narrowed when listing tracked configs fails", func() {
				dir := GinkgoT().TempDir()
				globalFile := filepath.Join(dir, "config.toml")

				globalLs := strings.Join(globalInstalledArgs(), " ")
				installFakeMise(fmt.Sprintf(`case "$*" in
  "--version") echo "2026.12.3 linux-x64 (2026-12-04)" ;;
  %q) echo '%s' ;;
  %q) echo "tracked failed" >&2; exit 1 ;;
  %q) echo '{"node":[{"version":"22.12.0","installed":true,"sources":[{"path":%s,"requested_version":"22"}]}]}' ;;
esac`,
					strings.Join(globalPinsArgs(), " "), configWithTools(globalFile, "node"),
					strings.Join(trackedConfigsArgs(), " "),
					globalLs, jsonString(globalFile)))

				resp, err := sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandIsInstalled, nodeItem))
				Expect(err).NotTo(HaveOccurred())
				Expect(resp.Results).To(Equal([]sdk.Result{{Item: "Node", Status: sdk.StatusInstalled}}))
				Expect(lsIgnoredValues(globalLs)).To(Equal([]string{"<unset>"}))
			})
		})
	})

	Describe("search and list", func() {
		It("rejects empty search term", func() {
			_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("search").Build())
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("no search term specified"))
		})

		It("returns one result per item for search with multiple operands without changing native argv", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "mise")
			req := sdktest.NewRequest("search").
				Items(main.MiseItem{ID: "node"}, main.MiseItem{ID: "python"}).
				Build()
			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{
				{Item: "node", Status: sdk.StatusInstalled},
				{Item: "python", Status: sdk.StatusInstalled},
			}))
			Expect(recorder.Calls("mise")).To(Equal([]sdktest.Call{
				{Args: []string{"plugins", "ls-remote", "node python"}},
			}))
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
	return []string{"-C", main.OutsideProjectDir(), "config", "ls", "--json"}
}

func trackedConfigsArgs() []string {
	return []string{"-C", main.OutsideProjectDir(), "config", "ls", "--tracked-configs"}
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
	return append([]string{"-C", main.OutsideProjectDir()}, installedArgs()...)
}

func installedArgs() []string {
	return []string{"ls", "--installed", "--all-sources", "--json"}
}

func configWithTools(path string, tools ...string) string {
	b, err := json.Marshal([]map[string]any{{"path": path, "tools": tools}})
	Expect(err).NotTo(HaveOccurred())
	return string(b)
}

func jsonString(s string) string {
	b, err := json.Marshal(s)
	Expect(err).NotTo(HaveOccurred())
	return string(b)
}

type pin struct {
	path  string
	tools []string
}

// configs renders a mise config ls --json listing of several files.
func configs(files ...pin) string {
	list := make([]map[string]any, 0, len(files))
	for _, f := range files {
		list = append(list, map[string]any{"path": f.path, "tools": f.tools})
	}
	b, err := json.Marshal(list)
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
	Entry(".config/mise/mise.toml", ".config/mise/mise.toml"),
	Entry(".config/mise/mise.local.toml", ".config/mise/mise.local.toml"),
	Entry(".config/mise/conf.d/tools.toml", ".config/mise/conf.d/tools.toml"),
	Entry("mise/conf.d/git/mise.toml", "mise/conf.d/git/mise.toml"),
)

var _ = It("keeps a project directory named mise as its own root (#1088)", func() {
	project := filepath.Join(string(filepath.Separator), "work", "mise")
	Expect(main.ProjectRoot(filepath.Join(project, "mise.toml"))).To(Equal(project))
})
