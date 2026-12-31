package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/Masterminds/semver/v3"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

var _ = Describe("package-manager-pnpm", func() {
	var (
		recorder *sdktest.Recorder
		plugin   *PNPMPlugin
	)

	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), "pnpm")
		plugin = NewPNPMPlugin()
	})

	DescribeTable("rejects names before listing", func(ctx SpecContext, dryRun bool) {
		req := sdktest.NewRequest(sdk.CommandList).Item(sdk.PackagesItem{ID: "tool"}).DryRun(dryRun).Build()
		_, err := sdktest.RunProvider(ctx, plugin, req)
		Expect(err).To(MatchError(ContainSubstring("list takes no arguments")))
		Expect(recorder.Calls("pnpm")).To(BeEmpty())
	}, Entry("execute", false), Entry("dry run", true))

	Describe("manifest and schema", func() {
		It("declares pnpm for the js-packages role requiring pnpm", func() {
			info := plugin.Info()
			Expect(info.APIVersion).To(Equal(sdk.APIVersion))
			Expect(info.Name).To(Equal("package-manager-pnpm"))
			Expect(info.Provides).To(Equal([]string{"pnpm"}))
			Expect(info.Roles).To(Equal([]string{"js-packages"}))
			Expect(info.Requires).To(Equal([]string{"pnpm", "Node.js"}))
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
		It("runs pnpm add -g with default latest version without sudo", func() {
			req := sdktest.NewRequest(sdk.CommandInstall).
				Item(PNPMItem{ItemBase: sdk.ItemBase{ID: "TypeScript"}, Package: "typescript"}).
				Build()

			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(1))
			Expect(resp.Results[0].Item).To(Equal("TypeScript"))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
			Expect(recorder.Calls("pnpm")).To(Equal([]sdktest.Call{
				{Args: []string{"--version"}},
				{Args: []string{"add", "-g", "--allow-build=typescript", "typescript@latest"}},
			}))
			Expect(recorder.Calls("sudo")).To(BeEmpty())
		})

		It("honors pinned version, registry, and global_dir", func() {
			globalDir := filepath.Join(GinkgoT().TempDir(), "pnpm-global")
			req := sdktest.NewRequest(sdk.CommandInstall).
				Item(PNPMItem{ItemBase: sdk.ItemBase{ID: "Gemini CLI"}, Package: "@google/gemini-cli", Version: "0.2.1"}).
				Settings(PNPMSettings{
					Registry:  "https://registry.example.test",
					GlobalDir: globalDir,
				}).
				Build()

			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(1))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
			Expect(recorder.Calls("pnpm")).To(Equal([]sdktest.Call{
				{Args: []string{"--version"}},
				{Args: []string{"add", "-g", "--registry", "https://registry.example.test", "--global-dir", globalDir, "--allow-build=@google/gemini-cli", "@google/gemini-cli@0.2.1"}},
			}))
			Expect(recorder.Calls("sudo")).To(BeEmpty())
		})

		It("fails cleanly without sudo when global_dir is not writable", func() {
			if runtime.GOOS == "windows" || os.Geteuid() == 0 {
				Skip("chmod 0555 writability test requires a non-root POSIX user")
			}
			roDir := GinkgoT().TempDir()
			Expect(os.Chmod(roDir, 0o555)).To(Succeed())
			DeferCleanup(func() { _ = os.Chmod(roDir, 0o755) })

			req := sdktest.NewRequest(sdk.CommandInstall).
				Item(PNPMItem{ItemBase: sdk.ItemBase{ID: "TypeScript"}, Package: "typescript"}).
				Settings(PNPMSettings{GlobalDir: roDir}).
				Build()

			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("global_dir"))
			Expect(recorder.Calls("pnpm")).To(BeEmpty())
			Expect(recorder.Calls("sudo")).To(BeEmpty())
		})
	})

	Describe("environment", func() {
		It("puts the global_dir bin directory on PATH so pnpm accepts global installs", func() {
			globalDir := filepath.Join(GinkgoT().TempDir(), "pnpm-global")
			env := buildPNPMEnv(PNPMSettings{GlobalDir: globalDir})
			Expect(env).To(ContainElement("PNPM_HOME=" + globalDir))
			Expect(env).To(ContainElement(HavePrefix("PATH=" + filepath.Join(globalDir, "bin") + string(os.PathListSeparator))))
		})
	})

	Describe("uninstall", func() {
		It("runs pnpm remove -g with exact package names and optional global_dir", func() {
			globalDir := filepath.Join(GinkgoT().TempDir(), "pnpm-global")
			req := sdktest.NewRequest(sdk.CommandUninstall).
				Item(PNPMItem{ItemBase: sdk.ItemBase{ID: "TypeScript"}, Package: "typescript"}).
				Item(PNPMItem{ItemBase: sdk.ItemBase{ID: "Gemini CLI"}, Package: "@google/gemini-cli"}).
				Settings(PNPMSettings{GlobalDir: globalDir}).
				Build()

			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(2))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusRemoved))
			Expect(resp.Results[1].Status).To(Equal(sdk.StatusRemoved))
			Expect(recorder.Calls("pnpm")).To(Equal([]sdktest.Call{
				{Args: []string{"remove", "-g", "--global-dir", globalDir, "typescript", "@google/gemini-cli"}},
			}))
			Expect(recorder.Calls("sudo")).To(BeEmpty())
		})
	})

	Describe("upgrade", func() {
		It("upgrades named items to latest or their pinned version", func() {
			req := sdktest.NewRequest(sdk.CommandUpgrade).
				Item(PNPMItem{ItemBase: sdk.ItemBase{ID: "TypeScript"}, Package: "typescript"}).
				Item(PNPMItem{ItemBase: sdk.ItemBase{ID: "Biome"}, Package: "@biomejs/biome", Version: "1.9.4"}).
				Settings(PNPMSettings{Registry: "https://registry.example.test"}).
				Build()

			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(2))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusUpgraded))
			Expect(resp.Results[1].Status).To(Equal(sdk.StatusUpgraded))
			Expect(recorder.Calls("pnpm")).To(Equal([]sdktest.Call{
				{Args: []string{"--version"}},
				{Args: []string{"add", "-g", "--registry", "https://registry.example.test", "--allow-build=typescript", "--allow-build=@biomejs/biome", "typescript@latest", "@biomejs/biome@1.9.4"}},
			}))
		})

		It("runs pnpm update -g when upgrading all global packages", func() {
			req := sdktest.NewRequest(sdk.CommandUpgrade).
				Settings(PNPMSettings{Registry: "https://registry.example.test"}).
				Build()

			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(1))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusUpgraded))
			Expect(recorder.Calls("pnpm")).To(Equal([]sdktest.Call{
				{Args: []string{"update", "-g", "--registry", "https://registry.example.test"}},
			}))
		})
	})

	Describe("version checks", func() {
		ls := []string{"ls", "-g", "--json"}
		configList := []string{"config", "list", "-g", "--json"}
		const registry = "https://registry.example.test"
		installed := func(v string) {
			recorder.Script("pnpm", ls, sdktest.Response{Stdout: `{"dependencies":{"typescript":{"version":"` + v + `"}}}`})
		}
		DescribeTable("checks ranges locally", func(want, got string, status sdk.ResultStatus) {
			installed(got)
			req := sdktest.NewRequest(sdk.CommandIsInstalled).Item(PNPMItem{Package: "typescript", Version: want}).Build()
			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(status))
			Expect(recorder.Calls("pnpm")).To(Equal([]sdktest.Call{{Args: ls}}))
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
			view := []string{"view", "-C", outsideProjectDir(), "typescript@" + tag, "version"}
			recorder.Script("pnpm", view, sdktest.Response{Stdout: "5.4.2"})
			req := sdktest.NewRequest(sdk.CommandIsInstalled).Item(PNPMItem{Package: "typescript", Version: tag}).Build()
			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
			Expect(recorder.Calls("pnpm")).To(Equal([]sdktest.Call{{Args: ls}, {Args: []string{"--version"}}, {Args: view}}))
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
		DescribeTable("looks tags up without the project's .npmrc (#1105)", func(version string, scope ...string) {
			installed("5.4.2")
			view := append(append([]string{"view"}, scope...), "typescript@beta", "version")
			recorder.Script("pnpm", []string{"--version"}, sdktest.Response{Stdout: version})
			recorder.Script("pnpm", configList, sdktest.Response{Stdout: `{}`})
			recorder.Script("pnpm", view, sdktest.Response{Stdout: "5.4.2"})
			req := sdktest.NewRequest(sdk.CommandIsInstalled).Item(PNPMItem{Package: "typescript", Version: "beta"}).Build()
			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
			calls := []sdktest.Call{{Args: ls}, {Args: []string{"--version"}}}
			if scope[0] == "-g" {
				calls = append(calls, sdktest.Call{Args: configList})
			}
			Expect(recorder.Calls("pnpm")).To(Equal(append(calls, sdktest.Call{Args: view})))
		},
			Entry("pnpm 9", "9.15.9", "-g"),
			Entry("the last pnpm 10", "10.34.10", "-g"),
			Entry("the first pnpm 11", "11.0.0", "-C", outsideProjectDir()),
			Entry("pnpm 12", "12.31.0", "-C", outsideProjectDir()),
			Entry("unknown version", "unknown", "-C", outsideProjectDir()),
		)
		Describe("global registry for npm-backed view (#1437)", func() {
			BeforeEach(func() {
				recorder = sdktest.NewRecorder(GinkgoT(), "pnpm", "node")
				recorder.Script("node", []string{"--version"}, sdktest.Response{Stdout: "v22.11.0"})
				recorder.Script("pnpm", []string{"--version"}, sdktest.Response{Stdout: "9.15.9"})
			})

			DescribeTable("shares global settings across tag and engines.node lookups only", func(version, override string) {
				const token = "fake-registry-token"
				GinkgoT().Setenv("npm_config_json", "")
				GinkgoT().Setenv("npm_config_registry", "https://inherited.test/")
				GinkgoT().Setenv("npm_config_strict_ssl", "true")
				recorder.Script("pnpm", []string{"--version"}, sdktest.Response{Stdout: version})
				recorder.Script("pnpm", []string{"root", "-g"}, sdktest.Response{Stdout: GinkgoT().TempDir()})
				recorder.Script("pnpm", ls, sdktest.Response{Stdout: `{"dependencies":{"@my-org/tool":{"version":"1.0.0"}}}`})
				recorder.Script("pnpm", configList, sdktest.Response{Stdout: `{
					"registry":"https://global.test/", "@my-org:registry":"https://private-host.test/",
					"//private-host.test/:_authToken":"` + token + `", "strict-ssl":false,
					"https-proxy":"http://proxy.test", "//private-host.test/:port":123, "json":true,
					"cafile":"test.pem", "proxy":"http://proxy.test", "noproxy":"one.test", "no-proxy":"two.test",
					"//unused.test/:empty":"", "//unused.test/:null":null, "//unused.test/:list":[], "//unused.test/:object":{}
				}`})
				tag := []string{"view", "-g", "@my-org/tool@beta", "version"}
				engine := []string{"view", "-g", "@my-org/tool@beta", "engines.node", "--json"}
				other := []string{"view", "-g", "other@latest", "engines.node", "--json"}
				if override != "" {
					tag = append(tag, "--registry", override)
					engine = append(engine, "--registry", override)
					other = append(other, "--registry", override)
				}
				recorder.Script("pnpm", tag, sdktest.Response{Stdout: "2.0.0"})

				// Recorder.Environment only captures a fixed set of keys. Inspect
				// the commands sent to its executables without dumping the environment.
				var commands []*exec.Cmd
				original := sdk.NewCommandContext
				defer func() { sdk.NewCommandContext = original }()
				sdk.NewCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
					cmd := original(ctx, name, args...)
					commands = append(commands, cmd)
					return cmd
				}
				req := sdktest.NewRequest(sdk.CommandEnsureInstalled).Settings(PNPMSettings{Registry: override}).
					Item(PNPMItem{Package: "@my-org/tool", Version: "beta"}).Item(PNPMItem{Package: "other"}).Build()
				_, err := sdktest.RunProvider(context.Background(), plugin, req)
				Expect(err).NotTo(HaveOccurred())
				calls := recorder.Calls("pnpm")
				Expect(calls).To(ContainElements(sdktest.Call{Args: tag}, sdktest.Call{Args: engine}, sdktest.Call{Args: other}))
				var probes []sdktest.Call
				Expect(calls).To(ContainElement(sdktest.Call{Args: configList}, &probes))
				Expect(probes).To(HaveLen(1))
				for _, cmd := range commands {
					Expect(strings.Join(cmd.Args, " ")).NotTo(ContainSubstring(token))
					view := cmd.Args[1] == "view"
					for _, setting := range []string{
						"npm_config_registry=https://global.test/", "npm_config_@my-org:registry=https://private-host.test/",
						"npm_config_//private-host.test/:_authToken=" + token, "npm_config_strict_ssl=false", "npm_config_https_proxy=http://proxy.test",
						"npm_config_//private-host.test/:port=123", "npm_config_cafile=test.pem", "npm_config_proxy=http://proxy.test",
						"npm_config_noproxy=one.test", "npm_config_no_proxy=two.test",
					} {
						key, _, _ := strings.Cut(setting, "=")
						Expect(slices.Contains(cmd.Env, setting)).To(Equal(view), "%s on %s", key, cmd.Args[1])
					}
					Expect(slices.Contains(cmd.Env, "npm_config_json=true")).To(BeFalse())
					Expect(slices.ContainsFunc(cmd.Env, func(s string) bool { return strings.HasPrefix(s, "npm_config_//unused.test/") })).To(BeFalse())
				}
			},
				Entry("pnpm 9", "9.15.9", ""),
				Entry("pnpm 10 with an explicit registry", "10.34.10", registry),
			)

			DescribeTable("keeps view's message but not the credentials in it", func(response sdktest.Response) {
				recorder.Script("pnpm", configList, sdktest.Response{Stdout: `{"//private.test/:_authToken":"fake-token","https-proxy":"http://user:fake-pass@proxy.test"}`})
				recorder.Script("pnpm", []string{"view", "-g", "typescript@beta", "version"}, response)
				_, err := plugin.resolveTag(context.Background(), PNPMSettings{}, "typescript@beta")
				Expect(err).To(MatchError(And(ContainSubstring("pnpm view"), HaveSuffix("offline: *** ***"))))
			},
				Entry("failed view", sdktest.Response{ExitCode: 1, Stderr: "offline: fake-token http://user:fake-pass@proxy.test"}),
				Entry("invalid version", sdktest.Response{Stdout: "offline: fake-token http://user:fake-pass@proxy.test"}),
			)

			DescribeTable("fails tag resolution safely but lets add diagnose configuration errors", func(response sdktest.Response) {
				recorder.Script("pnpm", configList, response)
				_, err := plugin.resolveTag(context.Background(), PNPMSettings{}, "typescript@beta")
				Expect(err).To(MatchError(And(ContainSubstring("pnpm config list -g --json"), Not(ContainSubstring("fake-token")))))
				req := sdktest.NewRequest(sdk.CommandInstall).Item(PNPMItem{Package: "typescript"}).Build()
				_, err = sdktest.RunProvider(context.Background(), plugin, req)
				Expect(err).NotTo(HaveOccurred())
				Expect(recorder.Calls("pnpm")).To(Equal([]sdktest.Call{
					{Args: []string{"--version"}}, {Args: configList}, {Args: []string{"add", "-g", "typescript@latest"}},
				}))
			},
				Entry("command failure", sdktest.Response{ExitCode: 1, Stdout: "fake-token", Stderr: "fake-token"}),
				Entry("invalid JSON", sdktest.Response{Stdout: `{"_authToken":"fake-token"`}),
			)

			It("retries a cancelled config probe instead of skipping the check or caching its error", func() {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				original := sdk.NewCommandContext
				defer func() { sdk.NewCommandContext = original }()
				sdk.NewCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
					cmd := original(ctx, name, args...)
					if slices.Equal(args, configList) {
						cancel()
					}
					return cmd
				}
				err := plugin.checkNodeEngines(ctx, PNPMSettings{}, []resolvedPNPMItem{{pkg: "typescript"}})
				Expect(err).To(Equal(context.Canceled))
				sdk.NewCommandContext = original
				recorder.Script("pnpm", configList, sdktest.Response{Stdout: `{}`})
				recorder.Script("pnpm", []string{"view", "-g", "typescript@beta", "version"}, sdktest.Response{Stdout: "5.4.2"})
				_, err = plugin.resolveTag(context.Background(), PNPMSettings{}, "typescript@beta")
				Expect(err).NotTo(HaveOccurred())
				Expect(recorder.Calls("pnpm")).To(ContainElement(sdktest.Call{Args: configList}))
			})
		})
		It("runs pnpm view from the project, where a mise shim finds its pnpm (#1105)", func() {
			if runtime.GOOS == "windows" {
				Skip("uses a POSIX shell stand-in for pnpm")
			}
			project, err := filepath.EvalSymlinks(GinkgoT().TempDir())
			Expect(err).NotTo(HaveOccurred())
			GinkgoT().Chdir(project)
			bin := GinkgoT().TempDir()
			script := "#!/bin/sh\ncase \"$1\" in\nls) echo '{\"dependencies\":{\"typescript\":{\"version\":\"5.4.2\"}}}' ;;\n--version) echo 11.0.0 ;;\nview) echo \"$(pwd) $*\" > view-call; echo 5.4.2 ;;\nesac\n"
			Expect(os.WriteFile(filepath.Join(bin, "pnpm"), []byte(script), 0o700)).To(Succeed()) //nolint:gosec // test executable
			GinkgoT().Setenv("PATH", bin)
			recorded := sdk.NewCommandContext
			sdk.NewCommandContext = exec.CommandContext
			DeferCleanup(func() { sdk.NewCommandContext = recorded })

			req := sdktest.NewRequest(sdk.CommandIsInstalled).Item(PNPMItem{Package: "typescript", Version: "beta"}).Build()
			_, err = sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			call, err := os.ReadFile(filepath.Join(project, "view-call"))
			Expect(err).NotTo(HaveOccurred())
			Expect(strings.TrimSpace(string(call))).To(Equal(project + " view -C / typescript@beta version"))
		})
		It("preserves cancellation when resolving a tag", func() {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			_, err := plugin.resolveTag(ctx, PNPMSettings{}, "typescript@beta")
			Expect(err).To(Equal(context.Canceled))
		})
		It("installs the requested range over an older major", func() {
			installed("4.9.5")
			req := sdktest.NewRequest(sdk.CommandEnsureInstalled).Item(PNPMItem{Package: "typescript", Version: "^5"}).Build()
			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
			Expect(recorder.Calls("pnpm")).To(ContainElement(sdktest.Call{Args: []string{"add", "-g", "--allow-build=typescript", "typescript@^5"}}))
		})
		It("resolves each distinct package tag once per request through the configured registry", func() {
			installed("5.4.2")
			latest := []string{"view", "-C", outsideProjectDir(), "typescript@latest", "version", "--registry", registry}
			next := []string{"view", "-C", outsideProjectDir(), "typescript@next", "version", "--registry", registry}
			recorder.Script("pnpm", latest, sdktest.Response{Stdout: "5.4.2\n"})
			recorder.Script("pnpm", next, sdktest.Response{Stdout: "6.0.0-beta.1\n"})
			req := sdktest.NewRequest(sdk.CommandIsInstalled).Settings(PNPMSettings{Registry: registry}).
				Item(PNPMItem{ItemBase: sdk.ItemBase{ID: "first"}, Package: "typescript", Version: "latest"}).
				Item(PNPMItem{ItemBase: sdk.ItemBase{ID: "second"}, Package: "typescript", Version: "next"}).
				Item(PNPMItem{ItemBase: sdk.ItemBase{ID: "third"}, Package: "typescript", Version: "latest"}).Build()
			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{
				{Item: "first", Status: sdk.StatusInstalled, Version: "5.4.2"},
				{Item: "second", Status: sdk.StatusNotInstalled},
				{Item: "third", Status: sdk.StatusInstalled, Version: "5.4.2"},
			}))
			Expect(recorder.Calls("pnpm")).To(Equal([]sdktest.Call{{Args: ls}, {Args: []string{"--version"}}, {Args: latest}, {Args: next}}))
		})
		DescribeTable("fails when a tag cannot be resolved", func(command string, response sdktest.Response, detail string) {
			installed("5.4.2")
			recorder.Script("pnpm", []string{"view", "-C", outsideProjectDir(), "typescript@beta", "version"}, response)
			req := sdktest.NewRequest(command).Item(PNPMItem{Package: "typescript", Version: "beta"}).Build()
			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).To(MatchError(And(ContainSubstring("typescript@beta"), HaveSuffix(detail))))
			Expect(recorder.Calls("pnpm")).To(HaveLen(3))
		},
			Entry("offline check", sdk.CommandIsInstalled, sdktest.Response{Stdout: "ignored", Stderr: "  offline\n", ExitCode: 1}, "offline"),
			Entry("offline ensure", sdk.CommandEnsureInstalled, sdktest.Response{Stderr: "  ", Stdout: "  not found\n", ExitCode: 1}, "not found"),
			Entry("invalid view response", sdk.CommandEnsureInstalled, sdktest.Response{Stdout: "unknown"}, "unknown"),
		)
	})

	Describe("build approvals", func() {
		It("disables project version switching across pnpm versions", func() {
			GinkgoT().Setenv("npm_config_manage_package_manager_versions", "true")
			GinkgoT().Setenv("npm_config_package_manager_strict", "true")
			GinkgoT().Setenv("pnpm_config_pm_on_fail", "download")
			env := buildPNPMEnv(PNPMSettings{})
			Expect(env).To(ContainElements("npm_config_manage_package_manager_versions=false", "pnpm_config_pm_on_fail=ignore", "npm_config_package_manager_strict=false"))
			Expect(env).NotTo(ContainElement("npm_config_package_manager_strict=true"))
			Expect(env).NotTo(ContainElement("npm_config_manage_package_manager_versions=true"))
			Expect(env).NotTo(ContainElement("pnpm_config_pm_on_fail=download"))
		})
		It("ignores ANSI styling in a colored build conflict", func() {
			msg := "\x1b[31mERR_PNPM_OVERRIDING_IGNORED_BUILT_DEPENDENCIES\x1b[0m current command: \x1b[1mesbuild\x1b[0m, \x1b[33m@scope/pkg\x1b[39m\n"
			Expect(deniedNames(msg)).To(Equal([]string{"esbuild", "@scope/pkg"}))
		})
		DescribeTable("stops before add when the global root is unavailable", func(response sdktest.Response, detail string) {
			recorder.Script("pnpm", []string{"--version"}, sdktest.Response{Stdout: "11.29.1"})
			recorder.Script("pnpm", []string{"root", "-g"}, response)
			req := sdktest.NewRequest(sdk.CommandInstall).Item(PNPMItem{Package: "esbuild"}).Build()
			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).To(MatchError(And(ContainSubstring("pnpm root -g"), HaveSuffix(detail))))
			Expect(recorder.Calls("pnpm")).To(HaveLen(2))
		},
			Entry("stderr first", sdktest.Response{ExitCode: 1, Stderr: "  access denied\n", Stdout: "ignored"}, "access denied"),
			Entry("stdout fallback", sdktest.Response{ExitCode: 1, Stdout: " bad config\n"}, "bad config"),
			Entry("relative path", sdktest.Response{Stdout: "relative/path"}, "relative/path"))
		It("preserves cancellation during root discovery", func() {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			Expect(plugin.readDeniedBuilds(ctx, PNPMSettings{}, buildDenials{names: map[string]bool{}, versions: map[string][]*semver.Version{}})).To(Equal(context.Canceled))
		})
		It("reprobes after cancellation during version detection", func() {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			original := sdk.NewCommandContext
			defer func() { sdk.NewCommandContext = original }()
			sdk.NewCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
				cmd := original(ctx, name, args...)
				Expect(args).To(Equal([]string{"--version"}))
				cancel()
				return cmd
			}
			items := []resolvedPNPMItem{{pkg: "esbuild", id: "esbuild"}}
			_, err := plugin.add(ctx, PNPMSettings{}, items, sdk.StatusInstalled)
			Expect(err).To(Equal(context.Canceled))
			sdk.NewCommandContext = original
			recorder.Script("pnpm", []string{"--version"}, sdktest.Response{Stdout: "9.15.9"})
			_, err = plugin.add(context.Background(), PNPMSettings{}, items, sdk.StatusInstalled)
			Expect(err).NotTo(HaveOccurred())
			Expect(recorder.Calls("pnpm")).To(Equal([]sdktest.Call{{Args: []string{"--version"}}, {Args: []string{"add", "-g", "esbuild@latest"}}}))
		})
		It("preserves order and per-item warnings when ensuring a mixed batch", func() {
			dir := GinkgoT().TempDir()
			Expect(os.WriteFile(filepath.Join(dir, "pnpm-workspace.yaml"), []byte("allowBuilds: {esbuild: false, other: warn}"), 0o600)).To(Succeed())
			recorder.Script("pnpm", []string{"ls", "-g", "--json"}, sdktest.Response{Stdout: `[{"dependencies":{"typescript":{"version":"5.4.2"}}}]`})
			recorder.Script("pnpm", []string{"--version"}, sdktest.Response{Stdout: "11.29.1"})
			recorder.Script("pnpm", []string{"root", "-g"}, sdktest.Response{Stdout: dir})
			req := sdktest.NewRequest(sdk.CommandEnsureInstalled).
				Item(PNPMItem{Package: "other"}).
				Item(PNPMItem{Package: "typescript", Version: "^5"}).
				Item(PNPMItem{Package: "esbuild"}).Build()
			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(3))
			Expect(resp.Results[0].Item).To(Equal("other"))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
			Expect(resp.Results[0].Data).To(BeEmpty())
			Expect(resp.Results[1]).To(Equal(sdk.Result{Item: "typescript", Status: sdk.StatusAlreadyInstalled, Version: "5.4.2"}))
			Expect(resp.Results[2].Item).To(Equal("esbuild"))
			Expect(resp.Results[2].Status).To(Equal(sdk.StatusInstalled))
			Expect(string(resp.Results[2].Data)).To(ContainSubstring("postinstall"))
			Expect(recorder.Calls("pnpm")).To(ContainElement(sdktest.Call{Args: []string{"add", "-g", "--allow-build=other", "other@latest", "esbuild@latest"}}))
		})

		DescribeTable("detects flag support once per plugin", func(version string, allow bool) {
			recorder.Script("pnpm", []string{"--version"}, sdktest.Response{Stdout: version + "\n"})
			recorder.Script("pnpm", []string{"root", "-g"}, sdktest.Response{Stdout: filepath.Join(GinkgoT().TempDir(), "node_modules")})
			req := sdktest.NewRequest(sdk.CommandInstall).Item(PNPMItem{Package: "typescript"}).Build()
			for range 2 {
				_, err := sdktest.RunProvider(context.Background(), plugin, req)
				Expect(err).NotTo(HaveOccurred())
			}
			add := sdktest.Call{Args: []string{"add", "-g", "typescript@latest"}}
			if allow {
				add.Args = []string{"add", "-g", "--allow-build=typescript", "typescript@latest"}
			}
			calls := recorder.Calls("pnpm")
			Expect(calls).To(ContainElements(add, add))
			Expect(calls).To(ContainElement(sdktest.Call{Args: []string{"--version"}}))
			Expect(calls[1:]).NotTo(ContainElement(sdktest.Call{Args: []string{"--version"}}))
		},
			Entry("pnpm 9", "9.15.9", false),
			Entry("last unsupported release", "10.3.0", false),
			Entry("first supported release", "10.4.0", true),
			Entry("later release", "10.18.2", true),
			Entry("unrecognized version", "unknown", true),
		)
		DescribeTable("omits an approval when global add would silently override policy", func(version, root, file, config string) {
			dir := GinkgoT().TempDir()
			Expect(os.WriteFile(filepath.Join(dir, file), []byte(config), 0o600)).To(Succeed())
			recorder.Script("pnpm", []string{"--version"}, sdktest.Response{Stdout: version})
			recorder.Script("pnpm", []string{"root", "-g"}, sdktest.Response{Stdout: filepath.Join(dir, root) + "\n"})
			req := sdktest.NewRequest(sdk.CommandInstall).Item(PNPMItem{Package: "esbuild"}).Item(PNPMItem{Package: "other"}).Build()
			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(recorder.Calls("pnpm")).To(ContainElement(sdktest.Call{Args: []string{"add", "-g", "--allow-build=other", "esbuild@latest", "other@latest"}}))
			Expect(string(resp.Results[0].Data)).To(ContainSubstring("postinstall"))
			Expect(resp.Results[1].Data).To(BeEmpty())
		}, Entry("10.4.0 predates the conflict error", "10.4.0", "node_modules", "package.json", `{"pnpm":{"ignoredBuiltDependencies":["esbuild"]}}`),
			Entry("10 can override a workspace denial", "10.18.2", "node_modules", "pnpm-workspace.yaml", "ignoredBuiltDependencies: [esbuild]"),
			Entry("10 supports allowBuilds in package.json", "10.34.10", "node_modules", "package.json", `{"pnpm":{"allowBuilds":{"esbuild":false}}}`),
			Entry("reads the global project root even when version reports 10", "10.18.2", "", "pnpm-workspace.yaml", "allowBuilds: {esbuild: false}"),
			Entry("reads package.json for a node_modules root even when version reports 11", "11.29.1", "node_modules", "package.json", `{"pnpm":{"allowBuilds":{"esbuild":false,"other":"warn"}}}`),
			Entry("allows string policy values alongside an explicit denial", "12.30.1", "", "pnpm-workspace.yaml", "allowBuilds: {esbuild: false, other: warn, pending: set this to true or false}"),
			Entry("only boolean false denies a build", "11.29.1", "", "pnpm-workspace.yaml", "allowBuilds: {esbuild: false, other: 'false'}"),
			Entry("11 uses allowBuilds", "11.29.1", "", "pnpm-workspace.yaml", "allowBuilds:\n  esbuild: false\n  other: true\n"))

		// #1098: pnpm 11 and 12 accept versioned selectors, and pnpm 12 reads
		// permissions and keeps global decisions in config.yaml.
		DescribeTable("omits an approval denied by a versioned selector or permission", func(version string, item PNPMItem, workspace, globalConfig string, warning string) {
			dir := GinkgoT().TempDir()
			Expect(os.WriteFile(filepath.Join(dir, "pnpm-workspace.yaml"), []byte(workspace), 0o600)).To(Succeed())
			recorder.Script("pnpm", []string{"--version"}, sdktest.Response{Stdout: version})
			recorder.Script("pnpm", []string{"root", "-g"}, sdktest.Response{Stdout: dir + "\n"})
			recorder.Script("pnpm", []string{"config", "get", "--global", "globalPackagesConfig", "--json"}, sdktest.Response{Stdout: globalConfig})
			req := sdktest.NewRequest(sdk.CommandInstall).Item(item).Item(PNPMItem{Package: "other"}).Build()
			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			pnpmItem := PNPMItem{Package: item.Package, Version: item.Version}
			resolved, err := pnpmItem.resolve()
			Expect(err).NotTo(HaveOccurred())
			add := []string{"add", "-g", "--allow-build=esbuild", "--allow-build=other", resolved.spec(), "other@latest"}
			if warning != "" {
				add = []string{"add", "-g", "--allow-build=other", resolved.spec(), "other@latest"}
				Expect(string(resp.Results[0].Data)).To(ContainSubstring(warning))
			} else {
				Expect(resp.Results[0].Data).To(BeEmpty())
			}
			Expect(recorder.Calls("pnpm")).To(ContainElement(sdktest.Call{Args: add}))
			Expect(resp.Results[1].Data).To(BeEmpty())
		},
			Entry("11 exact version matches", "11.29.1", PNPMItem{Package: "esbuild", Version: "0.25.0"}, "allowBuilds: {esbuild@0.25.0: false}", "", "denies"),
			Entry("11 other version keeps the approval", "11.29.1", PNPMItem{Package: "esbuild", Version: "0.24.0"}, "allowBuilds: {esbuild@0.25.0: false}", "", ""),
			Entry("version union", "11.29.1", PNPMItem{Package: "esbuild", Version: "v0.25.1"}, "allowBuilds: {'esbuild@0.25.0 || 0.25.1': false}", "", "denies"),
			Entry("latest may resolve to a denied version", "12.30.1", PNPMItem{Package: "esbuild"}, "allowBuilds: {esbuild@0.25.0: false}", "", "approve-builds"),
			Entry("a range may resolve to a denied version", "11.29.1", PNPMItem{Package: "esbuild", Version: "^x"}, "allowBuilds: {esbuild@0.25.0: false}", "", "approve-builds"),
			Entry("scoped selector", "11.29.1", PNPMItem{Package: "@scope/esbuild", Version: "1.0.0"}, "allowBuilds: {'@scope/esbuild@1.0.0': false}", "", "denies"),
			Entry("12 permissions map", "12.30.1", PNPMItem{Package: "esbuild"}, "permissions: {esbuild: {build: false}}", "", "denies"),
			Entry("12 grouped permissions rules", "12.30.1", PNPMItem{Package: "esbuild"}, "permissions:\n  unused: ignore\n  rules:\n    esbuild:\n      build: false\n", "", "denies"),
			Entry("a package named rules", "12.30.1", PNPMItem{Package: "esbuild"}, "permissions: {rules: {build: false}, esbuild: {build: false}}", "", "denies"),
			Entry("granted permission", "12.30.1", PNPMItem{Package: "esbuild"}, "permissions: {esbuild: {build: true, skills: [guide]}}", "", ""),
			Entry("12 globalPackagesConfig permissions", "12.30.1", PNPMItem{Package: "esbuild", Version: "0.25.0"}, "", `{"permissions":{"esbuild":{"build":true},"esbuild@0.25.0":{"build":false}}}`, "denies"),
			Entry("12 globalPackagesConfig rules", "12.30.1", PNPMItem{Package: "esbuild"}, "", `{"permissions":{"rules":{"esbuild":{"build":false}}}}`, "denies"),
			Entry("12 globalPackagesConfig allowBuilds", "12.30.1", PNPMItem{Package: "esbuild"}, "", `{"allowBuilds":{"esbuild":false}}`, "denies"),
			Entry("12 without globalPackagesConfig", "12.30.1", PNPMItem{Package: "esbuild"}, "", "null\n", ""),
			Entry("11 has no globalPackagesConfig", "11.29.1", PNPMItem{Package: "esbuild"}, "", `{"allowBuilds":{"esbuild":false}}`, ""))

		DescribeTable("stops before add if the global config cannot be read", func(config sdktest.Response, detail string) {
			recorder.Script("pnpm", []string{"--version"}, sdktest.Response{Stdout: "12.30.1"})
			recorder.Script("pnpm", []string{"root", "-g"}, sdktest.Response{Stdout: GinkgoT().TempDir()})
			recorder.Script("pnpm", []string{"config", "get", "--global", "globalPackagesConfig", "--json"}, config)
			req := sdktest.NewRequest(sdk.CommandInstall).Item(PNPMItem{Package: "esbuild"}).Build()
			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).To(MatchError(And(ContainSubstring("build policy"), ContainSubstring(detail), Not(ContainSubstring("c2VjcmV0")))))
			Expect(recorder.Calls("pnpm")).To(HaveLen(3))
		},
			Entry("config get fails", sdktest.Response{ExitCode: 1, Stderr: "bad permissions near _auth: c2VjcmV0"}, "exit status 1"),
			Entry("config get prints invalid JSON", sdktest.Response{Stdout: `{"_auth":"c2VjcmV0"`}, "invalid JSON"))

		It("stops before add if the build policy is unreadable", func() {
			dir := GinkgoT().TempDir()
			Expect(os.WriteFile(filepath.Join(dir, "pnpm-workspace.yaml"), []byte("allowBuilds: ["), 0o600)).To(Succeed())
			recorder.Script("pnpm", []string{"--version"}, sdktest.Response{Stdout: "11.29.1"})
			recorder.Script("pnpm", []string{"root", "-g", "--config.global-dir=" + dir}, sdktest.Response{Stdout: dir})
			req := sdktest.NewRequest(sdk.CommandInstall).Settings(PNPMSettings{GlobalDir: dir}).Item(PNPMItem{Package: "esbuild"}).Build()
			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).To(MatchError(ContainSubstring("build policy")))
			Expect(recorder.Calls("pnpm")).To(HaveLen(2))
		})
		const denial = "ERR_PNPM_OVERRIDING_IGNORED_BUILT_DEPENDENCIES  The following dependencies are ignored by the root project, but are allowed to be built by the current command: esbuild, @scope/tool\n"
		first := []string{"add", "-g", "--allow-build=esbuild", "--allow-build=@scope/tool", "--allow-build=other", "esbuild@latest", "@scope/tool@latest", "other@latest"}
		retry := []string{"add", "-g", "--allow-build=other", "esbuild@latest", "@scope/tool@latest", "other@latest"}
		request := func(command string) sdk.Request {
			return sdktest.NewRequest(command).Item(PNPMItem{Package: "esbuild"}).Item(PNPMItem{Package: "@scope/tool"}).Item(PNPMItem{Package: "other"}).Build()
		}
		DescribeTable("retries only with approvals for non-denied packages", func(command string, status sdk.ResultStatus) {
			recorder.Script("pnpm", first, sdktest.Response{Stdout: denial, ExitCode: 1})
			resp, err := sdktest.RunProvider(context.Background(), plugin, request(command))
			Expect(err).NotTo(HaveOccurred())
			calls := recorder.Calls("pnpm")
			Expect(calls[len(calls)-1].Args).To(Equal(retry))
			Expect(resp.Results).To(HaveLen(3))
			for i, r := range resp.Results {
				Expect(r.Status).To(Equal(status))
				if i == 2 {
					Expect(r.Data).To(BeEmpty())
					continue
				}
				var data struct {
					Warnings []string `json:"warnings"`
				}
				Expect(json.Unmarshal(r.Data, &data)).To(Succeed())
				Expect(data.Warnings).To(ContainElement(And(ContainSubstring(r.Item), ContainSubstring("postinstall"), ContainSubstring("pnpm"))))
			}
		}, Entry("install", sdk.CommandInstall, sdk.StatusInstalled), Entry("ensure", sdk.CommandEnsureInstalled, sdk.StatusInstalled), Entry("upgrade", sdk.CommandUpgrade, sdk.StatusUpgraded))
		It("propagates a failed retry without retrying again", func() {
			recorder.Script("pnpm", first, sdktest.Response{Stderr: denial, ExitCode: 1})
			recorder.Script("pnpm", retry, sdktest.Response{Stderr: "retry failed", ExitCode: 1})
			_, err := sdktest.RunProvider(context.Background(), plugin, request(sdk.CommandInstall))
			Expect(err).To(MatchError(ContainSubstring("retry failed")))
			Expect(recorder.Calls("pnpm")).To(HaveLen(3))
		})
	})

	Describe("is-installed and JSON parsing", func() {
		It("parses pnpm ls -g --json array output while ignoring stderr warnings", func() {
			recorder.Script("pnpm", []string{"ls", "-g", "--json"}, sdktest.Response{
				Stderr: "[WARN] Using --global skips the package manager check for this project\n",
				Stdout: `[{"path":"/home/user/.local/share/pnpm/global/5","private":true,"dependencies":{"typescript":{"from":"typescript","version":"5.8.3"},"@google/gemini-cli":{"from":"@google/gemini-cli","version":"0.2.1"}}}]`,
			})

			req := sdktest.NewRequest(sdk.CommandIsInstalled).
				Item(PNPMItem{ItemBase: sdk.ItemBase{ID: "TypeScript"}, Package: "typescript"}).
				Item(PNPMItem{ItemBase: sdk.ItemBase{ID: "Gemini CLI"}, Package: "@google/gemini-cli", Version: "0.2.1"}).
				Item(PNPMItem{ItemBase: sdk.ItemBase{ID: "Pinned Mismatch"}, Package: "typescript", Version: "4.9.5"}).
				Item(PNPMItem{ItemBase: sdk.ItemBase{ID: "Range"}, Package: "typescript", Version: "^5"}).
				Item(PNPMItem{ItemBase: sdk.ItemBase{ID: "Missing"}, Package: "eslint"}).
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
			Expect(recorder.Calls("pnpm")).To(Equal([]sdktest.Call{
				{Args: []string{"ls", "-g", "--json"}},
			}))
		})

		It("lists globally installed packages via pnpm ls -g --json", func() {
			recorder.Script("pnpm", []string{"ls", "-g", "--json"}, sdktest.Response{
				Stdout: `[{"dependencies":{"typescript":{"version":"5.8.3"}}}]`,
			})

			resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandList).Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{{Item: "pnpm", Status: sdk.StatusInstalled}}))
			Expect(recorder.Calls("pnpm")).To(Equal([]sdktest.Call{
				{Args: []string{"ls", "-g", "--json"}},
			}))
		})

		It("handles empty array JSON output cleanly", func() {
			globalDir := filepath.Join(GinkgoT().TempDir(), "fresh-pnpm")
			recorder.Script("pnpm", []string{"ls", "-g", "--global-dir", globalDir, "--json"}, sdktest.Response{
				Stdout: `[]`,
			})

			req := sdktest.NewRequest(sdk.CommandIsInstalled).
				Item(PNPMItem{ItemBase: sdk.ItemBase{ID: "TypeScript"}, Package: "typescript"}).
				Settings(PNPMSettings{GlobalDir: globalDir}).
				Build()

			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{
				{Item: "TypeScript", Status: sdk.StatusNotInstalled},
			}))
			Expect(recorder.Calls("pnpm")).To(Equal([]sdktest.Call{
				{Args: []string{"ls", "-g", "--global-dir", globalDir, "--json"}},
			}))
		})
	})

	Describe("ensure-installed", func() {
		It("installs only packages not already reported by pnpm ls -g --json", func() {
			recorder.Script("pnpm", []string{"ls", "-g", "--json"}, sdktest.Response{
				Stdout: `[{"dependencies":{"typescript":{"version":"5.8.3"}}}]`,
			})

			req := sdktest.NewRequest(sdk.CommandEnsureInstalled).
				Item(PNPMItem{ItemBase: sdk.ItemBase{ID: "TypeScript"}, Package: "typescript"}).
				Item(PNPMItem{ItemBase: sdk.ItemBase{ID: "Gemini CLI"}, Package: "@google/gemini-cli"}).
				Build()

			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(2))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusAlreadyInstalled))
			Expect(resp.Results[0].Version).To(Equal("5.8.3"))
			Expect(resp.Results[1].Status).To(Equal(sdk.StatusInstalled))
			Expect(recorder.Calls("pnpm")).To(Equal([]sdktest.Call{
				{Args: []string{"ls", "-g", "--json"}},
				{Args: []string{"--version"}},
				{Args: []string{"add", "-g", "--allow-build=@google/gemini-cli", "@google/gemini-cli@latest"}},
			}))
		})

		It("reports pnpm already installed when invoked with no items", func() {
			resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandEnsureInstalled).Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{{Item: "pnpm", Status: sdk.StatusAlreadyInstalled}}))
		})
	})

	Describe("engines.node check", func() {
		const spec = "@openchamber/web@latest"
		view := []string{"view", "-C", outsideProjectDir(), spec, "engines.node", "--json"}
		add := []string{"add", "-g", "--allow-build=@openchamber/web", spec}
		item := PNPMItem{ItemBase: sdk.ItemBase{ID: "OpenChamber"}, Package: "@openchamber/web"}

		BeforeEach(func() {
			recorder = sdktest.NewRecorder(GinkgoT(), "pnpm", "node")
		})
		nodeIs := func(version string) {
			recorder.Script("node", []string{"--version"}, sdktest.Response{Stdout: version + "\n"})
		}

		DescribeTable("fails before adding when the node on PATH is too old", func(command string) {
			nodeIs("v22.11.0")
			recorder.Script("pnpm", view, sdktest.Response{Stdout: `">=24.14.0"`})
			_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(command).Item(item).Build())
			Expect(err).To(MatchError(And(
				ContainSubstring(spec+" needs Node.js >=24.14.0"),
				ContainSubstring("is v22.11.0"),
				ContainSubstring("mise"),
			)))
			Expect(recorder.Calls("pnpm")).To(ContainElement(sdktest.Call{Args: view}))
			Expect(recorder.Calls("pnpm")).NotTo(ContainElement(sdktest.Call{Args: add}))
		},
			Entry("ensure-installed", sdk.CommandEnsureInstalled),
			Entry("install", sdk.CommandInstall),
			Entry("upgrade", sdk.CommandUpgrade),
		)

		DescribeTable("adds when node satisfies the range or the package names none", func(node, engines string) {
			nodeIs(node)
			recorder.Script("pnpm", view, sdktest.Response{Stdout: engines})
			resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).Item(item).Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
			Expect(recorder.Calls("pnpm")).To(Equal([]sdktest.Call{{Args: []string{"--version"}}, {Args: view}, {Args: add}}))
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

		It("leaves a range to pnpm, which picks a version whose engines match", func() {
			nodeIs("v22.11.0")
			for _, version := range []string{"^1", "1.02", "1.x", "1.2.xbeta", "x", "v1-lts"} {
				req := sdktest.NewRequest(sdk.CommandInstall).Item(PNPMItem{Package: "@openchamber/web", Version: version}).Build()
				_, err := sdktest.RunProvider(context.Background(), plugin, req)
				Expect(err).NotTo(HaveOccurred())
			}
			for _, call := range recorder.Calls("pnpm") {
				Expect(call.Args).NotTo(ContainElement("engines.node"))
			}
		})

		It("leaves a prerelease node to pnpm", func() {
			nodeIs("v24.0.0-rc.1")
			recorder.Script("pnpm", view, sdktest.Response{Stdout: `">=24"`})
			_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).Item(item).Build())
			Expect(err).NotTo(HaveOccurred())
		})

		It("asks the configured registry and leaves registry errors to pnpm add", func() {
			nodeIs("v22.11.0")
			const registry = "https://registry.example.test"
			regView := append(append([]string{}, view...), "--registry", registry)
			recorder.Script("pnpm", regView, sdktest.Response{Stderr: "offline", ExitCode: 1})
			req := sdktest.NewRequest(sdk.CommandInstall).Settings(PNPMSettings{Registry: registry}).Item(item).Build()
			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(recorder.Calls("pnpm")).To(ContainElement(sdktest.Call{Args: regView}))
		})

		It("skips the check when node prints no version it can read", func() {
			nodeIs("garbage")
			_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).Item(item).Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(recorder.Calls("pnpm")).To(Equal([]sdktest.Call{{Args: []string{"--version"}}, {Args: add}}))
		})
	})

	Describe("dry-run and describe", func() {
		It("does not execute pnpm on dry-run", func() {
			for _, command := range []string{sdk.CommandInstall, sdk.CommandEnsureInstalled, sdk.CommandUninstall, sdk.CommandUpgrade} {
				req := sdktest.NewRequest(command).
					Item(PNPMItem{ItemBase: sdk.ItemBase{ID: "TypeScript"}, Package: "typescript"}).
					DryRun(true).
					Build()

				resp, err := sdktest.RunProvider(context.Background(), plugin, req)
				Expect(err).NotTo(HaveOccurred(), command)
				Expect(resp.Results).To(HaveLen(1))
				Expect(resp.Results[0].Status).To(Equal(sdk.StatusPlanned))
			}
			Expect(recorder.Calls("pnpm")).To(BeEmpty())
			Expect(recorder.Calls("sudo")).To(BeEmpty())
		})

		It("reports a missing package as missing on dry-run", func(ctx SpecContext) {
			req := sdktest.NewRequest(sdk.CommandIsInstalled).
				Item(PNPMItem{ItemBase: sdk.ItemBase{ID: "TypeScript"}, Package: "typescript"}).
				DryRun(true).
				Build()

			resp, err := sdktest.RunProvider(ctx, plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveExactElements(HaveField("Status", sdk.StatusNotInstalled)))
		})

		It("describes planned actions without executing pnpm", func() {
			req := sdktest.NewRequest(sdk.CommandInstall).
				Item(PNPMItem{ItemBase: sdk.ItemBase{ID: "TypeScript"}, Package: "typescript"}).
				Build()

			desc, err := sdktest.DescribeProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(desc.Plugin).To(Equal("package-manager-pnpm"))
			Expect(desc.Actions).To(HaveLen(1))
			Expect(desc.Actions[0].Target).To(Equal("typescript@latest"))
			Expect(desc.Actions[0].Scope).To(Equal(sdk.ScopeUser))
			Expect(recorder.Calls("pnpm")).To(BeEmpty())
		})
	})

	Describe("validation", func() {
		It("rejects invalid package names, registry URLs, and path traversal without calling pnpm", func() {
			badItems := []PNPMItem{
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

			badSettings := []PNPMSettings{
				{Registry: "ftp://registry.example.test"},
				{Registry: "--inject"},
				{GlobalDir: "/tmp/../etc"},
			}
			for _, s := range badSettings {
				req := sdktest.NewRequest(sdk.CommandInstall).
					Item(PNPMItem{Package: "typescript"}).
					Settings(s).
					Build()
				_, err := sdktest.RunProvider(context.Background(), plugin, req)
				Expect(err).To(HaveOccurred())
			}

			Expect(recorder.Calls("pnpm")).To(BeEmpty())
		})
	})
	Describe("node discovery", func() {
		It("adds mise's node without replacing the pnpm already on PATH", func() {
			if runtime.GOOS == "windows" {
				Skip("uses POSIX executable stubs")
			}
			stub := func(dir, name string) string {
				Expect(os.MkdirAll(dir, 0o750)).To(Succeed())
				path := filepath.Join(dir, name)
				Expect(os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o700)).To(Succeed()) //nolint:gosec // test executable
				return path
			}
			recorded := sdk.NewCommandContext
			sdk.NewCommandContext = exec.CommandContext
			DeferCleanup(func() { sdk.NewCommandContext = recorded })
			standalone := filepath.Join(GinkgoT().TempDir(), "pnpm-home")
			shims := filepath.Join(GinkgoT().TempDir(), "shims")
			want := stub(standalone, "pnpm")
			stub(shims, "pnpm")
			node := stub(shims, "node")
			GinkgoT().Setenv("PATH", standalone)
			GinkgoT().Setenv("MISE_SHIMS_DIR", shims)

			Expect((&PNPMPlugin{}).ensurePNPMAvailable(context.Background(), PNPMSettings{})).To(Succeed())
			Expect(exec.LookPath("pnpm")).To(Equal(want))
			Expect(exec.LookPath("node")).To(Equal(node))
		})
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

		It("uses XDG_DATA_HOME, then ~/.local/share elsewhere", func() {
			Expect(miseShimDirs("linux", env(map[string]string{"XDG_DATA_HOME": "X", "LOCALAPPDATA": "L"}), "H")).To(Equal([]string{
				filepath.Join("X", "mise", "shims"),
				filepath.Join("H", ".local", "share", "mise", "shims"),
			}))
		})
	})
})
