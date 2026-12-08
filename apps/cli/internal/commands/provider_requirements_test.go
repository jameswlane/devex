package commands_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"
	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/commands"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var _ = Describe("Provider requirements (#862)", func() {
	var settings config.CrossPlatformSettings

	pin := func(goos string, detected platform.DetectionResult) {
		DeferCleanup(types.PinCatalogOSForTesting(goos))
		DeferCleanup(types.PinCatalogArchForTesting(detected.Architecture))
		DeferCleanup(types.PinCatalogPlatformForTesting(detected))
	}
	ubuntu := platform.DetectionResult{OS: "linux", Distribution: "ubuntu", DistributionLike: []string{"debian"}, Version: "24.04", Architecture: "amd64"}
	macos := platform.DetectionResult{OS: "darwin", Distribution: "macos", Version: "15.0", Architecture: "arm64"}
	windows := platform.DetectionResult{OS: "windows", Distribution: "windows", Version: "11", Architecture: "amd64"}

	selection := func(names ...string) []string {
		apps, _, err := agentapi.SelectApplications(context.Background(), settings, agentapi.PlanRequest{Names: names})
		Expect(err).NotTo(HaveOccurred())
		out := make([]string, 0, len(apps))
		for _, app := range apps {
			out = append(out, app.Name)
		}
		return out
	}

	catalogApp := func(name string) types.CrossPlatformApp {
		for _, app := range settings.GetAllApps() {
			if app.Name == name {
				return app
			}
		}
		Fail("no catalog app " + name)
		return types.CrossPlatformApp{}
	}

	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		homeDir := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), homeDir)
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", "")
		GinkgoT().Setenv("DEVEX_ENV", "dev")
		// No mise, docker or other tool on PATH: every requirement is missing.
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())
		settings = config.CrossPlatformSettings{HomeDir: homeDir}
		Expect(config.WriteDefaultConfig(settings.GetConfigDir())).To(Succeed())
		loaded, err := config.LoadCrossPlatformSettings(homeDir)
		Expect(err).NotTo(HaveOccurred())
		settings = loaded
	})

	It("plans mise before Node.js on a host without mise", func() {
		pin("linux", ubuntu)
		Expect(selection("Node.js")).To(Equal([]string{"mise", "Node.js"}))

		request, err := catalogApp("mise").SelectedOption().ResolvePackages()
		Expect(err).NotTo(HaveOccurred())
		Expect(request.Packages).To(Equal([]string{"package-manager-mise", "ensure-installed"}))

		plan, err := agentapi.PlanInstall(context.Background(), settings, agentapi.PlanRequest{Names: []string{"Node.js"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.DependencyOrder).To(Equal([]string{"mise", "Node.js"}))

		var out bytes.Buffer
		cmd := commands.NewRootCmd("test", mocks.NewMockRepository(), settings)
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs([]string{"install", "--dry-run", "Node.js"})
		Expect(cmd.Execute()).To(Succeed(), out.String())
		Expect(out.String()).To(ContainSubstring("Would install mise"))
		Expect(strings.Index(out.String(), "Would install mise")).To(BeNumerically("<", strings.Index(out.String(), "Would install Node.js")), out.String())
	})

	It("takes the requirement from the provider, not from the catalog entry", func() {
		pin("linux", ubuntu)
		DeferCleanup(types.PinProviderRequirementsForTesting(map[string][]string{}))
		Expect(selection("Node.js")).To(Equal([]string{"Node.js"}))
	})

	DescribeTable("plans Docker before a container database on every platform",
		func(goos string, detected platform.DetectionResult, wantProvider string) {
			pin(goos, detected)
			Expect(selection("PostgreSQL")).To(Equal([]string{"Docker", "PostgreSQL"}))
			Expect(catalogApp("Docker").SelectedOption().Provider).To(Equal(wantProvider))
		},
		Entry("Ubuntu: the Docker plugin installs Docker Engine", "linux", ubuntu, "plugin"),
		Entry("macOS: Docker Desktop through brew", "darwin", macos, "brew"),
		Entry("Windows: Docker Desktop through winget", "windows", windows, "winget"),
	)

	It("rejects a catalog entry that lists its provider's own tool", func() {
		pin("linux", ubuntu)
		dir := filepath.Join(settings.GetConfigDir(), "applications", "custom")
		Expect(os.MkdirAll(dir, 0o755)).To(Succeed())
		entry := types.CrossPlatformApp{
			Name: "Custom Tool", Category: "Custom", DependsOn: []string{"mise"},
			Install: []types.InstallOption{{
				Provider: "mise",
				Config:   map[string]any{"tools": []any{map[string]any{"tool": "custom-tool", "version": "latest"}}},
			}},
		}
		data, err := yaml.Marshal(entry)
		Expect(err).NotTo(HaveOccurred())
		Expect(os.WriteFile(filepath.Join(dir, "custom-tool.yaml"), data, 0o600)).To(Succeed())

		result, err := config.ValidateConfig(context.Background(), settings, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Valid).To(BeFalse())
		Expect(result.Diagnostics).To(ContainElement(HaveField("Message", ContainSubstring(`Remove "mise": the mise provider requires it`))))
	})

	It("keeps the shipped catalog free of provider-tool dependencies", func() {
		pin("linux", ubuntu)
		result, err := config.ValidateConfig(context.Background(), settings, true)
		Expect(err).NotTo(HaveOccurred())
		for _, diagnostic := range result.Diagnostics {
			Expect(diagnostic.Message).NotTo(ContainSubstring("provider requires it"), "%+v", diagnostic)
		}
	})

	It("mirrors the first-party plugins' manifest requires", func() {
		packages := filepath.Join("..", "..", "..", "..", "packages")
		manifests, err := filepath.Glob(filepath.Join(packages, "package-manager-*", "metadata.yaml"))
		Expect(err).NotTo(HaveOccurred())
		Expect(manifests).NotTo(BeEmpty())
		declared := map[string][]string{}
		for _, path := range manifests {
			data, err := os.ReadFile(path)
			Expect(err).NotTo(HaveOccurred())
			var manifest struct {
				Requires []string `yaml:"requires"`
			}
			Expect(yaml.Unmarshal(data, &manifest)).To(Succeed(), path)
			if len(manifest.Requires) > 0 {
				provider := strings.TrimPrefix(filepath.Base(filepath.Dir(path)), "package-manager-")
				declared[provider] = manifest.Requires
			}
		}
		Expect(types.FirstPartyProviderRequirementsForTesting()).To(Equal(declared))
	})

	Describe("uninstall", func() {
		var (
			repo *mocks.MockRepository
			out  bytes.Buffer
		)
		run := func(args ...string) error {
			out.Reset()
			viper.Set("dry-run", true)
			cmd := commands.NewUninstallCmd(repo, settings)
			cmd.SetOut(&out)
			cmd.SetErr(&out)
			cmd.SetArgs(args)
			return cmd.Execute()
		}

		BeforeEach(func() {
			pin("linux", ubuntu)
			repo = mocks.NewMockRepository()
			Expect(repo.SaveApp(types.AppConfig{BaseConfig: types.BaseConfig{Name: "mise"}, InstallMethod: "plugin", InstallCommand: "package-manager-mise ensure-installed", UninstallCommand: "package-manager-mise uninstall-mise"})).To(Succeed())
			Expect(repo.SaveApp(types.AppConfig{BaseConfig: types.BaseConfig{Name: "Node.js"}, InstallMethod: "mise", InstallCommand: "node@lts", UninstallCommand: "node"})).To(Succeed())
		})

		It("keeps mise while Node.js still installs through it", func() {
			err := run("--app", "mise")
			Expect(err).To(HaveOccurred())
			Expect(out.String()).To(ContainSubstring("mise is still used to install Node.js"))
			Expect(out.String()).NotTo(ContainSubstring("Would uninstall mise"))
		})

		It("removes mise after Node.js when both go in one command", func() {
			Expect(run("--apps", "mise,Node.js")).To(Succeed(), out.String())
			text := out.String()
			Expect(text).To(ContainSubstring("Would uninstall mise"))
			Expect(strings.Index(text, "Would uninstall Node.js")).To(BeNumerically("<", strings.Index(text, "Would uninstall mise")), text)
		})

		It("removes mise anyway with --force", func() {
			Expect(run("--app", "mise", "--force")).To(Succeed(), out.String())
			Expect(out.String()).To(ContainSubstring("Would uninstall mise"))
		})
	})
})
