package main_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	main "github.com/jameswlane/devex/packages/package-manager-mise"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
)

var _ = Describe("Mise plugin schema, settings, and write_targets (#616, #860)", func() {
	var plugin *main.MisePlugin

	BeforeEach(func() {
		plugin = main.NewMisePlugin()
		plugin.InitLogger(sdk.NewDefaultLogger(false))
		GinkgoT().Setenv("MISE_LOCAL", "0")
	})

	Describe("manifest and schema", func() {
		It("advertises requires: [mise] and schemas: [item, settings]", func() {
			info := plugin.Info()
			Expect(info.Requires).To(Equal([]string{"mise"}))
			Expect(info.Schemas).To(Equal([]string{"item", "settings"}))
			Expect(info.Capabilities).To(ContainElement(sdk.CapabilityBatchInstall))
		})

		It("emits strict item and settings JSON Schemas rejecting legacy packages/options and unknown settings", func() {
			doc := plugin.Schema()
			props := doc["properties"].(map[string]any)

			itemSchema := props["item"].(map[string]any)
			Expect(itemSchema["additionalProperties"]).To(BeFalse())
			itemProps := itemSchema["properties"].(map[string]any)
			Expect(itemProps).To(HaveKey("tools"))
			Expect(itemProps).To(HaveKey("global"))
			Expect(itemProps).To(HaveKey("runtime_deps"))
			Expect(itemProps).NotTo(HaveKey("packages"))
			Expect(itemProps).NotTo(HaveKey("options"))

			settingsSchema := props["settings"].(map[string]any)
			Expect(settingsSchema["additionalProperties"]).To(BeFalse())
			settingsProps := settingsSchema["properties"].(map[string]any)
			Expect(settingsProps).To(HaveKey("settings"))
			Expect(settingsProps).To(HaveKey("write_targets"))
			Expect(settingsProps).To(HaveKey("trusted_config_paths"))
			Expect(settingsProps).To(HaveKey("shell_activation"))
			Expect(settingsProps).To(HaveKey("enabled"))
		})

		It("marks the repositories and URLs mise downloads from (#1470)", func() {
			properties := plugin.Schema()["properties"].(map[string]any)
			item := properties["item"].(map[string]any)
			Expect(item[sdk.AnnotationOperandSources]).To(Equal(map[string]any{
				"install": "tool", "ensure-installed": "tool", "upgrade": "tool",
			}))
			Expect(item[sdk.AnnotationDescribedSources]).To(Equal([]string{"install", "ensure-installed"}))
			tools := item["properties"].(map[string]any)["tools"].(map[string]any)["items"].(map[string]any)
			tool := tools["properties"].(map[string]any)["tool"].(map[string]any)
			Expect(tool).To(HaveKeyWithValue(sdk.AnnotationSource, "tool"))
			Expect(tool).To(HaveKeyWithValue(sdk.AnnotationSourceParts, map[string]any{"prefix": "backend", "options": "backend_options"}))
			settings := properties["settings"].(map[string]any)["properties"].(map[string]any)["settings"].(map[string]any)
			Expect(settings).To(HaveKeyWithValue(sdk.AnnotationSource, "url"))
		})

		It("constrains settings keys in the schema the way the plugin checks them (#906)", func() {
			settingsSchema := plugin.Schema()["properties"].(map[string]any)["settings"].(map[string]any)
			settings := settingsSchema["properties"].(map[string]any)["settings"].(map[string]any)
			names, ok := settings["propertyNames"].(map[string]any)
			Expect(ok).To(BeTrue(), "settings.settings declares propertyNames")
			pattern := regexp.MustCompile(names["pattern"].(string))
			Expect(pattern.MatchString("experimental")).To(BeTrue())
			Expect(pattern.MatchString("python.compile")).To(BeTrue())
			Expect(pattern.MatchString("bad key!")).To(BeFalse())
			Expect(pattern.MatchString("trailing.")).To(BeFalse())
		})
	})

	Describe("settings forwarding via MISE_* environment variables", func() {
		It("forwards settings and trusted_config_paths to mise invocations", func() {
			testhost.SkipOnWindows(GinkgoT(), "this covers the POSIX install path, which runs sh")
			binDir := GinkgoT().TempDir()
			logFile := filepath.Join(GinkgoT().TempDir(), "env.log")
			script := fmt.Sprintf(`#!/bin/sh
printf 'EXP=%%s\nJOBS=%%s\nPY=%%s\nTRUSTED=%%s\nARGS=%%s\n' "${MISE_EXPERIMENTAL:-}" "${MISE_JOBS:-}" "${MISE_PYTHON_COMPILE:-}" "${MISE_TRUSTED_CONFIG_PATHS:-}" "$*" > %q
`, logFile)
			Expect(os.WriteFile(filepath.Join(binDir, "mise"), []byte(script), 0o755)).To(Succeed())
			GinkgoT().Setenv("PATH", binDir)
			GinkgoT().Setenv("MISE_TRUSTED_CONFIG_PATHS", "")

			home := GinkgoT().TempDir()
			testhost.SetHome(GinkgoT(), home)

			req := sdktest.NewRequest(sdk.CommandInstall).
				Item(main.MiseItem{ID: "Go", Tools: []main.MiseToolSpec{{Tool: "go", Version: "latest"}}}).
				Settings(main.MiseSettings{
					Settings: map[string]any{
						"experimental":   true,
						"jobs":           4,
						"python.compile": false,
					},
					TrustedConfigPaths: []string{"~/work", "/opt/projects"},
				}).
				Build()

			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())

			content, err := os.ReadFile(logFile)
			Expect(err).NotTo(HaveOccurred())
			text := string(content)
			Expect(text).To(ContainSubstring("EXP=true\n"))
			Expect(text).To(ContainSubstring("JOBS=4\n"))
			Expect(text).To(ContainSubstring("PY=false\n"))
			Expect(text).To(ContainSubstring("TRUSTED=" + filepath.Join(home, "work") + string(os.PathListSeparator) + "/opt/projects\n"))
			Expect(text).To(ContainSubstring("ARGS=use --global go@latest\n"))
		})

		It("rejects invalid setting keys and path traversal in trusted_config_paths and write_targets", func() {
			_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).
				Item(main.MiseItem{ID: "Go", Tools: []main.MiseToolSpec{{Tool: "go", Version: "latest"}}}).
				Settings(main.MiseSettings{
					Settings: map[string]any{"bad;key": true},
				}).
				Build())
			Expect(err).To(MatchError(ContainSubstring("invalid mise setting key")))

			_, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).
				Item(main.MiseItem{ID: "Go", Tools: []main.MiseToolSpec{{Tool: "go", Version: "latest"}}}).
				Settings(main.MiseSettings{
					TrustedConfigPaths: []string{"/tmp/../etc"},
				}).
				Build())
			Expect(err).To(MatchError(ContainSubstring("path traversal")))

			_, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).
				Item(main.MiseItem{ID: "Go", Tools: []main.MiseToolSpec{{Tool: "go", Version: "latest"}}}).
				Settings(main.MiseSettings{
					WriteTargets: &main.MiseWriteTargets{Tools: "~/../etc/tools.toml"},
				}).
				Build())
			Expect(err).To(MatchError(ContainSubstring("path traversal")))
		})
	})

	Describe("write_targets (#616)", func() {
		It("passes --path on install and uninstall when settings.write_targets.tools is configured", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "mise")
			home := GinkgoT().TempDir()
			testhost.SetHome(GinkgoT(), home)
			target := filepath.Join(home, ".config", "mise", "conf.d", "tools.toml")

			settings := main.MiseSettings{
				WriteTargets: &main.MiseWriteTargets{Tools: "~/.config/mise/conf.d/tools.toml"},
			}
			item := main.MiseItem{ID: "Node.js", Tools: []main.MiseToolSpec{{Tool: "node", Version: "24"}}}

			_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).
				Item(item).Settings(settings).Build())
			Expect(err).NotTo(HaveOccurred())

			_, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandUninstall).
				Item(item).Settings(settings).Build())
			Expect(err).NotTo(HaveOccurred())

			Expect(recorder.Calls("mise")).To(Equal([]sdktest.Call{
				{Args: []string{"use", "--path", target, "node@24"}},
				{Args: []string{"unuse", "--yes", "--path", target, "node"}},
			}))
		})

		It("discovers a user's custom global write_targets file via mise config ls --json on uninstall (#616)", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "mise")
			customTarget := filepath.Join(GinkgoT().TempDir(), "conf.d", "tools.toml")
			recorder.Script("mise", globalPinsArgs(), sdktest.Response{Stdout: configWithTools(customTarget, "node")})

			item := main.MiseItem{ID: "Node.js", Tools: []main.MiseToolSpec{{Tool: "node", Version: "24"}}}
			_, err := sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandUninstall, item))
			Expect(err).NotTo(HaveOccurred())

			Expect(recorder.Calls("mise")).To(Equal([]sdktest.Call{
				{Args: globalPinsArgs()},
				{Args: []string{"unuse", "--yes", "--path", customTarget, "node"}},
			}))
		})
	})

	Describe("shell_activation", func() {
		It("does not touch shell rc files during ensure-installed when shell_activation is false", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "which")
			home := GinkgoT().TempDir()
			testhost.SetHome(GinkgoT(), home)
			bash := filepath.Join(GinkgoT().TempDir(), "bash")
			Expect(os.WriteFile(bash, []byte("#!/bin/sh\nexit 0\n"), 0o755)).To(Succeed())
			GinkgoT().Setenv("SHELL", bash)
			disabled := false

			resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandEnsureInstalled).
				Settings(main.MiseSettings{ShellActivation: &disabled}).
				Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(1))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusAlreadyInstalled))
			Expect(recorder.Calls("which")).To(HaveLen(1))
			Expect(filepath.Join(home, ".bashrc")).NotTo(BeAnExistingFile())
		})
	})

	Describe("CLI operand compatibility for plugin run and starter templates", func() {
		It("accepts positional CLI operands via RequestFromArgs", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "mise")
			recorder.Script("mise", globalPinsArgs(), sdktest.Response{
				Stdout: configWithTools("config.toml", "kubectl", "helm"),
			})
			req, err := sdk.RequestFromArgs(sdk.CommandUpgrade, []string{"kubectl@1.37", "helm@3.19"})
			Expect(err).NotTo(HaveOccurred())

			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(2))
			Expect(strings.Join(recorder.Calls("mise")[1].Args, " ")).To(Equal("upgrade --global kubectl@1.37 helm@3.19"))
		})
	})
})

var _ = Describe("Catalog items from package operands", func() {
	plugin := main.NewMisePlugin()
	DescribeTable("returns provider fields without running the package manager", func(ctx SpecContext, operand, want string) {
		Expect(plugin.Info().HasCommand(sdk.CommandItemFromOperand)).To(BeTrue())
		Expect(sdk.PluginOperationPrivilege(plugin.Info(), sdk.NewRequest(sdk.CommandItemFromOperand))).To(BeNil())
		req, err := sdk.RequestFromArgs(sdk.CommandItemFromOperand, []string{operand})
		Expect(err).NotTo(HaveOccurred())
		resp, err := sdktest.RunProvider(ctx, plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(1))
		Expect(resp.Results[0].Item).To(Equal(operand))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusPlanned))
		Expect(resp.Results[0].Data).To(MatchJSON(want))
	},
		Entry("go@1.25", "go@1.25", `{"tools":[{"tool":"go","version":"1.25"}]}`),
		Entry("npm:@scope/tool@1.2", "npm:@scope/tool@1.2", `{"tools":[{"tool":"@scope/tool","backend":"npm","version":"1.2"}]}`),
		Entry("npm:@scope/tool", "npm:@scope/tool", `{"tools":[{"tool":"@scope/tool","backend":"npm"}]}`),
	)
	It("rejects an invalid operand", func(ctx SpecContext) {
		req, err := sdk.RequestFromArgs(sdk.CommandItemFromOperand, []string{"npm:@broken"})
		Expect(err).NotTo(HaveOccurred())
		_, err = sdktest.RunProvider(ctx, plugin, req)
		Expect(err).To(HaveOccurred())
	})
})
