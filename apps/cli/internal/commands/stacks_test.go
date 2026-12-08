package commands_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"
	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/commands"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/inventory"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var _ = Describe("Stacks (#864)", func() {
	var (
		homeDir  string
		settings config.CrossPlatformSettings
		repo     *mocks.MockRepository
		out      bytes.Buffer
	)

	ubuntu := platform.DetectionResult{OS: "linux", Distribution: "ubuntu", DistributionLike: []string{"debian"}, Version: "26.04", Architecture: "amd64"}

	runRoot := func(args ...string) error {
		out.Reset()
		viper.Reset()
		loaded, err := config.LoadCrossPlatformSettings(homeDir)
		Expect(err).NotTo(HaveOccurred())
		cmd := commands.NewRootCmd("test", repo, loaded)
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(args)
		return cmd.Execute()
	}

	writeUserConfig := func(content string) {
		path := channels.UserConfigPath(homeDir)
		Expect(os.MkdirAll(filepath.Dir(path), 0o750)).To(Succeed())
		Expect(os.WriteFile(path, []byte(content), 0o600)).To(Succeed())
	}

	writeApp := func(app types.CrossPlatformApp) {
		dir := filepath.Join(settings.GetConfigDir(), "applications", "stack-fixtures")
		Expect(os.MkdirAll(dir, 0o755)).To(Succeed())
		data, err := yaml.Marshal(app)
		Expect(err).NotTo(HaveOccurred())
		name := strings.ReplaceAll(strings.ToLower(app.Name), " ", "-") + ".yaml"
		Expect(os.WriteFile(filepath.Join(dir, name), data, 0o600)).To(Succeed())
	}

	plan := func(names ...string) (map[string]string, []string) {
		args := append([]string{"install", "--dry-run", "--format", "json", "--offline"}, names...)
		Expect(runRoot(args...)).To(Succeed(), out.String())
		var env struct {
			Apps     []agentapi.PlannedApp `json:"apps"`
			Warnings []string              `json:"warnings"`
			Error    *agentapi.Error       `json:"error"`
		}
		Expect(json.Unmarshal(out.Bytes(), &env)).To(Succeed(), out.String())
		Expect(env.Error).To(BeNil())
		chosen := map[string]string{}
		for _, app := range env.Apps {
			chosen[app.Name] = app.Channel
		}
		return chosen, env.Warnings
	}

	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(types.PinCatalogArchForTesting(ubuntu.Architecture))
		DeferCleanup(types.PinCatalogPlatformForTesting(ubuntu))
		homeDir = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), homeDir)
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", "")
		GinkgoT().Setenv("DEVEX_ENV", "dev")
		GinkgoT().Setenv("DEVEX_CHANNEL", "")
		settings = config.CrossPlatformSettings{HomeDir: homeDir}
		Expect(config.WriteDefaultConfig(settings.GetConfigDir())).To(Succeed())
		repo = mocks.NewMockRepository()
	})

	It("mirrors the first-party plugins' manifest roles", func() {
		packages := filepath.Join("..", "..", "..", "..", "packages")
		manifests, err := filepath.Glob(filepath.Join(packages, "package-manager-*", "metadata.yaml"))
		Expect(err).NotTo(HaveOccurred())
		Expect(manifests).NotTo(BeEmpty())
		declared := map[string][]string{}
		for _, path := range manifests {
			data, err := os.ReadFile(path)
			Expect(err).NotTo(HaveOccurred())
			var manifest struct {
				Roles []string `yaml:"roles"`
			}
			Expect(yaml.Unmarshal(data, &manifest)).To(Succeed(), path)
			if len(manifest.Roles) > 0 {
				provider := strings.TrimPrefix(filepath.Base(filepath.Dir(path)), "package-manager-")
				declared[provider] = manifest.Roles
			}
		}
		Expect(types.ProviderRolesForTesting()).To(Equal(declared))
	})

	It("gives every catalog entry one of the starter roles", func() {
		var paths []string
		for _, pattern := range []string{
			filepath.Join("..", "..", "config", "applications", "*", "*.yaml"),
			filepath.Join("..", "..", "config", "environments", "programming-languages", "*.yaml"),
		} {
			matches, err := filepath.Glob(pattern)
			Expect(err).NotTo(HaveOccurred())
			paths = append(paths, matches...)
		}
		Expect(paths).NotTo(BeEmpty())
		for _, path := range paths {
			data, err := os.ReadFile(path)
			Expect(err).NotTo(HaveOccurred())
			var app types.CrossPlatformApp
			Expect(yaml.Unmarshal(data, &app)).To(Succeed(), path)
			Expect(types.StarterRoles).To(ContainElement(app.Role), "%s has role %q", path, app.Role)
		}
	})

	Describe("two stacks, one app selection", func() {
		BeforeEach(func() {
			// The npm, pnpm, GitHub and GitLab providers (#867, #868) are not
			// released yet; pin the roles their manifests will declare.
			roles := types.ProviderRolesForTesting()
			roles["npm"] = []string{"js-packages"}
			roles["pnpm"] = []string{"js-packages"}
			roles["github"] = []string{"vcs-host"}
			roles["gitlab"] = []string{"vcs-host"}
			DeferCleanup(types.PinProviderRolesForTesting(roles))

			writeApp(types.CrossPlatformApp{
				Name: "Stack Runtime", Description: "fixture", Category: "Programming Languages", Role: "runtimes",
				Install: []types.InstallOption{
					{Provider: "apt", Official: true, Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"stack-runtime"}}},
					{Provider: "mise", Config: map[string]any{"tools": []any{map[string]any{"tool": "stack-runtime", "version": "latest"}}}},
				},
			})
			writeApp(types.CrossPlatformApp{
				Name: "Stack JS Tool", Description: "fixture", Category: "Development Tools", Role: "js-packages",
				Install: []types.InstallOption{
					{Provider: "mise", Official: true, Config: map[string]any{"tools": []any{map[string]any{"tool": "stack-js-tool", "version": "latest"}}}},
					{Provider: "npm", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"stack-js-tool"}}},
				},
			})
		})

		It("plans mise, pnpm and GitHub differently from native, npm and GitLab", func() {
			writeUserConfig("stack:\n  runtimes: mise\n  js-packages: pnpm\n  vcs-host: github\n  default: [official]\n")
			first, firstWarnings := plan("Stack Runtime", "Stack JS Tool")
			Expect(first).To(HaveKeyWithValue("Stack Runtime", "mise"))
			Expect(first).To(HaveKeyWithValue("Stack JS Tool", "mise"))
			// No pnpm option: stack.default (official) places it, and the plan says so.
			Expect(firstWarnings).To(ContainElement("Stack JS Tool has no pnpm option for the js-packages role here; falling back to stack.default"))

			writeUserConfig("stack:\n  runtimes: native\n  js-packages: npm\n  vcs-host: gitlab\n  default: [official]\n")
			second, secondWarnings := plan("Stack Runtime", "Stack JS Tool")
			Expect(second).To(HaveKeyWithValue("Stack Runtime", "apt"))
			Expect(second).To(HaveKeyWithValue("Stack JS Tool", "npm"))
			Expect(secondWarnings).NotTo(ContainElement(ContainSubstring("falling back to stack.default")))
		})

		It("notes a fallback for dependencies too", func() {
			writeApp(types.CrossPlatformApp{
				Name: "Stack Mise Runtime", Description: "fixture", Category: "Programming Languages", Role: "runtimes",
				Install: []types.InstallOption{
					{Provider: "mise", Config: map[string]any{"tools": []any{map[string]any{"tool": "stack-mise-runtime", "version": "latest"}}}},
				},
			})
			writeApp(types.CrossPlatformApp{
				Name: "Stack Consumer", Description: "fixture", Category: "Development Tools", Role: "system-packages",
				DependsOn: []string{"Stack Mise Runtime"},
				Install: []types.InstallOption{
					{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"stack-consumer"}}},
				},
			})
			writeUserConfig("stack:\n  runtimes: native\n")
			chosen, warnings := plan("Stack Consumer")
			Expect(chosen).To(HaveKeyWithValue("Stack Mise Runtime", "mise"))
			Expect(warnings).To(ContainElement("Stack Mise Runtime has no native option for the runtimes role here; falling back to stack.default"))
		})

		It("keeps --channel and per-app channels: above the stack", func() {
			writeUserConfig("channels:\n  stack-runtime: apt\nstack:\n  runtimes: mise\n  js-packages: npm\n")
			chosen, _ := plan("Stack Runtime", "Stack JS Tool")
			Expect(chosen["Stack Runtime"]).To(Equal("apt"))
			Expect(chosen["Stack JS Tool"]).To(Equal("npm"))

			chosen, _ = plan("Stack JS Tool", "--channel", "mise")
			Expect(chosen["Stack JS Tool"]).To(Equal("mise"))
		})
	})

	It("rejects a stack naming a provider that does not declare the role", func() {
		writeUserConfig("stack:\n  runtimes: apt\n")
		err := runRoot("install", "--dry-run", "--offline", "Node.js")
		Expect(err).To(MatchError(ContainSubstring(`stack.runtimes: provider "apt" does not declare the "runtimes" role (providers that declare it: mise; or use official or native)`)))
	})

	It("no longer reads channel_order", func() {
		writeUserConfig("channel_order: [snap]\n")
		Expect(runRoot("install", "--dry-run", "--format", "json", "--offline", "Ghostty")).To(Succeed(), out.String())
		Expect(out.String()).To(ContainSubstring(`"channel":"apt"`))
	})

	It("writes the stack of an init profile to config.yaml, keeping other keys", func() {
		writeUserConfig("channels:\n  ghostty: snap\n")
		Expect(runRoot("init", "--profile", "minimal", "--force")).To(Succeed(), out.String())
		data, err := os.ReadFile(channels.UserConfigPath(homeDir))
		Expect(err).NotTo(HaveOccurred())
		var written map[string]any
		Expect(yaml.Unmarshal(data, &written)).To(Succeed())
		Expect(written).To(HaveKeyWithValue("channels", map[string]any{"ghostty": "snap"}))
		Expect(written).To(HaveKeyWithValue("stack", map[string]any{"default": []any{"official"}}))

		Expect(runRoot("init", "--profile", "full-stack", "--force")).To(Succeed(), out.String())
		data, err = os.ReadFile(channels.UserConfigPath(homeDir))
		Expect(err).NotTo(HaveOccurred())
		written = nil
		Expect(yaml.Unmarshal(data, &written)).To(Succeed())
		Expect(written).To(HaveKeyWithValue("stack", map[string]any{"runtimes": "mise", "default": []any{"official"}}))
		Expect(written).To(HaveKey("channels"))

		// Profiles built from lifecycle templates set one too.
		writeUserConfig("Stack:\n  desktop-apps: snap\n")
		Expect(runRoot("init", "--profile", "data-science", "--force")).To(Succeed(), out.String())
		data, err = os.ReadFile(channels.UserConfigPath(homeDir))
		Expect(err).NotTo(HaveOccurred())
		written = nil
		Expect(yaml.Unmarshal(data, &written)).To(Succeed())
		// Viper reads `Stack:` as `stack:`, so it is replaced, not kept beside the new one.
		Expect(written).To(Equal(map[string]any{"Stack": map[string]any{"runtimes": "mise", "default": []any{"official"}}}))
	})

	It("shows in status when the installed channel differs from what the stack chooses now", func() {
		loaded, err := config.LoadCrossPlatformSettings(homeDir)
		Expect(err).NotTo(HaveOccurred())
		var ghostty types.CrossPlatformApp
		for _, app := range loaded.GetAllApps() {
			if app.Name == "Ghostty" {
				ghostty = app
			}
		}
		Expect(ghostty.Role).To(Equal("desktop-apps"))
		aptGhostty, err := ghostty.WithChannel("apt")
		Expect(err).NotTo(HaveOccurred())
		Expect(repo.SaveApp(aptGhostty.ToLegacyAppConfig())).To(Succeed())
		Expect(inventory.Record(context.Background(), repo, aptGhostty, inventory.RecordOptions{
			Query: func(context.Context, string, string) (bool, string, error) { return true, "1.0.0", nil },
		})).To(Succeed())

		viper.Set("stack", map[string]any{"desktop-apps": "snap"})
		probe := func(context.Context, types.AppConfig) (bool, error) { return true, nil }
		results, err := agentapi.Status(context.Background(), loaded, repo, agentapi.StatusRequest{Names: []string{"Ghostty"}}, probe)
		Expect(err).NotTo(HaveOccurred())
		Expect(results).To(HaveLen(1))
		Expect(results[0].Channel).To(Equal("apt"))
		Expect(results[0].Issues).To(ContainElement(`Installed through channel "apt", but your stack config now chooses "snap"; to switch, run 'devex uninstall --app "Ghostty"', then 'devex install "Ghostty"'`))

		// The default table shows it too, not only --verbose.
		writeUserConfig("stack:\n  desktop-apps: snap\n")
		table := captureStatusStdout(func() { _ = runRoot("status", "--app", "Ghostty", "--offline") })
		Expect(table).To(ContainSubstring(`• Installed through channel "apt", but your stack config now chooses "snap"`))

		viper.Set("stack", map[string]any{"desktop-apps": "native"})
		results, err = agentapi.Status(context.Background(), loaded, repo, agentapi.StatusRequest{Names: []string{"Ghostty"}}, probe)
		Expect(err).NotTo(HaveOccurred())
		Expect(slices.ContainsFunc(results[0].Issues, func(issue string) bool { return strings.Contains(issue, "config now chooses") })).To(BeFalse())
	})
})
