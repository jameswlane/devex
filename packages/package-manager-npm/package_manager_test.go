package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
)

var _ = Describe("package-manager-npm", func() {
	var (
		recorder *sdktest.Recorder
		plugin   *NPMPlugin
	)

	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), "npm", "mise")
		GinkgoT().Setenv("MISE_SHIMS_DIR", "")
		GinkgoT().Setenv("MISE_DATA_DIR", "")
		plugin = NewNPMPlugin()
	})

	DescribeTable("rejects names before listing", func(ctx SpecContext, dryRun bool) {
		req := sdktest.NewRequest(sdk.CommandList).Item(sdk.PackagesItem{ID: "tool"}).DryRun(dryRun).Build()
		_, err := sdktest.RunProvider(ctx, plugin, req)
		Expect(err).To(MatchError(ContainSubstring("list takes no arguments")))
		Expect(recorder.Calls("npm")).To(BeEmpty())
		Expect(recorder.Calls("mise")).To(BeEmpty())
	}, Entry("execute", false), Entry("dry run", true))

	Describe("manifest and schema", func() {
		It("declares npm for the js-packages role requiring Node.js", func() {
			info := plugin.Info()
			Expect(info.APIVersion).To(Equal(sdk.APIVersion))
			Expect(info.Name).To(Equal("package-manager-npm"))
			Expect(info.Provides).To(Equal([]string{"npm"}))
			Expect(info.Roles).To(Equal([]string{"js-packages"}))
			Expect(info.Requires).To(Equal([]string{"Node.js"}))
			Expect(info.Schemas).To(ConsistOf("item", "settings"))
			Expect(info.Capabilities).To(ContainElement(sdk.CapabilityBatchInstall))
			Expect(info.SupportsDescribe).To(BeTrue())
		})

		It("emits strict item and settings schemas with x-devex-source on registry", func() {
			doc := plugin.Schema()
			props := doc["properties"].(map[string]any)

			itemSchema := props["item"].(map[string]any)
			Expect(itemSchema["additionalProperties"]).To(BeFalse())
			Expect(itemSchema["required"]).To(ContainElement("package"))
			itemProps := itemSchema["properties"].(map[string]any)
			Expect(itemProps).To(HaveKey("package"))
			Expect(itemProps).To(HaveKey("version"))

			settingsSchema := props["settings"].(map[string]any)
			Expect(settingsSchema["additionalProperties"]).To(BeFalse())
			settingsProps := settingsSchema["properties"].(map[string]any)
			registryProp := settingsProps["registry"].(map[string]any)
			Expect(registryProp[sdk.AnnotationSource]).To(Equal("url"))
			Expect(settingsProps).To(HaveKey("global_dir"))

			// Also verify the schema command emits the same structure over the wire.
			resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandSchema).Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(1))
			var wireDoc map[string]any
			Expect(json.Unmarshal(resp.Results[0].Data, &wireDoc)).To(Succeed())
			wireProps := wireDoc["properties"].(map[string]any)
			wireSettings := wireProps["settings"].(map[string]any)["properties"].(map[string]any)
			wireRegistry := wireSettings["registry"].(map[string]any)
			Expect(wireRegistry[sdk.AnnotationSource]).To(Equal("url"))
		})
	})

	Describe("install", func() {
		It("runs npm install -g with default latest version without sudo", func() {
			req := sdktest.NewRequest(sdk.CommandInstall).
				Item(NPMItem{ItemBase: sdk.ItemBase{ID: "TypeScript"}, Package: "typescript"}).
				Build()

			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(1))
			Expect(resp.Results[0].Item).To(Equal("TypeScript"))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
			Expect(recorder.Calls("npm")).To(Equal([]sdktest.Call{
				{Args: []string{"prefix", "-g"}},
				{Args: []string{"config", "get", "-g", "allow-scripts"}},
				{Args: []string{"install", "-g", "--allow-scripts=typescript", "typescript@latest"}},
			}))
			Expect(recorder.Calls("mise")).To(BeEmpty())
			Expect(recorder.Calls("sudo")).To(BeEmpty())
		})

		It("allows install scripts for the package and the dependencies it lists", func() {
			req := sdktest.NewRequest(sdk.CommandInstall).
				Item(NPMItem{
					ItemBase:     sdk.ItemBase{ID: "MiniMax Code"},
					Package:      "@minimax-ai/code",
					AllowScripts: []string{"better-sqlite3", "@minimax-ai/code"},
				}).
				Build()

			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
			Expect(recorder.Calls("npm")).To(Equal([]sdktest.Call{
				{Args: []string{"prefix", "-g"}},
				{Args: []string{"config", "get", "-g", "allow-scripts"}},
				{Args: []string{"install", "-g", "--allow-scripts=@minimax-ai/code", "--allow-scripts=better-sqlite3", "@minimax-ai/code@latest"}},
			}))
		})

		It("keeps the allow-scripts entries the user configured for npm", func() {
			recorder.Script("npm", []string{"config", "get", "-g", "allow-scripts"}, sdktest.Response{Stdout: "esbuild@0.25.0 || 0.25.1, better-sqlite3\n"})
			req := sdktest.NewRequest(sdk.CommandInstall).
				Item(NPMItem{Package: "@minimax-ai/code", AllowScripts: []string{"better-sqlite3"}}).
				Build()

			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(recorder.Calls("npm")).To(ContainElement(sdktest.Call{
				Args: []string{"install", "-g", "--allow-scripts=esbuild@0.25.0 || 0.25.1", "--allow-scripts=better-sqlite3", "--allow-scripts=@minimax-ai/code", "@minimax-ai/code@latest"},
			}))
		})

		It("rejects an invalid allow_scripts package name before running npm", func() {
			req := sdktest.NewRequest(sdk.CommandInstall).
				Item(NPMItem{Package: "typescript", AllowScripts: []string{"--dangerously-allow-all-scripts"}}).
				Build()

			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("allow_scripts"))
			Expect(recorder.Calls("npm")).To(BeEmpty())
		})

		It("honors pinned version, registry, and global_dir", func() {
			globalDir := filepath.Join(GinkgoT().TempDir(), "npm-global")
			req := sdktest.NewRequest(sdk.CommandInstall).
				Item(NPMItem{ItemBase: sdk.ItemBase{ID: "Gemini CLI"}, Package: "@google/gemini-cli", Version: "0.2.1"}).
				Settings(NPMSettings{
					Registry:  "https://registry.example.test",
					GlobalDir: globalDir,
				}).
				Build()

			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(1))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
			Expect(recorder.Calls("npm")).To(Equal([]sdktest.Call{
				{Args: []string{"config", "get", "-g", "allow-scripts"}},
				{Args: []string{"install", "-g", "--registry", "https://registry.example.test", "--prefix", globalDir, "--allow-scripts=@google/gemini-cli", "@google/gemini-cli@0.2.1"}},
			}))
			Expect(recorder.Calls("sudo")).To(BeEmpty())
		})

		It("fails with an actionable error when the global prefix is not writable", func() {
			if runtime.GOOS == "windows" || os.Geteuid() == 0 {
				Skip("chmod 0555 writability test requires a non-root POSIX user")
			}
			roPrefix := GinkgoT().TempDir()
			libDir := filepath.Join(roPrefix, "lib", "node_modules")
			Expect(os.MkdirAll(libDir, 0o755)).To(Succeed())
			Expect(os.Chmod(libDir, 0o555)).To(Succeed())
			DeferCleanup(func() { _ = os.Chmod(libDir, 0o755) })

			recorder.Script("npm", []string{"prefix", "-g"}, sdktest.Response{Stdout: roPrefix + "\n"})

			req := sdktest.NewRequest(sdk.CommandInstall).
				Item(NPMItem{ItemBase: sdk.ItemBase{ID: "TypeScript"}, Package: "typescript"}).
				Build()

			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("global_dir"))
			Expect(err.Error()).To(ContainSubstring("mise"))
			// Must abort before calling npm install -g and never escalate to sudo.
			Expect(recorder.Calls("npm")).To(Equal([]sdktest.Call{
				{Args: []string{"prefix", "-g"}},
			}))
			Expect(recorder.Calls("sudo")).To(BeEmpty())
		})

		It("wraps EACCES errors with an actionable message without escalating", func() {
			GinkgoT().Setenv("MISE_SHIMS_DIR", os.Getenv("PATH"))
			recorder.Script("npm", []string{"install", "-g", "--allow-scripts=typescript", "typescript@latest"}, sdktest.Response{
				ExitCode: 243,
				Stderr:   "npm error code EACCES\nnpm error permission denied, mkdir '/usr/lib/node_modules/typescript'\n",
			})

			req := sdktest.NewRequest(sdk.CommandInstall).
				Item(NPMItem{ItemBase: sdk.ItemBase{ID: "TypeScript"}, Package: "typescript"}).
				Build()

			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("global_dir"))
			Expect(err.Error()).To(ContainSubstring("mise"))
			Expect(recorder.Calls("mise")).To(BeEmpty())
			Expect(recorder.Calls("sudo")).To(BeEmpty())
		})
	})

	Describe("uninstall", func() {
		It("runs npm uninstall -g with exact package names and optional global_dir", func() {
			globalDir := filepath.Join(GinkgoT().TempDir(), "npm-global")
			req := sdktest.NewRequest(sdk.CommandUninstall).
				Item(NPMItem{ItemBase: sdk.ItemBase{ID: "TypeScript"}, Package: "typescript"}).
				Item(NPMItem{ItemBase: sdk.ItemBase{ID: "Gemini CLI"}, Package: "@google/gemini-cli"}).
				Settings(NPMSettings{GlobalDir: globalDir}).
				Build()

			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(2))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusRemoved))
			Expect(resp.Results[1].Status).To(Equal(sdk.StatusRemoved))
			Expect(recorder.Calls("npm")).To(Equal([]sdktest.Call{
				{Args: []string{"uninstall", "-g", "--prefix", globalDir, "typescript", "@google/gemini-cli"}},
			}))
			Expect(recorder.Calls("sudo")).To(BeEmpty())
		})
	})

	Describe("upgrade", func() {
		It("upgrades named items to latest or their pinned version", func() {
			req := sdktest.NewRequest(sdk.CommandUpgrade).
				Item(NPMItem{ItemBase: sdk.ItemBase{ID: "TypeScript"}, Package: "typescript"}).
				Item(NPMItem{ItemBase: sdk.ItemBase{ID: "Biome"}, Package: "@biomejs/biome", Version: "1.9.4"}).
				Settings(NPMSettings{Registry: "https://registry.example.test"}).
				Build()

			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(2))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusUpgraded))
			Expect(resp.Results[1].Status).To(Equal(sdk.StatusUpgraded))
			Expect(recorder.Calls("npm")).To(Equal([]sdktest.Call{
				{Args: []string{"prefix", "-g"}},
				{Args: []string{"config", "get", "-g", "allow-scripts"}},
				{Args: []string{"install", "-g", "--registry", "https://registry.example.test", "--allow-scripts=typescript", "--allow-scripts=@biomejs/biome", "typescript@latest", "@biomejs/biome@1.9.4"}},
			}))
		})

		It("runs npm update -g when upgrading all global packages", func() {
			req := sdktest.NewRequest(sdk.CommandUpgrade).
				Settings(NPMSettings{Registry: "https://registry.example.test"}).
				Build()

			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(1))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusUpgraded))
			Expect(recorder.Calls("npm")).To(Equal([]sdktest.Call{
				{Args: []string{"prefix", "-g"}},
				{Args: []string{"update", "-g", "--registry", "https://registry.example.test"}},
			}))
		})
	})

	Describe("version checks", func() {
		ls := []string{"ls", "-g", "--json", "--depth=0"}
		const registry = "https://registry.example.test"
		installed := func(v string) {
			recorder.Script("npm", ls, sdktest.Response{Stdout: `{"dependencies":{"typescript":{"version":"` + v + `"}}}`})
		}
		DescribeTable("checks ranges locally", func(want, got string, status sdk.ResultStatus) {
			installed(got)
			req := sdktest.NewRequest(sdk.CommandIsInstalled).Item(NPMItem{Package: "typescript", Version: want}).Build()
			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(status))
			Expect(recorder.Calls("npm")).To(Equal([]sdktest.Call{{Args: ls}}))
		},
			Entry("accepts a v-prefixed exact version", "v5.4.2", "5.4.2", sdk.StatusInstalled),
			Entry("ignores build metadata in an exact version", "1.2.3+build.1", "1.2.3", sdk.StatusInstalled),
			Entry("ignores installed build metadata", "1.2.3", "1.2.3+local", sdk.StatusInstalled),
			Entry("rejects an invalid installed version", "1.2.3", "1.2", sdk.StatusNotInstalled),
			Entry("checks a v-prefixed major", "^v5", "5.4.2", sdk.StatusInstalled),
			Entry("checks a v-prefixed minor", "~v5.1", "5.2.0", sdk.StatusNotInstalled),
			Entry("checks a v-prefixed prerelease", "^v5.1.0-beta.1", "5.1.0-beta.2", sdk.StatusInstalled),
			Entry("accepts a caret wildcard", "^x", "5.4.2", sdk.StatusInstalled),
			Entry("accepts an uppercase wildcard", "^X", "5.4.2", sdk.StatusInstalled),
			Entry("accepts a multi-part wildcard", "~x.x.x", "5.4.2", sdk.StatusInstalled),
			Entry("excludes prereleases from wildcards", "^x", "5.4.2-rc.1", sdk.StatusNotInstalled),
			Entry("rejects the previous major", "^5", "4.9.5", sdk.StatusNotInstalled),
			Entry("accepts a later minor", "^5", "5.4.2", sdk.StatusInstalled),
			Entry("accepts a patch", "~5.1", "5.1.9", sdk.StatusInstalled),
			Entry("rejects the next minor", "~5.1", "5.2.0", sdk.StatusNotInstalled),
			Entry("checks a major", "5", "6.0.0", sdk.StatusNotInstalled),
			Entry("checks a wildcard", "5.x", "4.9.5", sdk.StatusNotInstalled),
			Entry("accepts a wildcard match", "5.x", "5.4.2", sdk.StatusInstalled),
			Entry("checks a partial minor", "5.1", "5.2.0", sdk.StatusNotInstalled),
			Entry("excludes prereleases", "^5", "5.4.2-beta.1", sdk.StatusNotInstalled),
			Entry("accepts a later prerelease of the named patch", "^5.1.0-beta.1", "5.1.0-beta.2", sdk.StatusInstalled),
			Entry("excludes prereleases of other patches", "^5.1.0-beta.1", "5.1.1-beta.2", sdk.StatusNotInstalled),
			Entry("bounds a zero tilde", "~0.0.0", "0.1.0", sdk.StatusNotInstalled),
			Entry("accepts any installed version when omitted", "", "5.1.1-beta.2", sdk.StatusInstalled),
		)
		DescribeTable("looks up tags that resemble ranges", func(tag string) {
			installed("5.4.2")
			view := []string{"view", "-g", "typescript@" + tag, "version"}
			recorder.Script("npm", view, sdktest.Response{Stdout: "5.4.2"})
			req := sdktest.NewRequest(sdk.CommandIsInstalled).Item(NPMItem{Package: "typescript", Version: tag}).Build()
			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
			Expect(recorder.Calls("npm")).To(Equal([]sdktest.Call{{Args: ls}, {Args: view}}))
		},
			Entry(nil, "v1-lts"),
			Entry(nil, "v2-beta"),
			Entry(nil, "5-beta"),
			Entry(nil, "5.1-beta"),
			Entry(nil, "x-foo"),
			Entry(nil, "1.x.2"),
			Entry(nil, "01.2.3"),
			Entry(nil, "1.2.3-01"),
			Entry(nil, "5.1+build"),
		)
		It("preserves cancellation when resolving a tag", func() {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			_, err := plugin.resolveTag(ctx, NPMSettings{}, nil, "typescript@beta")
			Expect(err).To(Equal(context.Canceled))
		})
		It("installs the requested range over an older major", func() {
			installed("4.9.5")
			req := sdktest.NewRequest(sdk.CommandEnsureInstalled).Item(NPMItem{Package: "typescript", Version: "^5"}).Build()
			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
			Expect(recorder.Calls("npm")).To(ContainElement(sdktest.Call{Args: []string{"install", "-g", "--allow-scripts=typescript", "typescript@^5"}}))
		})
		It("resolves each distinct package tag once per request through the configured registry", func() {
			installed("5.4.2")
			latest := []string{"view", "-g", "typescript@latest", "version", "--registry", registry}
			next := []string{"view", "-g", "typescript@next", "version", "--registry", registry}
			recorder.Script("npm", latest, sdktest.Response{Stdout: "5.4.2\n"})
			recorder.Script("npm", next, sdktest.Response{Stdout: "6.0.0-beta.1\n"})
			req := sdktest.NewRequest(sdk.CommandIsInstalled).Settings(NPMSettings{Registry: registry}).
				Item(NPMItem{ItemBase: sdk.ItemBase{ID: "first"}, Package: "typescript", Version: "latest"}).
				Item(NPMItem{ItemBase: sdk.ItemBase{ID: "second"}, Package: "typescript", Version: "next"}).
				Item(NPMItem{ItemBase: sdk.ItemBase{ID: "third"}, Package: "typescript", Version: "latest"}).Build()
			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{
				{Item: "first", Status: sdk.StatusInstalled, Version: "5.4.2"},
				{Item: "second", Status: sdk.StatusNotInstalled},
				{Item: "third", Status: sdk.StatusInstalled, Version: "5.4.2"},
			}))
			Expect(recorder.Calls("npm")).To(Equal([]sdktest.Call{{Args: ls}, {Args: latest}, {Args: next}}))
		})
		DescribeTable("fails when a tag cannot be resolved", func(command string, response sdktest.Response, detail string) {
			installed("5.4.2")
			recorder.Script("npm", []string{"view", "-g", "typescript@beta", "version"}, response)
			req := sdktest.NewRequest(command).Item(NPMItem{Package: "typescript", Version: "beta"}).Build()
			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).To(MatchError(And(ContainSubstring("typescript@beta"), HaveSuffix(detail))))
			Expect(recorder.Calls("npm")).To(HaveLen(2))
		},
			Entry("offline check", sdk.CommandIsInstalled, sdktest.Response{Stdout: "ignored", Stderr: "  offline\n", ExitCode: 1}, "offline"),
			Entry("offline ensure", sdk.CommandEnsureInstalled, sdktest.Response{Stderr: "  ", Stdout: "  not found\n", ExitCode: 1}, "not found"),
			Entry("invalid view response", sdk.CommandEnsureInstalled, sdktest.Response{Stdout: "unknown"}, "unknown"),
		)
	})

	Describe("is-installed and JSON parsing", func() {
		It("parses npm ls -g --json --depth=0 for scoped and unscoped packages", func() {
			recorder.Script("npm", []string{"ls", "-g", "--json", "--depth=0"}, sdktest.Response{
				Stdout: `{"dependencies":{"typescript":{"version":"5.8.3"},"@google/gemini-cli":{"version":"0.2.1"}}}`,
			})

			req := sdktest.NewRequest(sdk.CommandIsInstalled).
				Item(NPMItem{ItemBase: sdk.ItemBase{ID: "TypeScript"}, Package: "typescript"}).
				Item(NPMItem{ItemBase: sdk.ItemBase{ID: "Gemini CLI"}, Package: "@google/gemini-cli", Version: "0.2.1"}).
				Item(NPMItem{ItemBase: sdk.ItemBase{ID: "Pinned Mismatch"}, Package: "typescript", Version: "4.9.5"}).
				Item(NPMItem{ItemBase: sdk.ItemBase{ID: "Range"}, Package: "typescript", Version: "^5"}).
				Item(NPMItem{ItemBase: sdk.ItemBase{ID: "Missing"}, Package: "eslint"}).
				Build()

			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{
				{Item: "TypeScript", Status: sdk.StatusInstalled, Version: "5.8.3"},
				{Item: "Gemini CLI", Status: sdk.StatusInstalled, Version: "0.2.1"},
				{Item: "Pinned Mismatch", Status: sdk.StatusNotInstalled},
				{Item: "Range", Status: sdk.StatusInstalled, Version: "5.8.3"},
				{Item: "Missing", Status: sdk.StatusNotInstalled},
			}))
			Expect(recorder.Calls("npm")).To(Equal([]sdktest.Call{
				{Args: []string{"ls", "-g", "--json", "--depth=0"}},
			}))
		})

		It("lists globally installed packages via npm ls -g --json --depth=0", func() {
			recorder.Script("npm", []string{"ls", "-g", "--json", "--depth=0"}, sdktest.Response{
				Stdout: `{"dependencies":{"typescript":{"version":"5.8.3"}}}`,
			})

			resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandList).Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{{Item: "npm", Status: sdk.StatusInstalled}}))
			Expect(recorder.Calls("npm")).To(Equal([]sdktest.Call{
				{Args: []string{"ls", "-g", "--json", "--depth=0"}},
			}))
		})

		It("treats an ENOENT global prefix as no packages installed", func() {
			globalDir := filepath.Join(GinkgoT().TempDir(), "fresh-prefix")
			recorder.Script("npm", []string{"ls", "-g", "--prefix", globalDir, "--json", "--depth=0"}, sdktest.Response{
				ExitCode: 254,
				Stdout:   `{"error":{"code":"ENOENT","summary":"no such file or directory"}}`,
			})

			req := sdktest.NewRequest(sdk.CommandIsInstalled).
				Item(NPMItem{ItemBase: sdk.ItemBase{ID: "TypeScript"}, Package: "typescript"}).
				Settings(NPMSettings{GlobalDir: globalDir}).
				Build()

			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{
				{Item: "TypeScript", Status: sdk.StatusNotInstalled},
			}))
			Expect(recorder.Calls("npm")).To(Equal([]sdktest.Call{
				{Args: []string{"ls", "-g", "--prefix", globalDir, "--json", "--depth=0"}},
			}))
		})
	})

	Describe("ensure-installed", func() {
		It("installs only packages not already reported by npm ls -g --json --depth=0", func() {
			recorder.Script("npm", []string{"ls", "-g", "--json", "--depth=0"}, sdktest.Response{
				Stdout: `{"dependencies":{"typescript":{"version":"5.8.3"}}}`,
			})

			req := sdktest.NewRequest(sdk.CommandEnsureInstalled).
				Item(NPMItem{ItemBase: sdk.ItemBase{ID: "TypeScript"}, Package: "typescript"}).
				Item(NPMItem{ItemBase: sdk.ItemBase{ID: "Gemini CLI"}, Package: "@google/gemini-cli"}).
				Build()

			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(2))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusAlreadyInstalled))
			Expect(resp.Results[0].Version).To(Equal("5.8.3"))
			Expect(resp.Results[1].Status).To(Equal(sdk.StatusInstalled))
			Expect(recorder.Calls("npm")).To(Equal([]sdktest.Call{
				{Args: []string{"ls", "-g", "--json", "--depth=0"}},
				{Args: []string{"prefix", "-g"}},
				{Args: []string{"config", "get", "-g", "allow-scripts"}},
				{Args: []string{"install", "-g", "--allow-scripts=@google/gemini-cli", "@google/gemini-cli@latest"}},
			}))
		})

		It("reports npm already installed when invoked with no items", func() {
			resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandEnsureInstalled).Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{{Item: "npm", Status: sdk.StatusAlreadyInstalled}}))
		})
	})

	Describe("engines.node check", func() {
		const spec = "@openchamber/web@latest"
		ls := []string{"ls", "-g", "--json", "--depth=0"}
		view := []string{"view", "-g", spec, "engines.node", "--json"}
		install := []string{"install", "-g", "--allow-scripts=@openchamber/web", spec}
		item := NPMItem{ItemBase: sdk.ItemBase{ID: "OpenChamber"}, Package: "@openchamber/web"}

		BeforeEach(func() {
			recorder = sdktest.NewRecorder(GinkgoT(), "npm", "node")
		})
		nodeIs := func(version string) {
			recorder.Script("node", []string{"--version"}, sdktest.Response{Stdout: version + "\n"})
		}

		DescribeTable("fails before installing when the node on PATH is too old", func(command string) {
			nodeIs("v22.11.0")
			recorder.Script("npm", view, sdktest.Response{Stdout: `">=24.14.0"`})
			_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(command).Item(item).Build())
			Expect(err).To(MatchError(And(
				ContainSubstring(spec+" needs Node.js >=24.14.0"),
				ContainSubstring("is v22.11.0"),
				ContainSubstring("mise"),
			)))
			Expect(recorder.Calls("npm")).To(ContainElement(sdktest.Call{Args: view}))
			Expect(recorder.Calls("npm")).NotTo(ContainElement(sdktest.Call{Args: install}))
		},
			Entry("ensure-installed", sdk.CommandEnsureInstalled),
			Entry("install", sdk.CommandInstall),
			Entry("upgrade", sdk.CommandUpgrade),
		)

		DescribeTable("installs when node satisfies the range or the package names none", func(node, engines string) {
			nodeIs(node)
			recorder.Script("npm", view, sdktest.Response{Stdout: engines})
			resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandEnsureInstalled).Item(item).Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
			Expect(recorder.Calls("npm")).To(Equal([]sdktest.Call{
				{Args: ls}, {Args: view}, {Args: []string{"prefix", "-g"}},
				{Args: []string{"config", "get", "-g", "allow-scripts"}}, {Args: install},
			}))
		},
			Entry("newer node", "v24.15.0", `">=24.14.0"`),
			Entry("alternatives", "v22.12.0", `"^20.19.0 || >=22.12.0"`),
			Entry("no engines.node", "v18.0.0", ""),
			Entry("unreadable range", "v18.0.0", `"not a range"`),
			Entry("several versions listed", "v18.0.0", `[">=20", ">=24.14.0"]`),
			Entry("caret wildcard", "v22.12.0", `"^*"`),
			Entry("x-range", "v18.0.0", `"24.x"`),
			Entry("hyphen range", "v18.0.0", `"20 - 24"`),
		)

		It("leaves a range to npm, which picks a version whose engines match", func() {
			nodeIs("v22.11.0")
			for _, version := range []string{"^1", "1.02", "1.x", "1.2.xbeta", "x", "v1-lts"} {
				req := sdktest.NewRequest(sdk.CommandInstall).Item(NPMItem{Package: "@openchamber/web", Version: version}).Build()
				_, err := sdktest.RunProvider(context.Background(), plugin, req)
				Expect(err).NotTo(HaveOccurred())
			}
			for _, call := range recorder.Calls("npm") {
				Expect(call.Args).NotTo(ContainElement("engines.node"))
			}
		})

		It("leaves a prerelease node to npm", func() {
			nodeIs("v24.0.0-rc.1")
			recorder.Script("npm", view, sdktest.Response{Stdout: `">=24"`})
			_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).Item(item).Build())
			Expect(err).NotTo(HaveOccurred())
		})

		It("asks the configured registry and leaves registry errors to npm install", func() {
			nodeIs("v22.11.0")
			const registry = "https://registry.example.test"
			regView := append(append([]string{}, view...), "--registry", registry)
			recorder.Script("npm", regView, sdktest.Response{Stderr: "offline", ExitCode: 1})
			req := sdktest.NewRequest(sdk.CommandInstall).Settings(NPMSettings{Registry: registry}).Item(item).Build()
			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(recorder.Calls("npm")).To(ContainElement(sdktest.Call{Args: regView}))
		})

		It("skips the check when node prints no version it can read", func() {
			nodeIs("garbage")
			_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).Item(item).Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(recorder.Calls("npm")).NotTo(ContainElement(sdktest.Call{Args: view}))
			Expect(recorder.Calls("npm")).To(ContainElement(sdktest.Call{Args: install}))
		})

		It("skips the check without a node on PATH", func() {
			recorder = sdktest.NewRecorder(GinkgoT(), "npm")
			_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).Item(item).Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(recorder.Calls("npm")).NotTo(ContainElement(sdktest.Call{Args: view}))
		})
	})

	Describe("dry-run and describe", func() {
		It("does not execute npm on dry-run", func() {
			for _, command := range []string{sdk.CommandInstall, sdk.CommandEnsureInstalled, sdk.CommandUninstall, sdk.CommandUpgrade} {
				req := sdktest.NewRequest(command).
					Item(NPMItem{ItemBase: sdk.ItemBase{ID: "TypeScript"}, Package: "typescript"}).
					DryRun(true).
					Build()

				resp, err := sdktest.RunProvider(context.Background(), plugin, req)
				Expect(err).NotTo(HaveOccurred(), command)
				Expect(resp.Results).To(HaveLen(1))
				Expect(resp.Results[0].Status).To(Equal(sdk.StatusPlanned))
			}
			Expect(recorder.Calls("npm")).To(BeEmpty())
			Expect(recorder.Calls("sudo")).To(BeEmpty())
		})

		It("reports a missing package as missing on dry-run", func(ctx SpecContext) {
			req := sdktest.NewRequest(sdk.CommandIsInstalled).
				Item(NPMItem{ItemBase: sdk.ItemBase{ID: "TypeScript"}, Package: "typescript"}).
				DryRun(true).
				Build()

			resp, err := sdktest.RunProvider(ctx, plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveExactElements(HaveField("Status", sdk.StatusNotInstalled)))
		})

		It("describes planned actions without executing npm", func() {
			req := sdktest.NewRequest(sdk.CommandInstall).
				Item(NPMItem{ItemBase: sdk.ItemBase{ID: "TypeScript"}, Package: "typescript"}).
				Build()

			desc, err := sdktest.DescribeProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(desc.Plugin).To(Equal("package-manager-npm"))
			Expect(desc.Actions).To(HaveLen(1))
			Expect(desc.Actions[0].Target).To(Equal("typescript@latest"))
			Expect(desc.Actions[0].Scope).To(Equal(sdk.ScopeUser))
			Expect(recorder.Calls("npm")).To(BeEmpty())
		})
	})

	Describe("validation", func() {
		It("rejects invalid package names, registry URLs, and path traversal without calling npm", func() {
			badItems := []NPMItem{
				{Package: "-rf"},
				{Package: "../escape"},
				{Package: "ts;rm -rf /"},
				{Package: "typescript", Version: "1.0;evil"},
			}
			for _, item := range badItems {
				req := sdktest.NewRequest(sdk.CommandInstall).Item(item).Build()
				_, err := sdktest.RunProvider(context.Background(), plugin, req)
				Expect(err).To(HaveOccurred())
			}

			badSettings := []NPMSettings{
				{Registry: "ftp://registry.example.test"},
				{Registry: "--inject"},
				{GlobalDir: "/tmp/../etc"},
			}
			for _, s := range badSettings {
				req := sdktest.NewRequest(sdk.CommandInstall).
					Item(NPMItem{Package: "typescript"}).
					Settings(s).
					Build()
				_, err := sdktest.RunProvider(context.Background(), plugin, req)
				Expect(err).To(HaveOccurred())
			}

			Expect(recorder.Calls("npm")).To(BeEmpty())
		})
	})

	Describe("refreshing mise shims", func() {
		BeforeEach(func() {
			// Treat the recorder's isolated bin directory as mise's shims.
			GinkgoT().Setenv("MISE_SHIMS_DIR", os.Getenv("PATH"))
		})

		DescribeTable("reshims once after a real global change", func(command string, all bool) {
			request := sdktest.NewRequest(command)
			if !all {
				request.Item(NPMItem{Package: "typescript"})
			}
			_, err := sdktest.RunProvider(context.Background(), plugin, request.DryRun(true).Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(recorder.Calls("mise")).To(BeEmpty())

			req := request.DryRun(false).Build()
			if command == sdk.CommandEnsureInstalled {
				list := []string{"ls", "-g", "--json", "--depth=0"}
				recorder.Script("npm", list, sdktest.Response{Stdout: `{"dependencies":{"typescript":{"version":"5.8.3"}}}`})
				resp, err := sdktest.RunProvider(context.Background(), plugin, req)
				Expect(err).NotTo(HaveOccurred())
				Expect(resp.Results[0].Status).To(Equal(sdk.StatusAlreadyInstalled))
				Expect(recorder.Calls("mise")).To(BeEmpty())
				recorder.Script("npm", list, sdktest.Response{Stdout: "{}"})
			}

			_, err = sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(recorder.Calls("mise")).To(Equal([]sdktest.Call{{Args: []string{"reshim"}}}))
		},
			Entry("install", sdk.CommandInstall, false),
			Entry("ensure-installed with a missing package", sdk.CommandEnsureInstalled, false),
			Entry("uninstall", sdk.CommandUninstall, false),
			Entry("upgrade named packages", sdk.CommandUpgrade, false),
			Entry("upgrade all packages", sdk.CommandUpgrade, true),
		)

		DescribeTable("warns without failing the install", func(missing bool) {
			if missing {
				Expect(os.Remove(executablePath(os.Getenv("MISE_SHIMS_DIR"), "mise"))).To(Succeed())
			} else {
				recorder.Script("mise", []string{"reshim"}, sdktest.Response{ExitCode: 1})
			}

			stderr, err := os.CreateTemp(GinkgoT().TempDir(), "stderr")
			Expect(err).NotTo(HaveOccurred())
			original := os.Stderr
			os.Stderr = stderr
			defer func() { os.Stderr = original }()
			DeferCleanup(stderr.Close)

			req := sdktest.NewRequest(sdk.CommandInstall).Item(NPMItem{Package: "typescript"}).Build()
			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
			warning, err := os.ReadFile(stderr.Name())
			Expect(err).NotTo(HaveOccurred())
			Expect(string(warning)).To(ContainSubstring(`run "mise reshim"`))
		},
			Entry("when mise is missing", true),
			Entry("when reshim fails", false),
		)
	})

	Describe("mise shim lookup", func() {
		env := func(vars map[string]string) func(string) string {
			return func(key string) string { return vars[key] }
		}

		It("follows mise's order on Windows: MISE_DATA_DIR, XDG_DATA_HOME, then LOCALAPPDATA", func() {
			dirs := miseShimDirs("windows", env(map[string]string{
				"MISE_DATA_DIR": "D", "XDG_DATA_HOME": "X", "LOCALAPPDATA": "L",
			}), "H")
			Expect(dirs).To(Equal([]string{
				filepath.Join("D", "shims"),
				filepath.Join("X", "mise", "shims"),
				filepath.Join("L", "mise", "shims"),
			}))
		})

		It("looks for mise in ~/.local/bin, then winget's Links and package dirs on Windows", func() {
			local := GinkgoT().TempDir()
			pkgBin := filepath.Join(local, "Microsoft", "WinGet", "Packages", "jdx.mise_Microsoft.Winget.Source_8wekyb3d8bbwe", "mise", "bin")
			Expect(os.MkdirAll(pkgBin, 0o755)).To(Succeed())
			Expect(miseBinDirs("windows", env(map[string]string{"LOCALAPPDATA": local}), "H")).To(Equal([]string{
				filepath.Join("H", ".local", "bin"),
				filepath.Join(local, "Microsoft", "WinGet", "Links"),
				pkgBin,
			}))
			Expect(miseBinDirs("linux", env(map[string]string{"LOCALAPPDATA": local}), "H")).To(Equal([]string{
				filepath.Join("H", ".local", "bin"),
			}))
		})

		It("checks MISE_SHIMS_DIR before the data dirs", func() {
			Expect(miseShimDirs("linux", env(map[string]string{"MISE_SHIMS_DIR": "S", "MISE_DATA_DIR": "D"}), "H")).To(Equal([]string{
				"S",
				filepath.Join("D", "shims"),
				filepath.Join("H", ".local", "share", "mise", "shims"),
			}))
		})

		It("falls back to the profile's AppData on Windows without LOCALAPPDATA", func() {
			Expect(miseShimDirs("windows", env(nil), "H")).To(Equal([]string{
				filepath.Join("H", "AppData", "Local", "mise", "shims"),
			}))
		})

		It("picks the Windows npm.cmd shim over mise's extensionless file shim", func() {
			if runtime.GOOS != "windows" {
				Skip("Windows executable lookup")
			}
			dir := GinkgoT().TempDir()
			for _, name := range []string{"npm", "npm.cmd"} {
				Expect(os.WriteFile(filepath.Join(dir, name), []byte("@echo off\r\n"), 0o755)).To(Succeed())
			}
			Expect(executablePath(dir, "npm")).To(Equal(filepath.Join(dir, "npm.cmd")))
		})

		It("uses XDG_DATA_HOME, then ~/.local/share elsewhere", func() {
			Expect(miseShimDirs("linux", env(map[string]string{"XDG_DATA_HOME": "X", "LOCALAPPDATA": "L"}), "H")).To(Equal([]string{
				filepath.Join("X", "mise", "shims"),
				filepath.Join("H", ".local", "share", "mise", "shims"),
			}))
		})

		Describe("choosing between mise's npm and a system npm", func() {
			var systemDir, shimDir string

			writeNPM := func(dir, script string) {
				Expect(os.MkdirAll(dir, 0o755)).To(Succeed())
				Expect(os.WriteFile(filepath.Join(dir, "npm"), []byte("#!/bin/sh\n"+script+"\n"), 0o755)).To(Succeed())
			}

			BeforeEach(func() {
				if runtime.GOOS == "windows" {
					Skip("uses POSIX shell scripts as npm stand-ins")
				}
				// Run the stand-ins for real instead of through the recorder's fakes.
				recorded := sdk.NewCommandContext
				sdk.NewCommandContext = exec.CommandContext
				DeferCleanup(func() { sdk.NewCommandContext = recorded })

				root := GinkgoT().TempDir()
				systemDir = filepath.Join(root, "usr", "bin")
				shimDir = filepath.Join(root, "mise", "shims")
				writeNPM(systemDir, "exit 0")
				GinkgoT().Setenv("PATH", systemDir)
				GinkgoT().Setenv("MISE_SHIMS_DIR", shimDir)
				GinkgoT().Setenv("MISE_DATA_DIR", "")
			})

			It("uses mise's npm even when a system npm comes first on PATH", func() {
				writeNPM(shimDir, "exit 0")

				dirs, err := plugin.ensureNPMAvailable(context.Background(), NPMSettings{})
				Expect(err).NotTo(HaveOccurred())
				Expect(dirs).To(HaveLen(2))
				Expect(dirs[0]).To(Equal(shimDir))
				Expect(exec.LookPath("npm")).To(Equal(filepath.Join(shimDir, "npm")))
			})

			It("finds mise in ~/.local/bin when PATH does not have it yet, as right after mise's installer ran", func() {
				home := GinkgoT().TempDir()
				testhost.SetHome(GinkgoT(), home)
				// mise's shims run mise itself, so the probe fails unless mise is on its PATH.
				writeNPM(shimDir, "command -v mise >/dev/null || exit 1")
				miseDir := filepath.Join(home, ".local", "bin")
				Expect(os.MkdirAll(miseDir, 0o755)).To(Succeed())
				Expect(os.WriteFile(filepath.Join(miseDir, "mise"), []byte("#!/bin/sh\nexit 0\n"), 0o755)).To(Succeed())

				dirs, err := plugin.ensureNPMAvailable(context.Background(), NPMSettings{})
				Expect(err).NotTo(HaveOccurred())
				Expect(dirs).To(Equal([]string{shimDir, miseDir}))
				Expect(exec.LookPath("npm")).To(Equal(filepath.Join(shimDir, "npm")))
				Expect(exec.LookPath("mise")).To(Equal(filepath.Join(miseDir, "mise")))
			})

			It("keeps the mise already on PATH ahead of an old one in ~/.local/bin", func() {
				home := GinkgoT().TempDir()
				testhost.SetHome(GinkgoT(), home)
				writeNPM(shimDir, "exit 0")
				Expect(os.WriteFile(filepath.Join(systemDir, "mise"), []byte("#!/bin/sh\nexit 0\n"), 0o755)).To(Succeed())
				oldDir := filepath.Join(home, ".local", "bin")
				Expect(os.MkdirAll(oldDir, 0o755)).To(Succeed())
				Expect(os.WriteFile(filepath.Join(oldDir, "mise"), []byte("#!/bin/sh\nexit 0\n"), 0o755)).To(Succeed())

				dirs, err := plugin.ensureNPMAvailable(context.Background(), NPMSettings{})
				Expect(err).NotTo(HaveOccurred())
				Expect(dirs).To(Equal([]string{shimDir}))
				Expect(exec.LookPath("mise")).To(Equal(filepath.Join(systemDir, "mise")))
			})

			It("keeps the system npm when mise's shim has no Node.js version here", func() {
				writeNPM(shimDir, `echo "mise ERROR No version is set for shim: npm" >&2; exit 1`)

				dirs, err := plugin.ensureNPMAvailable(context.Background(), NPMSettings{})
				Expect(err).NotTo(HaveOccurred())
				Expect(dirs).To(BeEmpty())
				Expect(exec.LookPath("npm")).To(Equal(filepath.Join(systemDir, "npm")))
			})

			It("stops when the context is cancelled instead of falling back to the system npm", func() {
				writeNPM(shimDir, "exit 0")
				ctx, cancel := context.WithCancel(context.Background())
				cancel()

				_, err := plugin.ensureNPMAvailable(ctx, NPMSettings{})
				Expect(err).To(MatchError(context.Canceled))
			})

			It("keeps the system npm when mise has no npm shim", func() {
				dirs, err := plugin.ensureNPMAvailable(context.Background(), NPMSettings{})
				Expect(err).NotTo(HaveOccurred())
				Expect(dirs).To(BeEmpty())
				Expect(exec.LookPath("npm")).To(Equal(filepath.Join(systemDir, "npm")))
			})
		})
	})
})
