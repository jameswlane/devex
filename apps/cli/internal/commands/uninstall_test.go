package commands_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/commands"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/configfiles"
	"github.com/jameswlane/devex/apps/cli/internal/homeowner"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/interaction"
	"github.com/jameswlane/devex/apps/cli/internal/inventory"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

type recordingInstaller struct {
	uninstallCommands []string
	response          sdk.Response
	statusErrors      map[string]error
	uninstallErrors   map[string]error
	installed         map[string]bool
}

func (r *recordingInstaller) Install(string, types.Repository) error {
	return nil
}

func (r *recordingInstaller) Uninstall(command string, _ types.Repository) error {
	r.uninstallCommands = append(r.uninstallCommands, command)
	return r.uninstallErrors[command]
}

func (r *recordingInstaller) UninstallCommand(command string) (sdk.Response, error) {
	return r.response, r.Uninstall(command, nil)
}

func (r *recordingInstaller) IsInstalled(command string) (bool, error) {
	if err := r.statusErrors[command]; err != nil {
		return false, err
	}
	if installed, ok := r.installed[command]; ok {
		return installed, nil
	}
	return true, nil
}

// partialInstaller reports packages absent the way package-manager plugins
// do, so uninstall can remove only the packages still present.
type partialInstaller struct {
	recordingInstaller
	missing              []string
	probe, narrowedProbe string
}

// IsInstalled is false when any package is missing, as plugins report it.
func (p *partialInstaller) IsInstalled(string) (bool, error) {
	return len(p.missing) == 0, nil
}

func (p *partialInstaller) MissingPackages(command string) ([]string, error) {
	p.probe = command
	return p.missing, nil
}

func (p *partialInstaller) WithoutPackages(command, probe string, absent []string) (string, error) {
	p.narrowedProbe = probe
	skip := map[string]bool{}
	for _, pkg := range absent {
		skip[pkg] = true
	}
	var kept []string
	for _, field := range strings.Fields(command) {
		if !skip[strings.Trim(field, "'")] {
			kept = append(kept, field)
		}
	}
	if len(kept) <= 2 {
		return "", nil
	}
	return strings.Join(kept, " "), nil
}

type nilLookupRepository struct {
	types.Repository
}

func (r *nilLookupRepository) GetApp(string) (*types.AppConfig, error) {
	return nil, nil
}

type definitionSetErrorRepository struct {
	types.Repository
}

func (r *definitionSetErrorRepository) Set(string, string) error {
	return fmt.Errorf("definition store unavailable")
}

type deleteAppErrorRepository struct {
	types.Repository
}

func (r *deleteAppErrorRepository) DeleteApp(string) error {
	return fmt.Errorf("tracking store unavailable")
}

func useRecordingInstaller(installer *recordingInstaller) {
	DeferCleanup(commands.SetUninstallInstallerForTest(func(context.Context, string) types.BaseInstaller {
		return installer
	}))
}

var _ = Describe("Uninstall Command", func() {
	var (
		mockRepo *mocks.MockRepository
		settings config.CrossPlatformSettings
		tempDir  string
		testApp  types.AppConfig
	)

	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		mockRepo = mocks.NewMockRepository()
		settings = config.CrossPlatformSettings{}

		// Create temporary directory for tests
		tempDir = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), tempDir)

		// Create test app configuration
		testApp = types.AppConfig{
			BaseConfig: types.BaseConfig{
				Name:        "test-app",
				Description: "Test application for uninstall tests",
			},
			InstallMethod:    "apt",
			InstallCommand:   "test-app",
			UninstallCommand: "test-app",
			ConfigFiles: []types.ConfigFile{
				{
					Destination: filepath.Join(tempDir, "test-config.conf"),
				},
			},
			CleanupFiles: []string{
				filepath.Join(tempDir, "test-data"),
			},
		}

		// Add test app to mock repository
		mockRepo.SaveApp(testApp)
	})

	AfterEach(func() {
		os.RemoveAll(tempDir)
	})

	Context("repository removal (#1793)", func() {
		var installer *recordingInstaller
		var out bytes.Buffer
		run := func(args ...string) error {
			out.Reset()
			cmd := commands.NewUninstallCmd(mockRepo, settings)
			cmd.SetOut(&out)
			cmd.SetErr(&out)
			cmd.SetArgs(args)
			return cmd.Execute()
		}
		BeforeEach(func() {
			settings.ApplicationOverrides = testhelper.EPELApps(GinkgoT())
			installer = &recordingInstaller{}
			useRecordingInstaller(installer)
			for _, app := range settings.ApplicationOverrides[:3] {
				Expect(mockRepo.AddApp(app.Name)).To(Succeed())
				data, err := json.Marshal(app)
				Expect(err).NotTo(HaveOccurred())
				Expect(mockRepo.Set("installed-app-definition:"+strings.ToLower(app.Name), string(data))).To(Succeed())
			}
			Expect(mockRepo.Set(inventory.ReceiptKey("EPEL"), `{"manager":"dnf","packages":["epel-release"],"repository_added":true}`)).To(Succeed())
		})
		It("holds the repository and names both users", func() {
			Expect(run("--app", "EPEL")).To(HaveOccurred())
			Expect(out.String()).To(And(ContainSubstring("bat"), ContainSubstring("fzf"), ContainSubstring("--force")))
			Expect(installer.uninstallCommands).To(BeEmpty())
		})
		It("removes both users first even when the repository was listed first", func() {
			Expect(run("--apps", "EPEL,bat,fzf")).To(Succeed())
			Expect(installer.uninstallCommands).To(HaveExactElements(ContainSubstring("bat"), ContainSubstring("fzf"), ContainSubstring("epel-release")))
		})
		It("rechecks users if one removal failed", func() {
			installer.uninstallErrors = map[string]error{"bat": errors.New("busy")}
			Expect(run("--apps", "EPEL,bat,fzf")).To(HaveOccurred())
			Expect(installer.uninstallCommands).NotTo(ContainElement(ContainSubstring("epel-release")))
		})
		It("allows force to override a hold and still puts selected users first", func() {
			Expect(run("--apps", "EPEL,bat", "--force")).To(Succeed())
			Expect(installer.uninstallCommands).To(HaveExactElements(ContainSubstring("bat"), ContainSubstring("epel-release")))
		})
		DescribeTable("keeps a repository DevEx did not add", func(receipt string) {
			Expect(mockRepo.Set(inventory.ReceiptKey("EPEL"), receipt)).To(Succeed())
			Expect(run("--app", "EPEL")).To(Succeed())
			Expect(out.String()).To(ContainSubstring("DevEx did not install"))
			Expect(installer.uninstallCommands).To(BeEmpty())
		}, Entry("missing receipt", ""), Entry("pre-existing package", `{"manager":"dnf","packages":["epel-release"]}`))
	})

	It("runs the built-in plugin step's uninstall command without probing package-manager-plugin", func() {
		if runtime.GOOS == "windows" {
			Skip("POSIX plugin fixture")
		}
		dir := sdk.PathsForHome(tempDir).Plugins()
		Expect(os.MkdirAll(dir, 0o700)).To(Succeed())
		fixture := `#!/bin/sh
if [ "$1" = --plugin-info ]; then
 echo '{"name":"tool-fixture","api_version":2,"version":"1.0.0","commands":[{"name":"remove-widget"}]}'
 exit 0
fi
grep -q '"command":"remove-widget"' "$2" || exit 1
echo removed > "$HOME/widget-removed"
echo '{"type":"result","item":"widget","status":"removed"}' > "$4"
`
		Expect(os.WriteFile(filepath.Join(dir, "devex-plugin-tool-fixture"), []byte(fixture), 0o700)).To(Succeed())
		boot, err := bootstrap.NewPluginBootstrap(true)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(installers.SetPluginBootstrapForTesting(boot))
		DeferCleanup(installers.SetProviderPluginInfoForTesting(nil))
		testApp.Name = "plugin-target"
		testApp.InstallMethod = types.InstallMethodPlugin
		testApp.InstallCommand = "tool-fixture ensure-installed"
		testApp.UninstallCommand = "tool-fixture remove-widget"
		Expect(mockRepo.SaveApp(testApp)).To(Succeed())
		cmd := commands.NewUninstallCmd(mockRepo, settings)
		cmd.SetArgs([]string{"--app", testApp.Name, "--force", "--keep-config", "--keep-data", "--stop-services=false", "--backup=false"})
		Expect(cmd.Execute()).To(Succeed())
		Expect(filepath.Join(tempDir, "widget-removed")).To(BeAnExistingFile())
	})

	It("says what a plugin left in place instead of reporting it as uninstalled (#1740)", func() {
		if runtime.GOOS == "windows" {
			Skip("POSIX plugin fixture")
		}
		dir := sdk.PathsForHome(tempDir).Plugins()
		Expect(os.MkdirAll(dir, 0o700)).To(Succeed())
		fixture := `#!/bin/sh
if [ "$1" = --plugin-info ]; then
 echo '{"name":"tool-fixture","api_version":2,"version":"1.0.0","commands":[{"name":"remove-widget"}]}'
 exit 0
fi
echo '{"type":"result","item":"widget","status":"skipped","error":"DevEx did not turn it on"}' > "$4"
`
		Expect(os.WriteFile(filepath.Join(dir, "devex-plugin-tool-fixture"), []byte(fixture), 0o700)).To(Succeed())
		boot, err := bootstrap.NewPluginBootstrap(true)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(installers.SetPluginBootstrapForTesting(boot))
		DeferCleanup(installers.SetProviderPluginInfoForTesting(nil))
		testApp.Name = "plugin-target"
		testApp.InstallMethod = types.InstallMethodPlugin
		testApp.InstallCommand = "tool-fixture ensure-installed"
		testApp.UninstallCommand = "tool-fixture remove-widget"
		data := filepath.Join(tempDir, "widget-data")
		testApp.CleanupFiles = []string{data}
		for _, keep := range []bool{true, false} {
			Expect(os.WriteFile(data, nil, 0o600)).To(Succeed())
			Expect(mockRepo.SaveApp(testApp)).To(Succeed())
			var out bytes.Buffer
			cmd := commands.NewUninstallCmd(mockRepo, settings)
			cmd.SetOut(&out)
			cmd.SetArgs([]string{"--app", testApp.Name, "--force", fmt.Sprintf("--keep-config=%t", keep), fmt.Sprintf("--keep-data=%t", keep), "--stop-services=false", "--backup=false"})
			Expect(cmd.Execute()).To(Succeed())
			Expect(out.String()).To(ContainSubstring("Left in place: DevEx did not turn it on"))
			Expect(out.String()).NotTo(Or(ContainSubstring("Not installed"), ContainSubstring("already absent")))
			if keep {
				Expect(data).To(BeAnExistingFile())
			} else {
				Expect(data).NotTo(BeAnExistingFile(), "the files of the application")
			}
			_, err = mockRepo.GetApp(testApp.Name)
			Expect(err).To(HaveOccurred())
		}
	})

	Describe("NewUninstallCmd", func() {
		It("should create uninstall command with all flags", func() {
			cmd := commands.NewUninstallCmd(mockRepo, settings)
			Expect(cmd).NotTo(BeNil())
			Expect(cmd.Use).To(Equal("uninstall"))

			// Check that all expected flags are present
			flags := cmd.Flags()
			Expect(flags.Lookup("app")).NotTo(BeNil())
			Expect(flags.Lookup("apps")).NotTo(BeNil())
			Expect(flags.Lookup("category")).NotTo(BeNil())
			Expect(flags.Lookup("all")).NotTo(BeNil())
			Expect(flags.Lookup("force")).NotTo(BeNil())
			Expect(flags.Lookup("keep-config")).NotTo(BeNil())
			Expect(flags.Lookup("keep-data")).NotTo(BeNil())
			Expect(flags.Lookup("remove-orphans")).NotTo(BeNil())
			Expect(flags.Lookup("cascade")).NotTo(BeNil())
			Expect(flags.Lookup("backup")).NotTo(BeNil())
			Expect(flags.Lookup("stop-services")).NotTo(BeNil())
			Expect(flags.Lookup("cleanup-system")).NotTo(BeNil())
		})
	})

	Describe("forgetting installation records", func() {
		var output bytes.Buffer
		BeforeEach(func() {
			output.Reset()
			for _, key := range []string{"CI", "GITHUB_ACTIONS", "GITLAB_CI", "TERM", "DEVEX_NONINTERACTIVE", "DEVEX_NON_INTERACTIVE"} {
				GinkgoT().Setenv(key, "")
			}
			interaction.BindEnvironment()
			Expect(mockRepo.Set("installed-app-definition:test-app", "damaged definition")).To(Succeed())
			Expect(mockRepo.Set(inventory.ReceiptKey("test-app"), `{"manager":"apt"}`)).To(Succeed())
			DeferCleanup(commands.SetUninstallInstallerForTest(func(context.Context, string) types.BaseInstaller {
				Fail("forget must never look up or bootstrap an installer")
				return nil
			}))
		})
		run := func(repo types.Repository, input string, args ...string) error {
			cmd := commands.NewUninstallCmd(repo, settings)
			cmd.SetOut(&output)
			cmd.SetErr(&output)
			cmd.SetIn(strings.NewReader(input))
			cmd.SetArgs(args)
			return cmd.Execute()
		}
		expectRecords := func(present bool) {
			_, err := mockRepo.GetApp("test-app")
			if present {
				Expect(err).NotTo(HaveOccurred())
			} else {
				Expect(err).To(HaveOccurred())
			}
			definition, err := mockRepo.Get("installed-app-definition:test-app")
			Expect(err).NotTo(HaveOccurred())
			receipt, err := mockRepo.Get(inventory.ReceiptKey("test-app"))
			Expect(err).NotTo(HaveOccurred())
			if present {
				Expect(definition).To(Equal("damaged definition"))
				Expect(receipt).NotTo(BeEmpty())
			} else {
				Expect(definition).To(BeEmpty())
				Expect(receipt).To(BeEmpty())
			}
		}
		It("clears a tracked app with a damaged definition without any installer or file cleanup", func() {
			Expect(os.WriteFile(testApp.CleanupFiles[0], []byte("keep"), 0600)).To(Succeed())
			Expect(run(mockRepo, "", "--forget", "test-app", "--force")).To(Succeed())
			expectRecords(false)
			Expect(testApp.CleanupFiles[0]).To(BeAnExistingFile())
			Expect(output.String()).To(ContainSubstring("Cleared DevEx records for test-app"))
		})
		It("previews both records without mutations or confirmation", func() {
			viper.Set("dry-run", true)
			Expect(run(mockRepo, "", "--forget", "test-app")).To(Succeed())
			expectRecords(true)
			Expect(output.String()).To(ContainSubstring("Would clear the tracking record and saved definition"))
			Expect(output.String()).NotTo(ContainSubstring("(y/N)"))
		})
		DescribeTable("confirms interactively with a negative default", func(input string, retained bool) {
			Expect(run(mockRepo, input, "--forget", "test-app")).To(Succeed())
			expectRecords(retained)
			Expect(output.String()).To(ContainSubstring("(y/N)"))
		}, Entry("yes", "y\n", false), Entry("no", "n\n", true), Entry("empty", "\n", true), Entry("EOF", "", true))
		DescribeTable("skips prompts in unattended mode", func(key string) {
			GinkgoT().Setenv(key, "true")
			Expect(run(mockRepo, "", "--forget", "test-app")).To(Succeed())
			expectRecords(false)
			Expect(output.String()).NotTo(ContainSubstring("(y/N)"))
		}, Entry("CI", "CI"), Entry("environment", "DEVEX_NONINTERACTIVE"))
		It("honors non-interactive configuration", func() {
			viper.Set("non-interactive", true)
			Expect(run(mockRepo, "", "--forget", "test-app")).To(Succeed())
			expectRecords(false)
		})
		It("rejects an unknown app without changing tracked records", func() {
			Expect(run(mockRepo, "", "--forget", "unknown", "--force")).To(MatchError(ContainSubstring("not tracked by DevEx")))
			expectRecords(true)
		})
		It("rejects a blank app name", func() {
			Expect(run(mockRepo, "", "--forget", " ")).To(MatchError(ContainSubstring("requires an application name")))
			expectRecords(true)
		})
		DescribeTable("rejects removal options", func(flag string) {
			Expect(run(mockRepo, "", "--forget", "test-app", flag)).To(HaveOccurred())
			expectRecords(true)
		}, Entry("selection", "--all"), Entry("cleanup", "--cleanup-system"), Entry("orphans", "--remove-orphans"), Entry("services", "--stop-services"))
		It("rejects removal flags when DEVEX_FORGET selects the record", func() {
			GinkgoT().Setenv("DEVEX_FORGET", "test-app")
			Expect(viper.BindEnv("forget", "DEVEX_FORGET")).To(Succeed())
			Expect(run(mockRepo, "", "--backup")).To(MatchError(ContainSubstring("--forget cannot be combined with --backup")))
			expectRecords(true)
		})
		It("reports tracking deletion errors", func() {
			Expect(run(&deleteAppErrorRepository{Repository: mockRepo}, "", "--forget", "test-app", "--force")).To(MatchError(ContainSubstring("tracking store unavailable")))
			expectRecords(true)
		})
		It("reports saved-definition persistence errors", func() {
			Expect(run(&definitionSetErrorRepository{Repository: mockRepo}, "", "--forget", "test-app", "--force")).To(MatchError(ContainSubstring("definition store unavailable")))
		})
	})

	Describe("application resolution", func() {
		It("uses the stored definition for a tracked inline app", func() {
			configFiles := []types.ConfigFile{{Destination: filepath.Join(tempDir, "inline.conf")}}
			cleanupFiles := []string{filepath.Join(tempDir, "inline-data")}
			definition := types.CrossPlatformApp{
				Name:        "inline-app",
				Category:    "Custom",
				DependsOn:   []string{"inline-dependency"},
				ConfigFiles: configFiles,
				Install: []types.InstallOption{{
					Provider: "apt",
					Config: map[string]any{
						"packages": []string{"inline-package"},
						"options": map[string]any{
							"uninstall_command": "inline-package",
							"cleanup_files":     cleanupFiles,
						},
					},
				}},
			}
			data, err := json.Marshal(definition)
			Expect(err).NotTo(HaveOccurred())
			Expect(mockRepo.AddApp(definition.Name)).To(Succeed())
			Expect(mockRepo.Set("installed-app-definition:inline-app", string(data))).To(Succeed())

			resolved, err := commands.ResolveUninstallApp(mockRepo, settings, definition.Name)
			Expect(err).NotTo(HaveOccurred())
			Expect(resolved.Name).To(Equal(definition.Name))
			Expect(resolved.Category).To(Equal("Custom"))
			Expect(resolved.InstallMethod).To(Equal("apt"))
			Expect(resolved.UninstallCommand).To(Equal("inline-package"))
			Expect(resolved.Dependencies).To(Equal([]string{"inline-dependency"}))
			Expect(resolved.ConfigFiles).To(Equal(configFiles))
			Expect(resolved.CleanupFiles).To(Equal(cleanupFiles))
		})

		It("merges a tracked name with its bundled catalog definition", func() {
			configFiles := []types.ConfigFile{{Destination: filepath.Join(tempDir, "bundled.conf")}}
			definition := types.CrossPlatformApp{
				Name:        "bundled-app",
				Category:    "Utilities",
				DependsOn:   []string{"bundled-dependency"},
				ConfigFiles: configFiles,
				Install: []types.InstallOption{{
					Provider: "apt",
					Config: map[string]any{
						"packages": []string{"bundled-package"},
						"options":  map[string]any{"uninstall_command": "bundled-package"},
					},
				}},
			}
			settings.Terminal.Utilities = []types.CrossPlatformApp{definition}
			Expect(mockRepo.AddApp(definition.Name)).To(Succeed())

			resolved, err := commands.ResolveUninstallApp(mockRepo, settings, definition.Name)
			Expect(err).NotTo(HaveOccurred())
			Expect(resolved.Name).To(Equal(definition.Name))
			Expect(resolved.Category).To(Equal("Utilities"))
			Expect(resolved.InstallMethod).To(Equal("apt"))
			Expect(resolved.Dependencies).To(Equal([]string{"bundled-dependency"}))
			Expect(resolved.ConfigFiles).To(Equal(configFiles))
		})

		It("finds a tracked app by its kebab-case name", func() {
			Expect(mockRepo.AddApp("Claude Code")).To(Succeed())
			canonical := func(name string) string {
				resolved, err := agentapi.CanonicalAppName(mockRepo, settings, name)
				Expect(err).NotTo(HaveOccurred())
				return resolved
			}
			Expect(canonical("claude-code")).To(Equal("Claude Code"))
			Expect(canonical("claude code")).To(Equal("Claude Code"))
			Expect(canonical("other-app")).To(Equal("other-app"))
		})

		It("prefers an exact catalog name over a tracked kebab-case match", func() {
			settings.Terminal.Utilities = []types.CrossPlatformApp{{
				Name:    "Claude Code",
				Install: []types.InstallOption{{Provider: "apt", Config: map[string]any{"packages": []string{"claude"}}}},
			}}
			Expect(mockRepo.AddApp("Claude.Code")).To(Succeed())
			canonical := func(name string) string {
				resolved, err := agentapi.CanonicalAppName(mockRepo, settings, name)
				Expect(err).NotTo(HaveOccurred())
				return resolved
			}
			Expect(canonical("Claude Code")).To(Equal("Claude Code"))
			Expect(canonical("claude-code")).To(Equal("Claude.Code"))
		})

		It("keeps the exact name of a saved definition whose tracking row is gone", func() {
			settings.Terminal.Utilities = []types.CrossPlatformApp{{
				Name:    "Claude Code",
				Install: []types.InstallOption{{Provider: "apt", Config: map[string]any{"packages": []string{"claude"}}}},
			}}
			Expect(mockRepo.Set("installed-app-definition:claude.code", `{"name":"Claude.Code"}`)).To(Succeed())
			resolved, err := agentapi.CanonicalAppName(mockRepo, settings, "Claude.Code")
			Expect(err).NotTo(HaveOccurred())
			Expect(resolved).To(Equal("Claude.Code"))
		})

		It("keeps support for known catalog apps installed outside DevEx", func() {
			definition := types.CrossPlatformApp{
				Name: "external-app",
				Install: []types.InstallOption{{
					Provider: "apt",
					Config:   map[string]any{"packages": []string{"external-package"}},
				}},
			}
			settings.Terminal.Utilities = []types.CrossPlatformApp{definition}

			resolved, err := commands.ResolveUninstallApp(mockRepo, settings, definition.Name)
			Expect(err).NotTo(HaveOccurred())
			Expect(resolved.Packages).To(Equal([]string{"external-package"}))
		})

		It("handles an exact nil lookup without panicking", func() {
			repo := &nilLookupRepository{Repository: mockRepo}
			_, err := commands.ResolveUninstallApp(repo, settings, "unknown-app")
			Expect(err).To(MatchError(ContainSubstring("not tracked by DevEx")))
		})

		It("reports saved-definition read errors", func() {
			_, err := commands.ResolveUninstallApp(&mocks.FailingMockRepository{}, settings, "test-app")
			Expect(err).To(MatchError(ContainSubstring("failed to read installed definition")))
		})

		It("treats a pre-v2 saved definition with zero install options as absent and falls through to catalog", func() {
			catalogApp := types.CrossPlatformApp{
				Name: "legacy-app",
				Install: []types.InstallOption{{
					Provider: "apt",
					Config:   map[string]any{"packages": []string{"legacy-pkg"}},
				}},
			}
			settings.Terminal.Utilities = []types.CrossPlatformApp{catalogApp}
			Expect(mockRepo.AddApp("legacy-app")).To(Succeed())
			// Pre-v2 saved JSON has no "install" array so it decodes with zero install options.
			Expect(mockRepo.Set("installed-app-definition:legacy-app", `{"name":"legacy-app","linux":{"install_method":"apt","install_command":"legacy-pkg"}}`)).To(Succeed())

			resolved, err := commands.ResolveUninstallApp(mockRepo, settings, "legacy-app")
			Expect(err).NotTo(HaveOccurred())
			Expect(resolved.InstallMethod).To(Equal("apt"))
			Expect(resolved.Packages).To(Equal([]string{"legacy-pkg"}))
		})
	})

	Describe("Uninstall execution", func() {
		DescribeTable("previews the packages the provider item removes offline", func(method string) {
			if method == "npm" {
				manifest := sdk.PluginMetadata{PluginInfo: sdk.PluginInfo{Provides: []string{"npm"}, Schemas: []string{"item"}, Catalog: &sdk.CatalogPolicy{}}}
				index := providers.Build(nil, map[string]sdk.PluginMetadata{"package-manager-npm": manifest})
				DeferCleanup(testhelper.PinFirstPartyProviders(index["npm"]))
			}
			app := types.AppConfig{BaseConfig: types.BaseConfig{Name: "Tools"}, InstallMethod: method,
				ProviderConfig: map[string]any{"packages": []string{"one", "two"}}, UninstallCommand: "other"}
			Expect(mockRepo.SaveApp(app)).To(Succeed())
			viper.Set("dry-run", true)
			var out bytes.Buffer
			cmd := commands.NewUninstallCmd(mockRepo, settings)
			cmd.SetOut(&out)
			cmd.SetArgs([]string{"--app", app.Name})
			Expect(cmd.Execute()).To(Succeed())
			Expect(out.String()).To(ContainSubstring("via " + method + ": remove one two"))
			Expect(out.String()).NotTo(ContainSubstring("other"))
		}, Entry("policy", "apt"), Entry("installed plugin's item schema", "npm"))

		It("previews the uninstall command of a provider that runs items itself", func() {
			docker, ok := providers.Lookup("docker")
			Expect(ok).To(BeTrue())
			Expect(docker.Catalog.Verb).NotTo(BeEmpty())
			docker.ItemSchema = true
			DeferCleanup(testhelper.PinFirstPartyProviders(docker))
			target := commands.NewRemovalTarget(context.Background(), types.AppConfig{BaseConfig: types.BaseConfig{Name: "PostgreSQL"}, InstallMethod: "docker",
				ProviderConfig: map[string]any{"packages": []string{"postgres:16"}}, UninstallCommand: "postgres16"})
			Expect(target.Preview()).To(Equal("postgres16"))
		})

		It("names the container of a docker command that only bash can run (#1524)", func() {
			target := commands.NewRemovalTarget(context.Background(), types.AppConfig{BaseConfig: types.BaseConfig{Name: "Web"}, InstallMethod: "docker",
				InstallCommand: "docker run -d --name web -v ~/data:/data app:1 ls *.txt"})
			Expect(target.Packages()).To(Equal([]string{"app:1"}))
		})

		It("removes the uninstall package when the install package is already absent", func() {
			app := types.AppConfig{BaseConfig: types.BaseConfig{Name: "Tools"}, InstallMethod: "dnf",
				Packages: []string{"sl"}, UninstallCommand: "cowsay"}
			Expect(mockRepo.SaveApp(app)).To(Succeed())
			installer := &recordingInstaller{installed: map[string]bool{app.PackageQueryCommand(): false, "cowsay": true}}
			useRecordingInstaller(installer)
			cmd := commands.NewUninstallCmd(mockRepo, settings)
			cmd.SetArgs([]string{"--app", app.Name, "--force"})
			Expect(cmd.Execute()).To(Succeed())
			Expect(installer.uninstallCommands).To(Equal([]string{"cowsay"}))
			_, err := mockRepo.GetApp(app.Name)
			Expect(err).To(HaveOccurred())
		})

		It("probes and narrows the same removal command", func() {
			app := types.AppConfig{BaseConfig: types.BaseConfig{Name: "Tools"}, InstallMethod: "dnf",
				Packages: []string{"sl"}, UninstallCommand: "dnf remove cowsay fortune"}
			Expect(mockRepo.SaveApp(app)).To(Succeed())
			installer := &partialInstaller{missing: []string{"fortune"}}
			DeferCleanup(commands.SetUninstallInstallerForTest(func(context.Context, string) types.BaseInstaller { return installer }))
			cmd := commands.NewUninstallCmd(mockRepo, settings)
			cmd.SetArgs([]string{"--app", app.Name, "--force"})
			Expect(cmd.Execute()).To(Succeed())
			Expect(installer.probe).To(Equal(app.UninstallCommand))
			Expect(installer.narrowedProbe).To(Equal(app.UninstallCommand))
			Expect(installer.uninstallCommands).To(Equal([]string{"dnf remove cowsay"}))
		})

		It("explains skipped dependent checks without querying plugins in a dry run", func() {
			var out, warnings bytes.Buffer
			var calls []string
			recordPackageQueries(&calls)
			viper.Set("dry-run", true)
			cmd := commands.NewUninstallCmd(mockRepo, settings)
			cmd.SetOut(&out)
			cmd.SetErr(&warnings)
			cmd.SetArgs([]string{"--app", testApp.Name})
			Expect(cmd.Execute()).To(Succeed())
			Expect(calls).To(BeEmpty())
			Expect(warnings.String()).To(BeEmpty())
			Expect(out.String()).To(ContainSubstring("Dependents were not checked"))
		})

		It("preserves a typed manual-removal result returned by an installer", func() {
			Expect(os.WriteFile(testApp.ConfigFiles[0].Destination, []byte("config"), 0600)).To(Succeed())
			Expect(os.WriteFile(testApp.CleanupFiles[0], []byte("data"), 0600)).To(Succeed())
			manual := &sdk.ManualRemovalRequiredError{Applications: []string{testApp.Name}}
			installer := &recordingInstaller{uninstallErrors: map[string]error{testApp.UninstallCommand: manual}}
			useRecordingInstaller(installer)
			cmd := commands.NewUninstallCmd(mockRepo, settings)
			cmd.SetArgs([]string{"--app", testApp.Name, "--force"})

			err := cmd.Execute()
			Expect(errors.Is(err, manual)).To(BeTrue())
			_, err = mockRepo.GetApp(testApp.Name)
			Expect(err).NotTo(HaveOccurred())
			Expect(testApp.ConfigFiles[0].Destination).To(BeAnExistingFile())
			Expect(testApp.CleanupFiles[0]).To(BeAnExistingFile())
		})

		DescribeTable("handles curlpipe removal without discarding files or records prematurely",
			func(removal string, succeeds bool, manualRequired bool) {
				Expect(os.MkdirAll(filepath.Join(tempDir, "home"), 0700)).To(Succeed())
				testhelper.SetProfileEnv(GinkgoT(), filepath.Join(tempDir, "home"))
				binary := filepath.Join(tempDir, "binary with spaces")
				Expect(os.WriteFile(binary, []byte("installed"), 0600)).To(Succeed())
				Expect(os.WriteFile(testApp.ConfigFiles[0].Destination, []byte("config"), 0600)).To(Succeed())
				Expect(os.WriteFile(testApp.CleanupFiles[0], []byte("data"), 0600)).To(Succeed())
				uninstallCmd := removal
				if succeeds {
					if runtime.GOOS == "windows" {
						Skip("curlpipe inline uninstall uses POSIX sh")
					}
					// Verify shell quoting, environment expansion and flags are preserved.
					GinkgoT().Setenv("DEVEX_TEST_REMOVAL_BINARY", binary)
					uninstallCmd = `rm -f -- "$DEVEX_TEST_REMOVAL_BINARY"`
				}
				definition := types.CrossPlatformApp{
					Name:        testApp.Name,
					ConfigFiles: testApp.ConfigFiles,
					Install: []types.InstallOption{{
						Provider: "curlpipe",
						Config: map[string]any{
							"options": map[string]any{
								"url":               "https://example.com/install.sh",
								"uninstall_command": uninstallCmd,
								"cleanup_files":     testApp.CleanupFiles,
							},
						},
					}},
				}
				data, err := json.Marshal(definition)
				Expect(err).NotTo(HaveOccurred())
				Expect(mockRepo.Set("installed-app-definition:test-app", string(data))).To(Succeed())
				installer := &recordingInstaller{}
				useRecordingInstaller(installer)
				cmd := commands.NewUninstallCmd(mockRepo, settings)
				cmd.SetArgs([]string{"--app", testApp.Name, "--force"})

				err = cmd.Execute()
				if succeeds {
					Expect(err).NotTo(HaveOccurred())
					_, err = mockRepo.GetApp(testApp.Name)
					Expect(err).To(HaveOccurred())
					stored, err := mockRepo.Get("installed-app-definition:test-app")
					Expect(err).NotTo(HaveOccurred())
					Expect(stored).To(BeEmpty())
					Expect(binary).NotTo(BeAnExistingFile())
					// Untracked configuration belongs to the user and survives uninstall.
					Expect(testApp.ConfigFiles[0].Destination).To(BeAnExistingFile())
					Expect(testApp.CleanupFiles[0]).NotTo(BeAnExistingFile())
				} else {
					Expect(err).To(HaveOccurred())
					if manualRequired {
						var manual *sdk.ManualRemovalRequiredError
						Expect(errors.As(err, &manual)).To(BeTrue())
						Expect(manual.Applications).To(Equal([]string{testApp.Name}))
						Expect(err).To(MatchError(ContainSubstring("documentation")))
					}
					_, err = mockRepo.GetApp(testApp.Name)
					Expect(err).NotTo(HaveOccurred())
					stored, err := mockRepo.Get("installed-app-definition:test-app")
					Expect(err).NotTo(HaveOccurred())
					Expect(stored).To(Equal(string(data)))
					Expect(binary).To(BeAnExistingFile())
					Expect(testApp.ConfigFiles[0].Destination).To(BeAnExistingFile())
					Expect(testApp.CleanupFiles[0]).To(BeAnExistingFile())
				}
				Expect(installer.uninstallCommands).To(BeEmpty())
			},
			Entry("missing uninstall command", "", false, true),
			Entry("whitespace uninstall command", "  ", false, true),
			Entry("failing uninstall command", "exit 17", false, false),
			Entry("successful uninstall command", "configured", true, false),
		)

		It("runs a stored script option's uninstall command and clears its records (#1044)", func() {
			if runtime.GOOS == "windows" {
				Skip("script options run in POSIX sh")
			}
			marker := filepath.Join(tempDir, "script-probe-marker")
			Expect(os.WriteFile(marker, []byte("SCRIPT-RAN"), 0600)).To(Succeed())
			definition := types.CrossPlatformApp{
				Name: "script-probe",
				Install: []types.InstallOption{{
					Provider:  "script",
					Platforms: []string{runtime.GOOS},
					Config: map[string]any{"options": map[string]any{
						"command":           fmt.Sprintf("echo SCRIPT-RAN > '%s'", marker),
						"uninstall_command": fmt.Sprintf("rm -f '%s'", marker),
					}},
				}},
			}
			data, err := json.Marshal(definition)
			Expect(err).NotTo(HaveOccurred())
			Expect(mockRepo.AddApp("script-probe")).To(Succeed())
			Expect(mockRepo.Set("installed-app-definition:script-probe", string(data))).To(Succeed())
			installer := &recordingInstaller{}
			useRecordingInstaller(installer)
			cmd := commands.NewUninstallCmd(mockRepo, settings)
			cmd.SetArgs([]string{"--app", "script-probe", "--force"})

			Expect(cmd.Execute()).To(Succeed())
			Expect(marker).NotTo(BeAnExistingFile())
			_, err = mockRepo.GetApp("script-probe")
			Expect(err).To(HaveOccurred())
			stored, err := mockRepo.Get("installed-app-definition:script-probe")
			Expect(err).NotTo(HaveOccurred())
			Expect(stored).To(BeEmpty())
			Expect(installer.uninstallCommands).To(BeEmpty())
		})

		It("executes a stored inline definition with the install-command fallback and clears its records", func() {
			definition := types.CrossPlatformApp{
				Name: "inline-app",
				Install: []types.InstallOption{{
					Provider: "apt",
					Config:   map[string]any{"packages": []string{"inline-package"}},
				}},
			}
			data, err := json.Marshal(definition)
			Expect(err).NotTo(HaveOccurred())
			Expect(mockRepo.AddApp(definition.Name)).To(Succeed())
			Expect(mockRepo.Set("installed-app-definition:inline-app", string(data))).To(Succeed())
			installer := &recordingInstaller{}
			useRecordingInstaller(installer)
			cmd := commands.NewUninstallCmd(mockRepo, settings)
			cmd.SetArgs([]string{"--app", definition.Name, "--force"})

			Expect(cmd.Execute()).To(Succeed())
			Expect(installer.uninstallCommands).To(Equal([]string{"apt install 'inline-package'"}))
			_, err = mockRepo.GetApp(definition.Name)
			Expect(err).To(HaveOccurred())
			stored, err := mockRepo.Get("installed-app-definition:inline-app")
			Expect(err).NotTo(HaveOccurred())
			Expect(stored).To(BeEmpty())
		})

		It("executes a catalog definition with the install-command fallback", func() {
			definition := types.CrossPlatformApp{
				Name: "catalog-app",
				Install: []types.InstallOption{{
					Provider: "apt",
					Config:   map[string]any{"packages": []string{"catalog-package"}},
				}},
			}
			settings.Terminal.Utilities = []types.CrossPlatformApp{definition}
			Expect(mockRepo.AddApp(definition.Name)).To(Succeed())
			installer := &recordingInstaller{}
			useRecordingInstaller(installer)
			cmd := commands.NewUninstallCmd(mockRepo, settings)
			cmd.SetArgs([]string{"--app", definition.Name, "--force"})

			Expect(cmd.Execute()).To(Succeed())
			Expect(installer.uninstallCommands).To(Equal([]string{"apt install 'catalog-package'"}))
		})

		It("resolves an inline app from runtime configuration", func() {
			viper.Reset()
			DeferCleanup(viper.Reset)
			viper.Set("applications", []any{map[string]any{
				"name":     "legacy-inline",
				"category": "Custom",
				"install": []any{map[string]any{
					"provider": "apt",
					"apt":      map[string]any{"packages": []string{"legacy-package"}},
				}},
			}})
			Expect(mockRepo.AddApp("legacy-inline")).To(Succeed())
			installer := &recordingInstaller{}
			useRecordingInstaller(installer)
			cmd := commands.NewUninstallCmd(mockRepo, settings)
			cmd.SetArgs([]string{"--app", "legacy-inline", "--force"})

			Expect(cmd.Execute()).To(Succeed())
			Expect(installer.uninstallCommands).To(Equal([]string{"apt install 'legacy-package'"}))
		})

		It("prefers the saved definition over a runtime inline override", func() {
			definition := types.CrossPlatformApp{
				Name: "test-app",
				Install: []types.InstallOption{{
					Provider: "apt",
					Config:   map[string]any{"packages": []string{"saved-package"}},
				}},
			}
			data, err := json.Marshal(definition)
			Expect(err).NotTo(HaveOccurred())
			Expect(mockRepo.Set("installed-app-definition:test-app", string(data))).To(Succeed())
			viper.Set("applications", []any{map[string]any{
				"name": "test-app",
				"install": []any{map[string]any{
					"provider": "apt",
					"apt":      map[string]any{"packages": []string{"current-package"}},
				}},
			}})
			installer := &recordingInstaller{}
			useRecordingInstaller(installer)
			cmd := commands.NewUninstallCmd(mockRepo, settings)
			cmd.SetArgs([]string{"--app", "test-app", "--force"})

			Expect(cmd.Execute()).To(Succeed())
			Expect(installer.uninstallCommands).To(Equal([]string{"apt install 'saved-package'"}))
		})

		It("retains the tracking and saved-definition records when uninstall fails", func() {
			definition := types.CrossPlatformApp{
				Name: "inline-app",
				Install: []types.InstallOption{{
					Provider: "apt",
					Config:   map[string]any{"packages": []string{"inline-package"}},
				}},
			}
			data, err := json.Marshal(definition)
			Expect(err).NotTo(HaveOccurred())
			Expect(mockRepo.AddApp(definition.Name)).To(Succeed())
			Expect(mockRepo.Set("installed-app-definition:inline-app", string(data))).To(Succeed())
			installer := &recordingInstaller{uninstallErrors: map[string]error{
				"apt install 'inline-package'": fmt.Errorf("remove failed"),
			}}
			useRecordingInstaller(installer)
			cmd := commands.NewUninstallCmd(mockRepo, settings)
			cmd.SetArgs([]string{"--app", definition.Name, "--force"})

			Expect(cmd.Execute()).To(MatchError(And(ContainSubstring(definition.Name), ContainSubstring("remove failed"))))
			_, err = mockRepo.GetApp(definition.Name)
			Expect(err).NotTo(HaveOccurred())
			stored, err := mockRepo.Get("installed-app-definition:inline-app")
			Expect(err).NotTo(HaveOccurred())
			Expect(stored).To(Equal(string(data)))
		})

		It("continues after mixed uninstall and status-discovery failures", func() {
			failing := types.AppConfig{
				BaseConfig:       types.BaseConfig{Name: "failing-app"},
				InstallMethod:    "apt",
				InstallCommand:   "failing-package",
				UninstallCommand: "failing-package",
			}
			broken := types.AppConfig{
				BaseConfig:       types.BaseConfig{Name: "broken-app"},
				InstallMethod:    "apt",
				InstallCommand:   "broken-package",
				UninstallCommand: "broken-package",
			}
			Expect(mockRepo.SaveApp(failing)).To(Succeed())
			Expect(mockRepo.SaveApp(broken)).To(Succeed())
			brokenDefinition := types.CrossPlatformApp{
				Name: broken.Name,
				Install: []types.InstallOption{{
					Provider: "apt",
					Config:   map[string]any{"packages": []string{broken.InstallCommand}},
				}},
			}
			data, err := json.Marshal(brokenDefinition)
			Expect(err).NotTo(HaveOccurred())
			Expect(mockRepo.Set("installed-app-definition:broken-app", string(data))).To(Succeed())
			installer := &recordingInstaller{
				uninstallErrors: map[string]error{"failing-package": fmt.Errorf("remove failed")},
				statusErrors:    map[string]error{"apt install 'broken-package'": fmt.Errorf("discovery failed")},
			}
			useRecordingInstaller(installer)
			cmd := commands.NewUninstallCmd(mockRepo, settings)
			cmd.SetArgs([]string{"--apps", "test-app,failing-app,broken-app", "--force"})

			err = cmd.Execute()
			Expect(err).To(MatchError(And(ContainSubstring("remove failed"), ContainSubstring("discovery failed"))))
			Expect(installer.uninstallCommands).To(Equal([]string{"test-app", "failing-package"}))
			_, err = mockRepo.GetApp("test-app")
			Expect(err).To(HaveOccurred())
			_, err = mockRepo.GetApp("failing-app")
			Expect(err).NotTo(HaveOccurred())
			_, err = mockRepo.GetApp("broken-app")
			Expect(err).NotTo(HaveOccurred())
			stored, err := mockRepo.Get("installed-app-definition:broken-app")
			Expect(err).NotTo(HaveOccurred())
			Expect(stored).To(Equal(string(data)))
		})

		It("clears tracking and saved-definition records after confirmed absence", func() {
			definition := types.CrossPlatformApp{
				Name: "test-app",
				Install: []types.InstallOption{{
					Provider: "apt",
					Config:   map[string]any{"packages": []string{"test-app"}},
				}},
			}
			data, err := json.Marshal(definition)
			Expect(err).NotTo(HaveOccurred())
			Expect(mockRepo.Set("installed-app-definition:test-app", string(data))).To(Succeed())
			installer := &recordingInstaller{installed: map[string]bool{"apt install 'test-app'": false}}
			useRecordingInstaller(installer)
			cmd := commands.NewUninstallCmd(mockRepo, settings)
			cmd.SetArgs([]string{"--app", "test-app", "--force"})

			Expect(cmd.Execute()).To(Succeed())
			Expect(installer.uninstallCommands).To(BeEmpty())
			_, err = mockRepo.GetApp("test-app")
			Expect(err).To(HaveOccurred())
			stored, err := mockRepo.Get("installed-app-definition:test-app")
			Expect(err).NotTo(HaveOccurred())
			Expect(stored).To(BeEmpty())
		})

		Context("when only some of an app's packages are installed", func() {
			BeforeEach(func() {
				definition := types.CrossPlatformApp{
					Name: "test-app",
					Install: []types.InstallOption{{
						Provider: "apt",
						Config:   map[string]any{"packages": []string{"docker", "docker-buildx", "docker-compose"}},
					}},
				}
				data, err := json.Marshal(definition)
				Expect(err).NotTo(HaveOccurred())
				Expect(mockRepo.Set("installed-app-definition:test-app", string(data))).To(Succeed())
			})

			It("removes the packages still present and then clears tracking", func() {
				installer := &partialInstaller{missing: []string{"docker-compose"}}
				DeferCleanup(commands.SetUninstallInstallerForTest(func(context.Context, string) types.BaseInstaller {
					return installer
				}))
				cmd := commands.NewUninstallCmd(mockRepo, settings)
				cmd.SetArgs([]string{"--app", "test-app", "--force"})

				Expect(cmd.Execute()).To(Succeed())
				Expect(installer.uninstallCommands).To(Equal([]string{"apt install 'docker' 'docker-buildx'"}))
				_, err := mockRepo.GetApp("test-app")
				Expect(err).To(HaveOccurred())
			})

			It("keeps tracking when removing the remaining packages fails", func() {
				installer := &partialInstaller{missing: []string{"docker-compose"}}
				installer.uninstallErrors = map[string]error{"apt install 'docker' 'docker-buildx'": errors.New("dpkg lock held")}
				DeferCleanup(commands.SetUninstallInstallerForTest(func(context.Context, string) types.BaseInstaller {
					return installer
				}))
				cmd := commands.NewUninstallCmd(mockRepo, settings)
				cmd.SetArgs([]string{"--app", "test-app", "--force"})

				Expect(cmd.Execute()).To(MatchError(ContainSubstring("dpkg lock held")))
				_, err := mockRepo.GetApp("test-app")
				Expect(err).NotTo(HaveOccurred())
			})

			It("skips removal and clears tracking when every package is absent", func() {
				installer := &partialInstaller{missing: []string{"docker", "docker-buildx", "docker-compose"}}
				DeferCleanup(commands.SetUninstallInstallerForTest(func(context.Context, string) types.BaseInstaller {
					return installer
				}))
				cmd := commands.NewUninstallCmd(mockRepo, settings)
				cmd.SetArgs([]string{"--app", "test-app", "--force"})

				Expect(cmd.Execute()).To(Succeed())
				Expect(installer.uninstallCommands).To(BeEmpty())
				_, err := mockRepo.GetApp("test-app")
				Expect(err).To(HaveOccurred())
			})
		})

		It("does not block removal when a list-only plugin cannot probe installation status", func() {
			definition := types.CrossPlatformApp{
				Name: "dnf-app",
				Install: []types.InstallOption{{
					Provider: "dnf",
					Config:   map[string]any{"packages": []string{"dnf-package"}},
				}},
			}
			data, err := json.Marshal(definition)
			Expect(err).NotTo(HaveOccurred())
			Expect(mockRepo.AddApp(definition.Name)).To(Succeed())
			Expect(mockRepo.Set("installed-app-definition:dnf-app", string(data))).To(Succeed())

			installer := &recordingInstaller{}
			useRecordingInstaller(installer)
			cmd := commands.NewUninstallCmd(mockRepo, settings)
			cmd.SetArgs([]string{"--app", definition.Name, "--force"})

			Expect(cmd.Execute()).To(Succeed())
			Expect(installer.uninstallCommands).To(Equal([]string{"dnf install 'dnf-package'"}))
			_, err = mockRepo.GetApp(definition.Name)
			Expect(err).To(HaveOccurred())
			stored, err := mockRepo.Get("installed-app-definition:dnf-app")
			Expect(err).NotTo(HaveOccurred())
			Expect(stored).To(BeEmpty())
		})

		DescribeTable("reports saved-definition persistence errors",
			func(installed bool) {
				definition := types.CrossPlatformApp{
					Name: "test-app",
					Install: []types.InstallOption{{
						Provider: "apt",
						Config:   map[string]any{"packages": []string{"test-app"}},
					}},
				}
				data, err := json.Marshal(definition)
				Expect(err).NotTo(HaveOccurred())
				Expect(mockRepo.Set("installed-app-definition:test-app", string(data))).To(Succeed())
				installer := &recordingInstaller{installed: map[string]bool{"apt install 'test-app'": installed}}
				useRecordingInstaller(installer)
				repo := &definitionSetErrorRepository{Repository: mockRepo}
				cmd := commands.NewUninstallCmd(repo, settings)
				cmd.SetArgs([]string{"--app", "test-app", "--force"})

				Expect(cmd.Execute()).To(MatchError(ContainSubstring("failed to clear saved application definition")))
				stored, err := mockRepo.Get("installed-app-definition:test-app")
				Expect(err).NotTo(HaveOccurred())
				Expect(stored).To(Equal(string(data)))
			},
			Entry("after removal", true),
			Entry("after confirmed absence", false),
		)

		DescribeTable("reports tracking-record deletion errors",
			func(installed bool) {
				installer := &recordingInstaller{installed: map[string]bool{"test-app": installed}}
				useRecordingInstaller(installer)
				repo := &deleteAppErrorRepository{Repository: mockRepo}
				cmd := commands.NewUninstallCmd(repo, settings)
				cmd.SetArgs([]string{"--app", "test-app", "--force"})

				Expect(cmd.Execute()).To(MatchError(ContainSubstring("tracking store unavailable")))
				_, err := mockRepo.GetApp("test-app")
				Expect(err).NotTo(HaveOccurred())
			},
			Entry("after removal", true),
			Entry("after confirmed absence", false),
		)

		It("rejects a definition without any effective removal command before mutation", func() {
			app := types.AppConfig{
				BaseConfig:    types.BaseConfig{Name: "commandless-app"},
				InstallMethod: "apt",
			}
			Expect(mockRepo.SaveApp(app)).To(Succeed())
			installer := &recordingInstaller{}
			useRecordingInstaller(installer)
			cmd := commands.NewUninstallCmd(mockRepo, settings)
			cmd.SetArgs([]string{"--app", app.Name, "--force"})

			Expect(cmd.Execute()).To(MatchError(ContainSubstring("no uninstall or install command")))
			Expect(installer.uninstallCommands).To(BeEmpty())
			_, err := mockRepo.GetApp(app.Name)
			Expect(err).NotTo(HaveOccurred())
		})

		It("ignores resolution failures for apps known to be outside the requested category", func() {
			target := testApp
			target.Name = "development-app"
			target.Category = "Development"
			target.InstallCommand = "development-package"
			target.UninstallCommand = "development-package"
			other := types.AppConfig{
				BaseConfig:    types.BaseConfig{Name: "other-app", Category: "Utilities"},
				InstallMethod: "apt",
			}
			Expect(mockRepo.SaveApp(target)).To(Succeed())
			Expect(mockRepo.SaveApp(other)).To(Succeed())
			Expect(mockRepo.Set("installed-app-definition:other-app", "not-json")).To(Succeed())
			installer := &recordingInstaller{}
			useRecordingInstaller(installer)
			cmd := commands.NewUninstallCmd(mockRepo, settings)
			cmd.SetArgs([]string{"--category", "Development", "--force"})

			Expect(cmd.Execute()).To(Succeed())
			Expect(installer.uninstallCommands).To(Equal([]string{"development-package"}))
			_, err := mockRepo.GetApp(other.Name)
			Expect(err).NotTo(HaveOccurred())
		})

		It("uninstalls explicitly selected dependents in cascade mode", func() {
			dependent := types.AppConfig{
				BaseConfig:    types.BaseConfig{Name: "dependent-app"},
				InstallMethod: "apt", InstallCommand: "dependent-package",
				Dependencies: []string{"test-app"},
			}
			Expect(mockRepo.SaveApp(dependent)).To(Succeed())
			installer := &recordingInstaller{}
			useRecordingInstaller(installer)
			cmd := commands.NewUninstallCmd(mockRepo, settings)
			cmd.SetArgs([]string{"--apps", "dependent-app,test-app", "--cascade", "--force"})

			Expect(cmd.Execute()).To(Succeed())
			Expect(installer.uninstallCommands).To(Equal([]string{"dependent-package", "test-app"}))
			_, err := mockRepo.GetApp(dependent.Name)
			Expect(err).To(HaveOccurred())
		})

		It("returns an error for an unknown app without panicking", func() {
			cmd := commands.NewUninstallCmd(&nilLookupRepository{Repository: mockRepo}, settings)
			cmd.SetArgs([]string{"--app", "non-existent-app", "--force"})

			Expect(cmd.Execute()).To(MatchError(ContainSubstring("non-existent-app")))
		})

		It("skips unresolved apps with unknown categories without failing", func() {
			Expect(mockRepo.AddApp("legacy-unknown-category")).To(Succeed())
			cmd := commands.NewUninstallCmd(mockRepo, settings)
			cmd.SetArgs([]string{"--category", "Development", "--force"})

			Expect(cmd.Execute()).To(Succeed())
			_, err := mockRepo.GetApp("legacy-unknown-category")
			Expect(err).NotTo(HaveOccurred())
		})

		Context("when removing orphans", func() {
			var orphanCalls int

			BeforeEach(func() {
				orphanCalls = 0
				DeferCleanup(commands.SetOrphanRemovalForTest(func(context.Context) {
					orphanCalls++
				}))
			})

			It("runs orphan cleanup after a successful uninstall", func() {
				installer := &recordingInstaller{}
				useRecordingInstaller(installer)
				cmd := commands.NewUninstallCmd(mockRepo, settings)
				cmd.SetArgs([]string{"--app", "test-app", "--force", "--remove-orphans"})

				Expect(cmd.Execute()).To(Succeed())
				Expect(orphanCalls).To(Equal(1))
			})

			It("does not run orphan cleanup without a successful uninstall", func() {
				installer := &recordingInstaller{uninstallErrors: map[string]error{
					"test-app": fmt.Errorf("remove failed"),
				}}
				useRecordingInstaller(installer)
				cmd := commands.NewUninstallCmd(mockRepo, settings)
				cmd.SetArgs([]string{"--app", "test-app", "--force", "--remove-orphans"})

				Expect(cmd.Execute()).To(HaveOccurred())
				Expect(orphanCalls).To(BeZero())
			})
		})
	})
})

var _ = Describe("BackupManager", func() {
	var (
		mockRepo  *mocks.MockRepository
		backupMgr *commands.BackupManager
		tempDir   string
		testApp   types.AppConfig
	)

	BeforeEach(func() {
		mockRepo = mocks.NewMockRepository()

		tempDir = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), tempDir)

		// Create test app with config and data files
		configFile := filepath.Join(tempDir, "test-config.conf")
		dataFile := filepath.Join(tempDir, "test-data.txt")

		// Create test files
		err := os.WriteFile(configFile, []byte("test config content"), 0644)
		Expect(err).NotTo(HaveOccurred())
		err = os.WriteFile(dataFile, []byte("test data content"), 0644)
		Expect(err).NotTo(HaveOccurred())

		testApp = types.AppConfig{
			BaseConfig: types.BaseConfig{
				Name: "test-backup-app",
			},
			ConfigFiles: []types.ConfigFile{
				{Destination: configFile},
			},
			CleanupFiles: []string{dataFile},
		}

		backupMgr = commands.NewBackupManager(mockRepo)

		// Clean up any existing backups to ensure test isolation
		backups, _ := backupMgr.ListBackups()
		for _, backup := range backups {
			os.RemoveAll(backup.BackupPath)
		}
	})

	AfterEach(func() {
		// Clean up test directories and any backup directories created during tests
		os.RemoveAll(tempDir)

		// Clean up any backups created during tests
		if backupMgr != nil {
			backups, _ := backupMgr.ListBackups()
			for _, backup := range backups {
				os.RemoveAll(backup.BackupPath)
			}
		}
	})

	Describe("CreateBackup", func() {
		It("skips package queries when a removal has no packages", func() {
			var calls []string
			recordPackageQueries(&calls)
			ctx := context.Background()
			app := types.AppConfig{BaseConfig: types.BaseConfig{Name: "Docker"}, InstallMethod: "plugin", UninstallCommand: "package-manager-docker remove-engine"}
			entry, err := backupMgr.CreateBackup(ctx, commands.NewRemovalTarget(ctx, app))
			Expect(err).NotTo(HaveOccurred())
			Expect(calls).To(BeEmpty())
			Expect(entry.PackageInfo).To(BeEmpty())
			Expect(entry.Dependencies).To(BeEmpty())
		})
		It("backs up package details and distinct dependents for each removal package", func() {
			var calls []string
			recordPackageQueries(&calls)
			app := types.AppConfig{BaseConfig: types.BaseConfig{Name: "Tools"}, InstallMethod: "dnf", UninstallCommand: "dnf remove git jq"}
			ctx := context.Background()
			entry, err := backupMgr.CreateBackup(ctx, commands.NewRemovalTarget(ctx, app))
			Expect(err).NotTo(HaveOccurred())
			Expect(calls).To(ConsistOf("dnf package-info git", "dnf package-info jq", "dnf dependents git", "dnf dependents jq"))
			Expect(entry.PackageInfo).To(Equal("git info\ncommon\njq info"))
			Expect(entry.Dependencies).To(Equal([]string{"git-lfs", "coreutils", "helper", "other", "git"}))
		})

		It("should create a backup successfully", func() {
			ctx := context.Background()
			backup, err := backupMgr.CreateBackup(ctx, commands.NewRemovalTarget(ctx, testApp))
			Expect(err).NotTo(HaveOccurred())
			Expect(backup).NotTo(BeNil())
			Expect(backup.AppName).To(Equal("test-backup-app"))
			Expect(backup.BackupPath).NotTo(BeEmpty())

			// Verify backup directory exists
			_, err = os.Stat(backup.BackupPath)
			Expect(err).NotTo(HaveOccurred())

			// Verify metadata file exists
			metadataPath := filepath.Join(backup.BackupPath, "backup_info.txt")
			_, err = os.Stat(metadataPath)
			Expect(err).NotTo(HaveOccurred())
		})

		It("should handle missing files gracefully", func() {
			// App with non-existent files
			appWithMissingFiles := types.AppConfig{
				BaseConfig: types.BaseConfig{
					Name: "missing-files-app",
				},
				ConfigFiles: []types.ConfigFile{
					{Destination: "/non/existent/file.conf"},
				},
				CleanupFiles: []string{"/non/existent/data.txt"},
			}

			ctx := context.Background()
			backup, err := backupMgr.CreateBackup(ctx, commands.NewRemovalTarget(ctx, appWithMissingFiles))
			Expect(err).NotTo(HaveOccurred())
			Expect(backup).NotTo(BeNil())

			// Should create backup directory even if no files to backup
			_, err = os.Stat(backup.BackupPath)
			Expect(err).NotTo(HaveOccurred())
		})
	})

	Describe("ListBackups", func() {
		It("should return empty list when no backups exist", func() {
			backups, err := backupMgr.ListBackups()
			Expect(err).NotTo(HaveOccurred())
			Expect(backups).To(BeEmpty())
		})

		It("should list existing backups", func() {
			// Create a backup first
			ctx := context.Background()
			_, err := backupMgr.CreateBackup(ctx, commands.NewRemovalTarget(ctx, testApp))
			Expect(err).NotTo(HaveOccurred())

			backups, err := backupMgr.ListBackups()
			Expect(err).NotTo(HaveOccurred())
			Expect(len(backups)).To(BeNumerically(">=", 1))

			// Find our test app backup
			found := false
			for _, backup := range backups {
				if backup.AppName == "test-backup-app" {
					found = true
					break
				}
			}
			Expect(found).To(BeTrue())
		})
	})
})

var _ = Describe("DependencyManager", func() {
	var (
		mockRepo *mocks.MockRepository
		depMgr   *commands.DependencyManager
	)

	BeforeEach(func() {
		mockRepo = mocks.NewMockRepository()
		depMgr = commands.NewDependencyManager(mockRepo)
	})

	Describe("IsSystemPackage", func() {
		It("should identify critical system packages", func() {
			criticalPackages := []string{
				"libc6", "gcc13", "grub2", "util-linux", "linux-image-6.8", "bash-completion", "rust-coreutils",
				"initramfs", "mkinitcpio", "libgcc", "libselinux", "selinux", "policycoreutils", "archlinux", "libsystemd", "libudev",
				"kernel",
				"systemd",
				"glibc",
				"bash",
				"sudo",
			}

			for _, pkg := range criticalPackages {
				Expect(depMgr.IsSystemPackage(pkg)).To(BeTrue(),
					"Package %s should be identified as a system package", pkg)
			}
		})

		It("should not identify regular packages as system packages", func() {
			regularPackages := []string{
				"ripgrep", "PowerShell", "zsh", "powershell", "cmake",
				"firefox",
				"chrome",
				"vscode",
				"slack",
			}

			for _, pkg := range regularPackages {
				Expect(depMgr.IsSystemPackage(pkg)).To(BeFalse(),
					"Package %s should not be identified as a system package", pkg)
			}
		})
	})
})

func recordPackageQueries(calls *[]string) {
	infos := map[string]sdk.PluginInfo{}
	for _, method := range []string{"apt", "dnf", "brew", "npm", "flatpak", "yum"} {
		infos[method] = sdk.PluginInfo{Commands: []sdk.PluginCommand{{Name: sdk.CommandDependents}, {Name: sdk.CommandPackageInfo}}}
	}
	DeferCleanup(installers.SetProviderPluginInfoForTesting(infos))
	DeferCleanup(installers.SetProviderRequestRunnerForTesting(func(_ context.Context, method string, req sdk.Request) (sdk.Response, error) {
		var item sdk.PackagesItem
		Expect(json.Unmarshal(req.Items[0], &item)).To(Succeed())
		*calls = append(*calls, method+" "+req.Command+" "+item.ID)
		if strings.HasPrefix(item.ID, "broken") {
			return sdk.Response{}, errors.New("query failed")
		}
		lines := []string{"|git-lfs", "git-lfs", "coreutils", "helper", "other", "git"}
		if req.Command == sdk.CommandPackageInfo {
			lines = []string{item.ID + " info", "common"}
		}
		data, err := json.Marshal(lines)
		Expect(err).NotTo(HaveOccurred())
		return sdk.Response{Results: []sdk.Result{{Item: item.ID, Status: sdk.StatusPlanned, Data: data}}}, nil
	}))
}

var _ = Describe("ConflictDetector", func() {
	var (
		mockRepo         *mocks.MockRepository
		conflictDetector *commands.ConflictDetector
		testApps         []types.AppConfig
	)

	BeforeEach(func() {
		mockRepo = mocks.NewMockRepository()
		conflictDetector = commands.NewConflictDetector(mockRepo)

		testApps = []types.AppConfig{
			{
				BaseConfig: types.BaseConfig{
					Name: "regular-app",
				},
				InstallMethod: "apt",
			},
			{
				BaseConfig: types.BaseConfig{
					Name: "system-app",
				},
				InstallMethod: "apt",
			},
		}
	})

	Describe("DetectConflicts", func() {
		DescribeTable("checks removal packages across the selection and retains partial answers", func(cascade bool, severity string) {
			// A Docker service running on the host would add conflicts.
			GinkgoT().Setenv("PATH", GinkgoT().TempDir())
			var calls []string
			recordPackageQueries(&calls)
			apps := []types.AppConfig{
				{BaseConfig: types.BaseConfig{Name: "Developer tools"}, InstallMethod: "apt", UninstallCommand: "apt remove broken git broken2", ConfigFiles: []types.ConfigFile{{Destination: "/etc/foo"}}},
				{BaseConfig: types.BaseConfig{Name: "Helpers"}, InstallMethod: "apt", ProviderConfig: map[string]any{"packages": []string{"helper"}}, UninstallCommand: "other"},
				{BaseConfig: types.BaseConfig{Name: "Extras"}, InstallMethod: "brew", InstallCommand: "other"},
				{BaseConfig: types.BaseConfig{Name: "Docker"}, InstallMethod: "plugin", UninstallCommand: "package-manager-docker remove-engine"},
			}
			ctx := context.Background()
			var warnings bytes.Buffer
			conflicts := conflictDetector.DetectConflicts(ctx, commands.RemovalTargets(ctx, apps), cascade, false, &warnings)
			Expect(warnings.String()).To(Equal("Dependents of broken, broken2 were not checked: query failed\nDependents of Docker were not checked: its plugin chooses the packages it removes\n"))
			Expect(calls).To(Equal([]string{"apt dependents broken", "apt dependents git", "apt dependents broken2", "apt dependents helper"}))
			Expect(conflicts).To(HaveLen(5))
			Expect(conflicts).To(ContainElement(HaveField("Type", commands.ConflictTypeFileConflict)))
			Expect(conflicts).To(ContainElement(And(HaveField("Severity", "critical"), HaveField("Description", ContainSubstring("'coreutils' depends on 'git'")))))
			Expect(conflicts).To(ContainElement(And(HaveField("Severity", severity), HaveField("Description", ContainSubstring("depend on git and may be removed with it: git-lfs, other")))))
		}, Entry("warning", false, "warning"), Entry("cascade", true, "info"))

		It("keeps a dependent when only another package database's copy is removed", func() {
			GinkgoT().Setenv("PATH", GinkgoT().TempDir())
			var calls []string
			recordPackageQueries(&calls)
			apps := []types.AppConfig{
				{BaseConfig: types.BaseConfig{Name: "Git"}, InstallMethod: "apt", UninstallCommand: "git"},
				{BaseConfig: types.BaseConfig{Name: "Helper"}, InstallMethod: "apt", UninstallCommand: "helper"},
				{BaseConfig: types.BaseConfig{Name: "Other"}, InstallMethod: "dnf", UninstallCommand: "other"},
			}
			ctx := context.Background()
			conflicts := conflictDetector.DetectConflicts(ctx, commands.RemovalTargets(ctx, apps), false, false, &bytes.Buffer{})
			Expect(conflicts).To(ContainElement(HaveField("Description", "Installed packages depend on git and may be removed with it: git-lfs, other")))
		})

		DescribeTable("keeps system, service and file checks independent of dependent queries", func(dryRun bool) {
			if runtime.GOOS == "windows" {
				Skip("systemctl fixture requires a shell")
			}
			bin := GinkgoT().TempDir()
			Expect(os.WriteFile(filepath.Join(bin, "systemctl"), []byte("#!/bin/sh\necho active\n"), 0755)).To(Succeed())
			GinkgoT().Setenv("PATH", bin)
			var calls []string
			recordPackageQueries(&calls)
			apps := []types.AppConfig{
				{BaseConfig: types.BaseConfig{Name: "Shell Tools"}, InstallMethod: "apt", InstallCommand: "apt install broken bash", ConfigFiles: []types.ConfigFile{{Destination: "/etc/foo"}}},
				{BaseConfig: types.BaseConfig{Name: "mysql"}, InstallMethod: "apt", InstallCommand: "broken"},
			}
			var warnings bytes.Buffer
			ctx := context.Background()
			conflicts := conflictDetector.DetectConflicts(ctx, commands.RemovalTargets(ctx, apps), false, dryRun, &warnings)
			Expect(conflicts).To(ContainElement(HaveField("Type", commands.ConflictTypeSystemPackage)))
			Expect(conflicts).To(ContainElement(HaveField("Type", commands.ConflictTypeFileConflict)))
			Expect(conflicts).To(ContainElement(HaveField("Type", commands.ConflictTypeActiveService)))
			if dryRun {
				Expect(calls).To(BeEmpty())
				Expect(warnings.String()).To(BeEmpty())
			} else {
				Expect(calls).To(HaveLen(3))
				Expect(strings.Count(warnings.String(), "Dependents of broken")).To(Equal(2))
			}
		}, Entry("dry run", true), Entry("query failure", false))

		It("should detect no conflicts for regular apps", func() {
			ctx := context.Background()
			conflicts := conflictDetector.DetectConflicts(ctx, commands.RemovalTargets(ctx, testApps[:1]), false, false, &bytes.Buffer{})

			// Should have minimal or no conflicts for regular apps
			criticalConflicts := 0
			for _, conflict := range conflicts {
				if conflict.Severity == "critical" {
					criticalConflicts++
				}
			}
			Expect(criticalConflicts).To(BeZero())
		})

		It("should provide conflict summary", func() {
			ctx := context.Background()
			conflicts := conflictDetector.DetectConflicts(ctx, commands.RemovalTargets(ctx, testApps), false, false, &bytes.Buffer{})

			summary := conflictDetector.SummarizeConflicts(conflicts)
			Expect(summary.TotalConflicts).To(Equal(len(conflicts)))
			Expect(summary.CanProceed).To(Equal(summary.CriticalCount == 0))
		})
	})
})

var _ = Describe("Rollback Command", func() {
	var (
		mockRepo *mocks.MockRepository
		settings config.CrossPlatformSettings
	)

	BeforeEach(func() {
		mockRepo = mocks.NewMockRepository()
		settings = config.CrossPlatformSettings{}
	})

	Describe("NewRollbackCmd", func() {
		It("should create rollback command with all flags", func() {
			cmd := commands.NewRollbackCmd(mockRepo, settings)
			Expect(cmd).NotTo(BeNil())
			Expect(cmd.Use).To(Equal("rollback"))

			// Check that all expected flags are present
			flags := cmd.Flags()
			Expect(flags.Lookup("app")).NotTo(BeNil())
			Expect(flags.Lookup("list")).NotTo(BeNil())
			Expect(flags.Lookup("force")).NotTo(BeNil())
			Expect(flags.Lookup("restore-config")).NotTo(BeNil())
			Expect(flags.Lookup("restore-data")).NotTo(BeNil())
		})
	})

	Describe("List rollbacks", func() {
		It("should handle empty rollback list", func() {
			cmd := commands.NewRollbackCmd(mockRepo, settings)
			cmd.SetArgs([]string{"--list"})

			err := cmd.Execute()
			Expect(err).NotTo(HaveOccurred())
		})
	})
})

type recordingProviderItemInstaller struct {
	installedPackage string
	probeErr         error
	probedName       string
	probedConfig     map[string]any
	probedPackages   []string
	removedName      string
	removedConfig    map[string]any
	uninstallCalls   int
	uninstallResp    sdk.Response
}

func (r *recordingProviderItemInstaller) Install(string, types.Repository) error { return nil }
func (r *recordingProviderItemInstaller) Uninstall(string, types.Repository) error {
	return nil
}
func (r *recordingProviderItemInstaller) IsInstalled(string) (bool, error) {
	return false, errors.New("expected structured probe")
}
func (r *recordingProviderItemInstaller) IsInstalledItem(appName string, providerConfig map[string]any) (bool, error) {
	r.probedName = appName
	r.probedConfig = providerConfig
	packages := (types.InstallOption{Config: providerConfig}).Packages()
	r.probedPackages = append(r.probedPackages, packages...)
	return len(packages) == 1 && packages[0] == r.installedPackage, r.probeErr
}
func (r *recordingProviderItemInstaller) UninstallItem(_ context.Context, appName string, providerConfig map[string]any) (sdk.Response, error) {
	r.uninstallCalls++
	r.removedName = appName
	r.removedConfig = providerConfig
	if len(r.uninstallResp.Results) > 0 {
		return r.uninstallResp, nil
	}
	return sdk.Response{Results: []sdk.Result{{Item: appName, Status: sdk.StatusRemoved}}}, nil
}

var _ = Describe("structured uninstall presence", func() {
	DescribeTable("shows distinct Visual Studio uninstall results", func(data, label string, failed bool) {
		viper.Reset()
		DeferCleanup(viper.Reset)
		testhelper.SetProfileEnv(GinkgoT(), GinkgoT().TempDir())
		DeferCleanup(types.PinCatalogOSForTesting("windows"))
		repo := mocks.NewMockRepository()
		const pkg = "Microsoft.VisualStudio.Community"
		Expect(repo.SaveApp(types.AppConfig{BaseConfig: types.BaseConfig{Name: "IDE"}, InstallMethod: "winget", InstallScope: "system",
			Packages: []string{pkg}, ProviderConfig: map[string]any{"packages": []string{pkg}, "visual_studio": map[string]any{"components": []string{"android"}}},
		})).To(Succeed())
		result := sdk.Result{Item: "IDE", Status: sdk.StatusRemoved, Data: []byte(data)}
		if failed {
			result.Status = sdk.StatusFailed
			result.Error = "installer stopped"
		}
		recorder := &recordingProviderItemInstaller{installedPackage: pkg, uninstallResp: sdk.Response{Results: []sdk.Result{result}}}
		DeferCleanup(commands.SetUninstallInstallerForTest(func(context.Context, string) types.BaseInstaller { return recorder }))
		var out bytes.Buffer
		cmd := commands.NewUninstallCmd(repo, config.CrossPlatformSettings{})
		cmd.SetOut(&out)
		cmd.SetArgs([]string{"--app", "IDE", "--force", "--backup=false", "--keep-config", "--keep-data"})
		err := cmd.Execute()
		Expect(out.String()).To(ContainSubstring(label+" IDE:"), "%v", err)
		Expect(err != nil).To(Equal(failed))
		_, err = repo.GetApp("IDE")
		Expect(err == nil).To(Equal(failed))
	}, Entry("restart", `{"restart_required":true}`, "restart needed", false),
		Entry("cancelled", `{"reason":"cancelled"}`, "cancelled", true),
		Entry("admin", `{"reason":"administrator_rights"}`, "administrator rights needed", true))

	It("says that Windows needs a restart also when the feature is off already", func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		testhelper.SetProfileEnv(GinkgoT(), GinkgoT().TempDir())
		DeferCleanup(types.PinCatalogOSForTesting("windows"))
		repo := mocks.NewMockRepository()
		Expect(repo.SaveApp(types.AppConfig{BaseConfig: types.BaseConfig{Name: "Platform"}, InstallMethod: types.InstallMethodWindowsFeature,
			ProviderConfig: map[string]any{"features": []string{"HypervisorPlatform"}}})).To(Succeed())
		recorder := &recordingProviderItemInstaller{uninstallResp: sdk.Response{Results: []sdk.Result{{
			Item: "Platform", Status: sdk.StatusNotInstalled, Data: []byte(`{"restart_required":true}`)}}}}
		DeferCleanup(commands.SetUninstallInstallerForTest(func(context.Context, string) types.BaseInstaller { return recorder }))
		var out bytes.Buffer
		cmd := commands.NewUninstallCmd(repo, config.CrossPlatformSettings{})
		cmd.SetOut(&out)
		cmd.SetArgs([]string{"--app", "Platform", "--force", "--backup=false", "--keep-config", "--keep-data"})
		Expect(cmd.Execute()).To(Succeed())
		Expect(out.String()).To(And(ContainSubstring("restart needed Platform:"), ContainSubstring("Not installed (skipping)")))
	})

	It("keeps the record and aborts before removal on a probe error", func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		testhelper.SetProfileEnv(GinkgoT(), GinkgoT().TempDir())
		repo := mocks.NewMockRepository()
		Expect(repo.SaveApp(types.AppConfig{
			BaseConfig: types.BaseConfig{Name: "tool"}, InstallMethod: "apt",
			ProviderConfig: map[string]any{"packages": []string{"tool"}},
		})).To(Succeed())
		recorder := &recordingProviderItemInstaller{probeErr: errors.New("probe failed")}
		DeferCleanup(commands.SetUninstallInstallerForTest(func(context.Context, string) types.BaseInstaller {
			return recorder
		}))
		cmd := commands.NewUninstallCmd(repo, config.CrossPlatformSettings{})
		cmd.SetArgs([]string{"--app", "tool", "--force"})
		Expect(cmd.Execute()).To(MatchError(ContainSubstring("probe failed")))
		Expect(recorder.uninstallCalls).To(BeZero())
		Expect(repo.GetApp("tool")).NotTo(BeNil())
	})

	It("says the package was absent when only an owned repository was cleaned up", func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		testhelper.SetProfileEnv(GinkgoT(), GinkgoT().TempDir())
		repo := mocks.NewMockRepository()
		Expect(repo.SaveApp(types.AppConfig{
			BaseConfig: types.BaseConfig{Name: "tool"}, InstallMethod: "brew",
			Packages: []string{"tool"}, ProviderConfig: map[string]any{"packages": []string{"tool"}, "formula": true},
		})).To(Succeed())
		recorder := &recordingProviderItemInstaller{uninstallResp: sdk.Response{Results: []sdk.Result{{
			Item: "tool", Status: sdk.StatusRemoved,
			Changes: []sdk.Change{{Kind: "repository", Action: "removed", Name: "acme/tools"}},
		}}}}
		DeferCleanup(commands.SetUninstallInstallerForTest(func(context.Context, string) types.BaseInstaller {
			return recorder
		}))
		var out bytes.Buffer
		cmd := commands.NewUninstallCmd(repo, config.CrossPlatformSettings{})
		cmd.SetOut(&out)
		cmd.SetArgs([]string{"--app", "tool", "--force", "--backup=false", "--keep-config", "--keep-data"})
		Expect(cmd.Execute()).To(Succeed())
		Expect(out.String()).To(ContainSubstring("Removed repository: acme/tools"))
		Expect(out.String()).To(ContainSubstring("Package already absent; cleaned up DevEx-owned repository files"))
		Expect(out.String()).NotTo(ContainSubstring("Not installed (skipping)"))
		_, err := repo.GetApp("tool")
		Expect(err).To(HaveOccurred())
	})

	It("still says not installed when nothing was cleaned up", func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		testhelper.SetProfileEnv(GinkgoT(), GinkgoT().TempDir())
		repo := mocks.NewMockRepository()
		Expect(repo.SaveApp(types.AppConfig{
			BaseConfig: types.BaseConfig{Name: "tool"}, InstallMethod: "brew",
			Packages: []string{"tool"}, ProviderConfig: map[string]any{"packages": []string{"tool"}, "formula": true},
		})).To(Succeed())
		recorder := &recordingProviderItemInstaller{uninstallResp: sdk.Response{Results: []sdk.Result{{
			Item: "tool", Status: sdk.StatusNotInstalled,
		}}}}
		DeferCleanup(commands.SetUninstallInstallerForTest(func(context.Context, string) types.BaseInstaller {
			return recorder
		}))
		var out bytes.Buffer
		cmd := commands.NewUninstallCmd(repo, config.CrossPlatformSettings{})
		cmd.SetOut(&out)
		cmd.SetArgs([]string{"--app", "tool", "--force", "--backup=false", "--keep-config", "--keep-data"})
		Expect(cmd.Execute()).To(Succeed())
		Expect(out.String()).To(ContainSubstring("Not installed (skipping)"))
		Expect(out.String()).NotTo(ContainSubstring("cleaned up DevEx-owned repository files"))
		_, err := repo.GetApp("tool")
		Expect(err).To(HaveOccurred())
	})

	DescribeTable("limits services and backups to installed packages", func(packages []string, installed string) {
		if runtime.GOOS == "windows" {
			Skip("fake sudo uses a POSIX shell")
		}
		viper.Reset()
		DeferCleanup(viper.Reset)
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv("PATH", home)
		logPath := filepath.Join(home, "services")
		GinkgoT().Setenv("SERVICE_LOG", logPath)
		Expect(os.WriteFile(filepath.Join(home, "sudo"), []byte("#!/bin/sh\necho \"$*\" >> \"$SERVICE_LOG\"\n"), 0o700)).To(Succeed())
		bin, err := os.OpenRoot(home)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(bin.Close)
		Expect(bin.WriteFile("systemctl", []byte("#!/bin/sh\nprintf 'Id=mysql.service\\nLoadState=loaded\\n'\n"), 0o700)).To(Succeed())

		repo := mocks.NewMockRepository()
		configMap := map[string]any{"packages": packages, "formula": true}
		Expect(repo.SaveApp(types.AppConfig{
			BaseConfig: types.BaseConfig{Name: "mysql"}, InstallMethod: "brew",
			Packages: packages, ProviderConfig: configMap,
		})).To(Succeed())
		recorder := &recordingProviderItemInstaller{installedPackage: installed}
		if installed == "" {
			recorder.uninstallResp = sdk.Response{Results: []sdk.Result{{Item: "mysql", Status: sdk.StatusNotInstalled}}}
		}
		DeferCleanup(commands.SetUninstallInstallerForTest(func(context.Context, string) types.BaseInstaller {
			return recorder
		}))
		var out bytes.Buffer
		cmd := commands.NewUninstallCmd(repo, config.CrossPlatformSettings{HomeDir: home})
		cmd.SetOut(&out)
		cmd.SetArgs([]string{"--app", "mysql", "--force", "--stop-services", "--backup", "--keep-config", "--keep-data"})
		Expect(cmd.Execute()).To(Succeed())
		Expect(recorder.uninstallCalls).To(Equal(1))
		Expect(recorder.removedConfig).To(Equal(configMap))
		_, err = repo.GetApp("mysql")
		Expect(err).To(HaveOccurred())
		backups, err := commands.NewBackupManager(repo).ListBackups()
		Expect(err).NotTo(HaveOccurred())
		if installed == "" {
			Expect(logPath).NotTo(BeAnExistingFile())
			Expect(backups).To(BeEmpty())
			Expect(out.String()).NotTo(ContainSubstring("retrying requested cleanup"))
		} else {
			log, err := os.ReadFile(logPath)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(log)).To(ContainSubstring("systemctl stop mysql.service"))
			Expect(backups).To(HaveLen(1))
		}
		Expect(recorder.probedName).To(Equal("mysql"))
		Expect(recorder.probedConfig).To(HaveKeyWithValue("formula", true))
	},
		Entry("absent", []string{"mysql"}, ""),
		Entry("present", []string{"mysql"}, "mysql"),
		Entry("partially installed", []string{"client", "mysql"}, "mysql"),
	)
})

var _ = Describe("APT uninstall delegation to provider plugin", func() {
	It("delegates partial structured apt apps to UninstallItem and prints non-package removed/skipped changes", func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		homeDir := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), homeDir)

		repo := mocks.NewMockRepository()
		Expect(repo.AddApp("GitHub CLI")).To(Succeed())

		gh := types.CrossPlatformApp{
			Name:        "GitHub CLI",
			Description: "GitHub CLI",
			Category:    "Development",
			Install: []types.InstallOption{{
				Provider: "apt",
				Config: map[string]any{
					"packages": []string{"gh", "gh-extra"},
					"sources": []map[string]any{{
						"name":            "github-cli",
						"uri":             "https://cli.github.com/packages",
						"suites":          []string{"stable"},
						"components":      []string{"main"},
						"key_url":         "https://cli.github.com/packages/githubcli-archive-keyring.gpg",
						"key_fingerprint": "7F38BBB59D064DBCB3D84D725612B36462313325",
					}},
				},
			}},
		}
		settings := config.CrossPlatformSettings{
			HomeDir:              homeDir,
			ApplicationOverrides: []types.CrossPlatformApp{gh},
		}

		recorder := &recordingProviderItemInstaller{
			installedPackage: "gh",
			uninstallResp: sdk.Response{Results: []sdk.Result{{
				Item:   "GitHub CLI",
				Status: sdk.StatusRemoved,
				Changes: []sdk.Change{
					{Kind: "package", Action: "removed", Name: "gh"},
					{Kind: "apt-source", Action: "removed", Name: "/etc/apt/sources.list.d/github-cli.sources"},
					{Kind: "apt-keyring", Action: "skipped", Name: "/etc/apt/keyrings/github-cli.gpg", Detail: map[string]any{"reason": "referenced"}},
				},
			}}},
		}
		DeferCleanup(commands.SetUninstallInstallerForTest(func(_ context.Context, method string) types.BaseInstaller {
			if method == "apt" {
				return recorder
			}
			return nil
		}))

		var out bytes.Buffer
		cmd := commands.NewUninstallCmd(repo, settings)
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs([]string{"--app", "GitHub CLI", "--force", "--backup=false", "--keep-config", "--keep-data"})
		Expect(cmd.Execute()).To(Succeed())

		Expect(recorder.probedName).To(Equal("GitHub CLI"))
		Expect(recorder.probedConfig).To(HaveKey("sources"))
		Expect(recorder.uninstallCalls).To(Equal(1))
		Expect(recorder.removedName).To(Equal("GitHub CLI"))
		Expect(recorder.removedConfig).To(HaveKey("sources"))

		// Non-package removed and skipped changes are printed without interpreting apt kinds.
		Expect(out.String()).To(ContainSubstring("Removed apt-source: /etc/apt/sources.list.d/github-cli.sources"))
		Expect(out.String()).To(ContainSubstring("Skipped apt-keyring: /etc/apt/keyrings/github-cli.gpg (referenced)"))
		Expect(out.String()).NotTo(ContainSubstring("Removed package:"))

		_, getErr := repo.GetApp("GitHub CLI")
		Expect(getErr).To(HaveOccurred())
	})

	It("does not follow the invoking user's symlinks out of their home under sudo", func() {
		if runtime.GOOS == "windows" {
			Skip("Unix sudo elevation does not apply on Windows")
		}
		aliceHome, outside := GinkgoT().TempDir(), GinkgoT().TempDir()
		kept := filepath.Join(outside, "data")
		Expect(os.WriteFile(kept, []byte("root's"), 0o600)).To(Succeed())
		Expect(os.Symlink(outside, filepath.Join(aliceHome, "linked"))).To(Succeed())
		DeferCleanup(testhelper.FakeSudo(GinkgoT().TempDir(), aliceHome, "alice", os.Geteuid()+100, os.Getegid()+100))

		Expect(commands.RemoveFileIfExists("~/linked/data")).NotTo(Succeed())
		Expect(kept).To(BeAnExistingFile())
		Expect(commands.RemoveFileIfExists("~/missing/data")).To(Succeed())

		// An absolute symlink that stays in the home still works.
		inside := filepath.Join(aliceHome, "dotfiles", "data")
		Expect(os.MkdirAll(inside, 0o700)).To(Succeed())
		Expect(os.Symlink(filepath.Dir(inside), filepath.Join(aliceHome, "config"))).To(Succeed())
		Expect(commands.RemoveFileIfExists("~/config/data")).To(Succeed())
		Expect(inside).NotTo(BeADirectory())

		// Nor can one lead back to the home itself.
		Expect(os.Symlink(filepath.Dir(aliceHome), filepath.Join(aliceHome, "up"))).To(Succeed())
		Expect(commands.RemoveFileIfExists("~/up/" + filepath.Base(aliceHome))).NotTo(Succeed())
		Expect(filepath.Join(aliceHome, "dotfiles")).To(BeADirectory())
	})

	It("cleans up ~/ cleanup files and managed config files in the invoking user's home under sudo without touching root's home", func() {
		if runtime.GOOS == "windows" {
			Skip("Unix sudo elevation does not apply on Windows")
		}
		rootHome := GinkgoT().TempDir()
		aliceHome := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), rootHome)
		DeferCleanup(testhelper.FakeSudo(rootHome, aliceHome, "alice", os.Geteuid()+100, os.Getegid()+100))
		DeferCleanup(homeowner.SetChownForTest(func(*os.File, string, int, int) error { return nil }))

		// Seed matching paths in both homes; only alice's must be removed.
		aliceCleanup := filepath.Join(aliceHome, "cleanup-data")
		rootCleanup := filepath.Join(rootHome, "cleanup-data")
		Expect(os.WriteFile(aliceCleanup, []byte("alice"), 0o600)).To(Succeed())
		Expect(os.WriteFile(rootCleanup, []byte("root"), 0o600)).To(Succeed())

		src := filepath.Join(GinkgoT().TempDir(), "app.conf")
		Expect(os.WriteFile(src, []byte("managed\n"), 0o600)).To(Succeed())
		applied := configfiles.Apply(context.Background(), "sudo-cleanup-app", []types.ConfigFile{
			{Source: src, Destination: "~/.config/sudo-cleanup-app/app.conf"},
		}, false, nil)
		Expect(applied.Warnings).To(BeEmpty())
		aliceManaged := filepath.Join(aliceHome, ".config", "sudo-cleanup-app", "app.conf")
		Expect(aliceManaged).To(BeAnExistingFile())

		rootManaged := filepath.Join(rootHome, ".config", "sudo-cleanup-app", "app.conf")
		Expect(os.MkdirAll(filepath.Dir(rootManaged), 0o700)).To(Succeed())
		Expect(os.WriteFile(rootManaged, []byte("managed\n"), 0o600)).To(Succeed())

		repo := mocks.NewMockRepository()
		Expect(repo.SaveApp(types.AppConfig{
			BaseConfig: types.BaseConfig{
				Name:        "sudo-cleanup-app",
				Description: "Sudo cleanup probe",
			},
			InstallMethod:    "apt",
			InstallCommand:   "sudo-cleanup-app",
			UninstallCommand: "sudo-cleanup-app",
			CleanupFiles:     []string{"~/cleanup-data"},
		})).To(Succeed())

		installer := &recordingInstaller{}
		useRecordingInstaller(installer)

		cmd := commands.NewUninstallCmd(repo, config.CrossPlatformSettings{HomeDir: aliceHome})
		cmd.SetArgs([]string{"--app", "sudo-cleanup-app", "--force", "--backup=false", "--stop-services=false"})
		Expect(cmd.Execute()).To(Succeed())

		Expect(aliceCleanup).NotTo(BeAnExistingFile())
		Expect(aliceManaged).NotTo(BeAnExistingFile())
		Expect(rootCleanup).To(BeAnExistingFile())
		Expect(rootManaged).To(BeAnExistingFile())
	})
})
