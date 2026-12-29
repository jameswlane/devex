package agentapi_test

import (
	"context"
	"encoding/json"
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

	It("is valid with an empty diagnostics list, not null, for a clean application set", func() {
		settings.ApplicationOverrides = []types.CrossPlatformApp{
			{Name: "git", Install: []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"git"}}}}},
		}
		result, err := agentapi.ValidateConfig(context.Background(), settings, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Valid).To(BeTrue())

		data, err := json.Marshal(result)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).To(ContainSubstring(`"diagnostics":[]`))
	})

	It("reports unknown methods and cycles with stable categories", func() {
		settings.ApplicationOverrides = []types.CrossPlatformApp{
			{Name: "A", DependsOn: []string{"B"}, Install: []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"a"}}}}},
			{Name: "B", DependsOn: []string{"A"}, Install: []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"b"}}}}},
			{Name: "C", Install: []types.InstallOption{{Provider: "aptt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"c"}}}}},
		}
		result, err := agentapi.ValidateConfig(context.Background(), settings, false)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Valid).To(BeFalse())
		Expect(result.Errors).To(Equal(2))
		Expect(result.Diagnostics).To(ContainElements(
			And(HaveField("Category", agentapi.CategoryDependencyCycle), HaveField("Field", "linux.depends_on")),
			And(HaveField("Category", agentapi.CategoryInstallMethodUnknown), HaveField("File", "C"), HaveField("Field", "install[0].provider")),
		))
	})

	Describe("the applications list in the CLI config file (#1450)", func() {
		BeforeEach(func() {
			DeferCleanup(types.PinCatalogOSForTesting("linux"))
			viper.Reset()
			DeferCleanup(viper.Reset)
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
			Entry("a list that is not one", "applications: {git: true}\n"),
			Entry("a list with no value", "applications:\n"),
		)

		It("accepts names and definitions, and reports a key decoding ignores", func() {
			file := load("applications:\n  - git\n  - name: my-tool\n    descriptionn: typo\n    install:\n      - provider: apt\n        apt:\n          packages: [my-tool]\n")
			unknown := func(severity agentapi.Severity) OmegaMatcher {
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
