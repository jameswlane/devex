package agentapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// snapshot lists every path under root with its size and mode.
func snapshot(root string) []string {
	var entries []string
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		info, _ := d.Info()
		entries = append(entries, path+"|"+info.Mode().String()+"|"+string(rune(info.Size())))
		return nil
	})
	sort.Strings(entries)
	return entries
}

var _ = Describe("ValidateConfig", func() {
	var settings config.CrossPlatformSettings

	BeforeEach(func() {
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		settings = config.CrossPlatformSettings{HomeDir: home}
	})

	// writeApp adds an application to the user's configuration, where
	// ValidateConfig reads it from.
	writeApp := func(name, provider, extra string) string {
		file := filepath.Join(settings.GetUserConfigDir(), "applications", "tools", name+".yaml")
		Expect(os.MkdirAll(filepath.Dir(file), 0o750)).To(Succeed())
		content := fmt.Sprintf("name: %s\ndescription: %s\ncategory: tools\n%sinstall:\n  - provider: %s\n    platforms: [linux]\n    %s:\n      packages: [%s]\n", name, name, extra, provider, provider, name)
		Expect(os.WriteFile(file, []byte(content), 0o600)).To(Succeed())
		return file
	}

	It("is valid with an empty diagnostics list, not null, for a clean application set", func() {
		writeApp("git", "apt", "")
		result, err := agentapi.ValidateConfig(context.Background(), settings, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Valid).To(BeTrue())

		data, err := json.Marshal(result)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).To(ContainSubstring(`"diagnostics":[]`))
	})

	It("reports unknown methods and cycles with stable categories", func() {
		writeApp("a", "apt", "depends_on: [b]\n")
		writeApp("b", "apt", "depends_on: [a]\n")
		unknown := writeApp("c", "aptt", "")
		result, err := agentapi.ValidateConfig(context.Background(), settings, false)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Valid).To(BeFalse())
		Expect(result.Errors).To(Equal(2))
		Expect(result.Diagnostics).To(ContainElements(
			And(HaveField("Category", config.CategoryDependencyCycle), HaveField("Field", "linux.depends_on")),
			And(HaveField("Category", config.CategoryInstallMethodUnknown), HaveField("File", unknown), HaveField("Field", "install[0].provider")),
		))
	})

	Describe("the applications list in the CLI config file (#1450)", func() {
		BeforeEach(func() {
			DeferCleanup(types.PinCatalogOSForTesting("linux"))
			viper.Reset()
			DeferCleanup(viper.Reset)
			writeApp("git", "apt", "")
			settings.ApplicationOverrides = []types.CrossPlatformApp{
				{Name: "git", Install: []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"git"}}}}},
			}
		})
		load := func(content string) string {
			file := filepath.Join(settings.HomeDir, "config.yaml")
			Expect(os.WriteFile(file, []byte(content), 0o600)).To(Succeed())
			viper.SetConfigFile(file)
			Expect(viper.ReadInConfig()).To(Succeed())
			return file
		}

		DescribeTable("reports what an install reports, once", func(content string) {
			file := load(content)
			_, _, installErr := agentapi.SelectApplications(context.Background(), settings, agentapi.PlanRequest{})
			Expect(installErr).To(HaveOccurred())

			result, err := agentapi.ValidateConfig(context.Background(), settings, false)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Valid).To(BeFalse())
			Expect(result.Diagnostics).To(HaveLen(1))
			Expect(result.Diagnostics[0].File).To(Equal(file))
			Expect(installErr.Error()).To(HaveSuffix(result.Diagnostics[0].Message))
		},
			Entry("an unknown field in an install option", "applications:\n  - name: my-tool\n    install:\n      - provider: apt\n        nonsense: true\n        apt:\n          packages: [my-tool]\n"),
			Entry("an unknown application", "applications: [git, no-such-app]\n"),
			Entry("an unknown provider", "applications:\n  - name: my-tool\n    install:\n      - provider: aptt\n        aptt:\n          packages: [my-tool]\n"),
			Entry("a plugin command with an invalid minimum version", "applications:\n  - name: my-tool\n    install:\n      - provider: plugin\n        platforms: [linux]\n        plugin:\n          packages: [package-manager-docker, ensure-installed]\n          options:\n            uninstall_command: package-manager-docker@invalid remove-engine\n"),
			Entry("a list that is not one", "applications: {git: true}\n"),
			Entry("a list with no value", "applications:\n"),
		)

		DescribeTable("refuses an unknown platform for maintenance", func(request agentapi.PlanRequest) {
			load("applications:\n  - name: typo-app\n    category: tools\n    install: [{provider: apt, platforms: [ubunut], apt: {packages: [typo]}}]\n")
			_, _, err := agentapi.SelectRequestedApplications(GinkgoT().Context(), settings, request)
			Expect(err).To(MatchError(And(ContainSubstring("typo-app"), ContainSubstring("ubunut"))))
			Expect(agentapi.APIError(err).Category).To(Equal("unsupported_platform"))
		}, Entry("configured", agentapi.PlanRequest{}), Entry("named", agentapi.PlanRequest{Names: []string{"typo-app"}}), Entry("category", agentapi.PlanRequest{Categories: []string{"tools"}}))

		It("still refuses a missing provider next to an unknown platform", func() {
			load("applications:\n  - name: bad\n    category: tools\n    install: [{platforms: [ubunut]}]\n")
			_, err := agentapi.PlanInstall(GinkgoT().Context(), settings, agentapi.PlanRequest{})
			Expect(err).To(MatchError(And(ContainSubstring("bad"), ContainSubstring("needs a provider"))))
		})

		It("reports an unknown platform once in validation and installation plans", func() {
			file := load("applications:\n  - name: typo-app\n    category: tools\n    install: [{provider: apt, platforms: [ubunut], apt: {packages: [typo]}}]\n")
			result, err := agentapi.ValidateConfig(GinkgoT().Context(), settings, true)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Valid).To(BeTrue(), "%v", result.Diagnostics)
			Expect(result.Diagnostics).To(ConsistOf(And(HaveField("Severity", agentapi.SeverityWarning), HaveField("File", file), HaveField("Field", "applications[0].install[0].platforms[0]"))))
			for _, request := range []agentapi.PlanRequest{{}, {Names: []string{"typo-app", "typo-app"}}, {Categories: []string{"tools"}}} {
				plan, err := agentapi.PlanInstall(GinkgoT().Context(), settings, request)
				Expect(err).NotTo(HaveOccurred())
				Expect(plan.Apps).To(BeEmpty())
				Expect(plan.Warnings).To(ConsistOf(And(ContainSubstring("typo-app"), ContainSubstring("platforms"), ContainSubstring("ubunut"), ContainSubstring("ubuntu"))))
			}
		})

		It("accepts names and definitions, and reports a key decoding ignores", func() {
			file := load("applications:\n  - git\n  - name: my-tool\n    descriptionn: typo\n    install:\n      - provider: apt\n        apt:\n          packages: [my-tool]\n")
			unknown := func(severity config.Severity) OmegaMatcher {
				return ConsistOf(agentapi.Diagnostic{Severity: severity, Category: agentapi.CategorySchema, File: file, Field: "applications[1].descriptionn", Message: "Unknown field (line 4, column 5)"})
			}
			result, err := agentapi.ValidateConfig(context.Background(), settings, false)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Valid).To(BeTrue())
			Expect(result.Diagnostics).To(unknown(agentapi.SeverityWarning))
			result, err = agentapi.ValidateConfig(context.Background(), settings, true)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Valid).To(BeFalse())
			Expect(result.Diagnostics).To(unknown(agentapi.SeverityError))
		})

		It("reports a bad key in each file when both are at the same position", func() {
			const list = "applications:\n  - name: %s\n    install:\n      - provider: apt\n        %s: true\n        apt:\n          packages: [%s]\n"
			legacy := filepath.Join(settings.GetUserConfigDir(), "applications.yaml")
			Expect(os.WriteFile(legacy, fmt.Appendf(nil, list, "other", "legacy_unknown", "other"), 0o600)).To(Succeed())
			file := load(fmt.Sprintf(list, "mine", "inline_unknown", "mine"))
			result, err := agentapi.ValidateConfig(context.Background(), settings, true)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Diagnostics).To(ContainElements(
				HaveField("File", legacy),
				And(HaveField("File", file), HaveField("Message", ContainSubstring("inline_unknown"))),
			))
		})

		It("isn't refused for a catalog entry outside the list with a malformed plugin command", func() {
			settings.ApplicationOverrides = append(settings.ApplicationOverrides, types.CrossPlatformApp{
				Name: "broken", Install: []types.InstallOption{{Provider: "plugin", Platforms: []string{"linux"}, Config: map[string]any{
					"packages": []string{"package-manager-docker", "ensure-installed"},
					"options":  map[string]any{"uninstall_command": "package-manager-docker@badver remove-engine"},
				}}},
			})
			load("applications: [git]\n")
			apps, _, _, err := agentapi.ConfiguredApplications(context.Background(), settings)
			Expect(err).NotTo(HaveOccurred())
			Expect(apps).To(ConsistOf(HaveField("Name", "git")))
		})

		DescribeTable("reports an unknown key however the list is written", func(name, content string) {
			file := filepath.Join(settings.HomeDir, name)
			Expect(os.WriteFile(file, []byte(content), 0o600)).To(Succeed())
			viper.SetConfigFile(file)
			Expect(viper.ReadInConfig()).To(Succeed())
			result, err := agentapi.ValidateConfig(context.Background(), settings, true)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Diagnostics).To(ConsistOf(And(
				HaveField("Severity", agentapi.SeverityError), HaveField("File", file),
				HaveField("Field", "applications[0].descriptionn"), HaveField("Message", HavePrefix("Unknown field")))))
		},
			Entry("TOML", "config.toml", "[[applications]]\nname = 'my-tool'\ndescriptionn = 'typo'\n[[applications.install]]\nprovider = 'script'\n[applications.install.script.options]\ncommand = 'true'\n"),
			Entry("JSON", "config.json", `{"applications": [{"name": "my-tool", "descriptionn": "typo", "install": [{"provider": "script", "script": {"options": {"command": "true"}}}]}]}`),
			Entry("an aliased entry", "config.yaml", "x-tool: &tool\n  name: my-tool\n  descriptionn: typo\n  install:\n    - provider: script\n      script: {options: {command: 'true'}}\napplications: [*tool]\n"),
			Entry("an aliased list", "config.yaml", "x-tools: &tools\n  - name: my-tool\n    descriptionn: typo\n    install:\n      - provider: script\n        script: {options: {command: 'true'}}\napplications: *tools\n"),
		)

		It("ignores the case of keys, as loading the file does", func() {
			load("Applications:\n  - Name: my-tool\n    Description: d\n    Install:\n      - Provider: script\n        script: {options: {command: 'true'}}\n")
			result, err := agentapi.ValidateConfig(context.Background(), settings, true)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Diagnostics).To(BeEmpty())
		})

		It("keeps the names of aliases as written, and the positions in the file (#849)", func() {
			const aliases = "applications:\n  - name: my-tool\n    description: d\n    install: [{provider: script, platforms: [linux], script: {options: {command: 'true'}}}]\n    hooks:\n      post_install:\n        - alias: {ll: ls -l, LL: ls -la, gS: git status}\n"
			load(aliases)
			result, err := agentapi.ValidateConfig(context.Background(), settings, true)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Diagnostics).To(BeEmpty())
			apps, _, _, err := agentapi.ConfiguredApplications(context.Background(), settings)
			Expect(err).NotTo(HaveOccurred())
			Expect(apps[0].Hooks.PostInstall[0].Alias).To(Equal(map[string]string{"ll": "ls -l", "LL": "ls -la", "gS": "git status"}))

			load(aliases + "        - nonsense: true\n")
			_, _, _, err = agentapi.ConfiguredApplications(context.Background(), settings)
			Expect(err).To(MatchError(ContainSubstring("line 8")))
		})

		Describe("error positions for malformed inline applications (#1539)", func() {
			const issueFixture = "# one\n# two\n# three\nstack: {}\n\napplications:\n  - git\n  - name: my-tool\n    install:\n      - provider: apt\n        nonsense: true\n        apt:\n          packages: [my-tool]\n"

			It("reports the file line and column for the issue's exact file through ConfiguredApplications and ValidateConfig", func() {
				file := load(issueFixture)
				_, _, _, cfgErr := agentapi.ConfiguredApplications(context.Background(), settings)
				Expect(cfgErr).To(HaveOccurred())
				Expect(cfgErr.Error()).To(ContainSubstring(`unknown field "nonsense" in install option for provider "apt" (line 11, column 9)`))

				result, err := agentapi.ValidateConfig(context.Background(), settings, false)
				Expect(err).NotTo(HaveOccurred())
				Expect(result.Valid).To(BeFalse())
				Expect(result.Diagnostics).To(ConsistOf(And(
					HaveField("File", file),
					HaveField("Message", ContainSubstring("(line 11, column 9)")),
				)))
			})

			DescribeTable("reports real file positions for malformed entries in YAML config files",
				func(content string, expected ...string) {
					file := load(content)
					_, _, _, cfgErr := agentapi.ConfiguredApplications(context.Background(), settings)
					Expect(cfgErr).To(HaveOccurred())
					for _, want := range expected {
						Expect(cfgErr.Error()).To(ContainSubstring(want))
					}

					result, err := agentapi.ValidateConfig(context.Background(), settings, false)
					Expect(err).NotTo(HaveOccurred())
					Expect(result.Valid).To(BeFalse())
					matchers := make([]OmegaMatcher, 0, len(expected)+2)
					matchers = append(matchers, HaveField("File", file), HaveField("Field", HavePrefix("applications")))
					for _, want := range expected {
						matchers = append(matchers, HaveField("Message", ContainSubstring(want)))
					}
					Expect(result.Diagnostics).To(ContainElement(And(matchers...)))
				},
				Entry("packages as a mapping",
					"# header\nstack: {}\napplications:\n  - name: my-tool\n    install:\n      - provider: apt\n        apt:\n          packages:\n            a: b\n",
					"packages must be a list of strings (line 9)",
				),
				Entry("multiple yaml.v3 type errors in one entry",
					"# header\nstack: {}\napplications:\n  - name: my-tool\n    default:\n      nested: true\n    depends_on:\n      nested: true\n    install:\n      - provider: apt\n        apt:\n          packages: [my-tool]\n",
					"line 6: cannot unmarshal !!map into bool",
					"line 8: cannot unmarshal !!map into []string",
				),
				Entry("an entry after an anchor and alias",
					"x-base: &base\n  provider: apt\n  apt:\n    packages: [git]\n\napplications:\n  - name: ok-tool\n    install:\n      - *base\n  - name: bad-tool\n    install:\n      - provider: apt\n        nonsense: true\n        apt:\n          packages: [bad-tool]\n",
					"(line 13, column 9)",
				),
				Entry("an entry merged with << and mixed-case keys",
					"x-base: &base\n  Provider: apt\n  Nonsense: true\n\nApplications:\n  - Name: bad-tool\n    Install:\n      - <<: *base\n        apt:\n          packages: [bad-tool]\n",
					"(line 3, column 3)",
				),
			)

			DescribeTable("omits every position when Viper's value differs from the config file",
				func(override any, expected ...string) {
					load("applications:\n  - git\n")
					viper.Set("applications", override)

					_, _, _, cfgErr := agentapi.ConfiguredApplications(context.Background(), settings)
					Expect(cfgErr).To(HaveOccurred())
					for _, want := range expected {
						Expect(cfgErr.Error()).To(ContainSubstring(want))
					}
					Expect(cfgErr.Error()).NotTo(MatchRegexp(`\(line \d+|line \d+:`))

					result, err := agentapi.ValidateConfig(context.Background(), settings, false)
					Expect(err).NotTo(HaveOccurred())
					Expect(result.Valid).To(BeFalse())
					Expect(result.Diagnostics).To(HaveLen(1))
					Expect(result.Diagnostics[0].Message).NotTo(MatchRegexp(`\(line \d+|line \d+:`))
				},
				Entry("unknown install option field",
					[]any{map[string]any{"name": "my-tool", "install": []any{map[string]any{"provider": "apt", "nonsense": true, "apt": map[string]any{"packages": []any{"my-tool"}}}}}},
					`unknown field "nonsense" in install option for provider "apt"`,
				),
				Entry("packages as a mapping",
					[]any{map[string]any{"name": "my-tool", "install": []any{map[string]any{"provider": "apt", "apt": map[string]any{"packages": map[string]any{"a": "b"}}}}}},
					"packages must be a list of strings",
				),
				Entry("multiple yaml.v3 type errors",
					[]any{map[string]any{"name": "my-tool", "default": map[string]any{"a": 1}, "depends_on": map[string]any{"b": 2}, "install": []any{map[string]any{"provider": "apt", "apt": map[string]any{"packages": []any{"my-tool"}}}}}},
					"cannot unmarshal !!map into bool",
					"cannot unmarshal !!map into []string",
				),
				Entry("non-list applications value",
					map[string]any{"git": true},
					"applications must be a list:",
					"cannot unmarshal !!map into []yaml.Node",
				),
				Entry("installed_ids validation still fires without a position",
					[]any{map[string]any{"name": "my-tool", "install": []any{map[string]any{"provider": "winget", "winget": map[string]any{"packages": []any{"a", "b"}, "installed_ids": []any{"c"}}}}}},
					"installed_ids needs exactly one entry in packages",
				),
			)

			It("preserves user field text that resembles a line number during fallback", func() {
				load("applications:\n  - git\n")
				viper.Set("applications", []any{map[string]any{
					"name": "my-tool",
					"install": []any{map[string]any{
						"provider":               "apt",
						"bad (line 3, column 4)": true,
						"apt":                    map[string]any{"packages": []any{"my-tool"}},
					}},
				}})
				_, _, _, cfgErr := agentapi.ConfiguredApplications(context.Background(), settings)
				Expect(cfgErr).To(HaveOccurred())
				Expect(cfgErr.Error()).To(Equal(`invalid application definition: unknown field "bad (line 3, column 4)" in install option for provider "apt"`))
			})

			It("keeps Viper's effective value for octal-like scalars while still reporting file positions", func() {
				load("applications:\n  - name: 0123\n    install:\n      - provider: apt\n        platforms: [linux]\n        apt:\n          packages: [demo]\n")
				resolved, _, present, cfgErr := agentapi.ConfiguredApplications(context.Background(), settings)
				Expect(cfgErr).NotTo(HaveOccurred())
				Expect(present).To(BeTrue())
				Expect(resolved).To(HaveLen(1))
				Expect(resolved[0].Name).To(Equal("83"))

				load("# header\napplications:\n  - name: 0123\n    install:\n      - provider: apt\n        nonsense: true\n        apt:\n          packages: [demo]\n")
				_, _, _, badErr := agentapi.ConfiguredApplications(context.Background(), settings)
				Expect(badErr).To(HaveOccurred())
				Expect(badErr.Error()).To(ContainSubstring("(line 6, column 9)"))
			})

			It("omits positions and keeps Viper values when the config file changes on disk after load", func() {
				file := load("applications:\n  - name: loaded-app\n    install:\n      - provider: apt\n        nonsense: true\n        apt:\n          packages: [loaded-app]\n")
				Expect(os.WriteFile(file, []byte("# rewritten\n# later\napplications:\n  - name: other-app\n    install:\n      - provider: apt\n        nonsense: true\n        apt:\n          packages: [other-app]\n"), 0o600)).To(Succeed())

				_, _, _, cfgErr := agentapi.ConfiguredApplications(context.Background(), settings)
				Expect(cfgErr).To(HaveOccurred())
				Expect(cfgErr.Error()).To(Equal(`invalid application definition: unknown field "nonsense" in install option for provider "apt"`))
			})

			It("reports every malformed entry when none of them decodes, while an install names the first", func() {
				load("applications:\n  - name: one\n    install:\n      - provider: apt\n        apt:\n          packages: {a: b}\n  - name: two\n    descriptionn: typo\n    depends_on: {nested: true}\n  - 42\n")

				_, _, _, installErr := agentapi.ConfiguredApplications(context.Background(), settings)
				Expect(installErr).To(MatchError(ContainSubstring("packages must be a list of strings (line 6)")))

				result, err := agentapi.ValidateConfig(context.Background(), settings, false)
				Expect(err).NotTo(HaveOccurred())
				Expect(result.Diagnostics).To(ConsistOf(
					HaveField("Message", ContainSubstring("packages must be a list of strings (line 6)")),
					HaveField("Field", "applications[1].descriptionn"),
					HaveField("Message", ContainSubstring("line 9: cannot unmarshal !!map into []string")),
					HaveField("Message", ContainSubstring("applications entries must be app names or definitions")),
				))
			})

			It("gives the position in a JSON config file, which is the one in the user's file", func() {
				file := filepath.Join(settings.HomeDir, "config.json")
				Expect(os.WriteFile(file, []byte("{\n  \"applications\": [\n    {\"name\": \"my-tool\",\n     \"install\": [{\"provider\": \"apt\",\n       \"nonsense\": true, \"apt\": {\"packages\": [\"my-tool\"]}}]}\n  ]\n}\n"), 0o600)).To(Succeed())
				viper.SetConfigFile(file)
				Expect(viper.ReadInConfig()).To(Succeed())
				_, _, _, cfgErr := agentapi.ConfiguredApplications(context.Background(), settings)
				Expect(cfgErr).To(MatchError(ContainSubstring(`unknown field "nonsense" in install option for provider "apt" (line 5, column 8)`)))
			})

			It("keeps checking later decodable inline entries and entries failing app.Validate while installs still refuse", func() {
				load("applications:\n  - name: broken-first\n    install:\n      - provider: apt\n        nonsense: true\n        apt:\n          packages: [broken-first]\n  - name: later-app\n    install:\n      - provider: aptt\n        aptt:\n          packages: [later-app]\n  - name: win-only\n    install:\n      - provider: winget\n        platforms: [windows]\n        winget:\n          packages: [Win.Only]\n")

				_, _, _, installErr := agentapi.ConfiguredApplications(context.Background(), settings)
				Expect(installErr).To(HaveOccurred())
				Expect(installErr.Error()).To(ContainSubstring(`unknown field "nonsense"`))

				result, err := agentapi.ValidateConfig(context.Background(), settings, false)
				Expect(err).NotTo(HaveOccurred())
				Expect(result.Valid).To(BeFalse())
				Expect(result.Diagnostics).To(ConsistOf(
					And(HaveField("Field", "applications[0].install[0].nonsense"), HaveField("Message", Equal(installErr.Error()))),
					And(HaveField("Category", config.CategoryInstallMethodUnknown), HaveField("Message", ContainSubstring(`unknown provider "aptt"`))),
					HaveField("Message", ContainSubstring("win-only is not supported on linux")),
				))
			})
		})
	})

	It("returns the context error when cancelled", func() {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := agentapi.ValidateConfig(ctx, settings, false)
		Expect(err).To(MatchError(context.Canceled))
	})

	It("doesn't write anything", func() {
		Expect(config.WriteDefaultConfig(settings.GetConfigDir())).To(Succeed())
		before := snapshot(settings.HomeDir)

		_, err := agentapi.ValidateConfig(context.Background(), settings, true)
		Expect(err).NotTo(HaveOccurred())

		Expect(snapshot(settings.HomeDir)).To(Equal(before))
		_, statErr := os.Stat(filepath.Join(settings.HomeDir, ".local", "state"))
		Expect(os.IsNotExist(statErr)).To(BeTrue(), "validation must not create state")
	})
})
