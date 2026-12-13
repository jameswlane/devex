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
				{Args: []string{"add", "-g", "--allow-build=@google/gemini-cli", "@google/gemini-cli@latest"}},
			}))
		})

		It("reports pnpm already installed when invoked with no items", func() {
			resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandEnsureInstalled).Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{{Item: "pnpm", Status: sdk.StatusAlreadyInstalled}}))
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
			standalone := filepath.Join(GinkgoT().TempDir(), "pnpm-home")
			shims := filepath.Join(GinkgoT().TempDir(), "shims")
			want := stub(standalone, "pnpm")
			stub(shims, "pnpm")
			node := stub(shims, "node")
			GinkgoT().Setenv("PATH", standalone)
			GinkgoT().Setenv("MISE_SHIMS_DIR", shims)

			Expect((&PNPMPlugin{}).ensurePNPMAvailable(PNPMSettings{})).To(Succeed())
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
