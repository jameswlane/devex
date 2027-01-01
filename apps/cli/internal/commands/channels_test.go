package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"
	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/commands/status"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/inventory"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
)

type channelTestInstaller struct {
	uninstalled []string
	installed   map[string]bool
}

func (i *channelTestInstaller) Install(string, types.Repository) error { return nil }

func (i *channelTestInstaller) Uninstall(command string, _ types.Repository) error {
	i.uninstalled = append(i.uninstalled, command)
	return nil
}

func (i *channelTestInstaller) IsInstalled(command string) (bool, error) {
	if i.installed != nil {
		return i.installed[command], nil
	}
	return true, nil
}

func channelTestSettings(homeDir string) config.CrossPlatformSettings {
	return config.CrossPlatformSettings{
		HomeDir: homeDir,
		ApplicationOverrides: []types.CrossPlatformApp{
			{
				Name:        "Kimi Code",
				Description: "Moonshot AI coding agent CLI",
				Category:    "AI Coding Agents",
				Default:     false,
				Install: []types.InstallOption{
					{
						Provider:  "curlpipe",
						Platforms: []string{"linux"},
						Official:  true,
						Scope:     "user",
						Config: map[string]any{"options": map[string]any{
							"url":               "https://code.kimi.com/kimi-code/install.sh",
							"uninstall_command": "rm -f ~/.kimi-code/bin/kimi",
						}},
					},
					{
						Provider:  "mise",
						Platforms: []string{"linux"},
						Official:  true,
						Config: map[string]any{
							"packages": []string{"node@lts", "npm:@moonshot-ai/kimi-code@latest"},
							"options":  map[string]any{"uninstall_command": "npm:@moonshot-ai/kimi-code"},
						},
					},
				},
			},
			{
				Name:        "Ghostty",
				Description: "GPU-accelerated terminal",
				Category:    "Terminal Emulators",
				Default:     false,
				Install: []types.InstallOption{
					{
						Provider:  "apt",
						Platforms: []string{"linux"},
						Official:  true,
						Config: map[string]any{
							"packages": []string{"ghostty"},
							"options":  map[string]any{"uninstall_command": "ghostty"},
						},
					},
					{
						Provider:  "snap",
						Platforms: []string{"linux"},
						Official:  false,
						Config: map[string]any{
							"packages": []string{"ghostty"},
							"options":  map[string]any{"flags": []string{"--classic"}, "uninstall_command": "ghostty"},
						},
					},
				},
			},
			{
				Name:        "ScriptOnly",
				Description: "Tool whose curlpipe channel cannot uninstall automatically",
				Category:    "Development Tools",
				Default:     false,
				Install: []types.InstallOption{
					{
						Provider:  "curlpipe",
						Platforms: []string{"linux"},
						Official:  true,
						Scope:     "user",
						Config:    map[string]any{"url": "https://example.invalid/install.sh"},
					},
					{
						Provider:  "mise",
						Platforms: []string{"linux"},
						Official:  false,
						Config: map[string]any{
							"packages": []string{"scriptonly@latest"},
							"options":  map[string]any{"uninstall_command": "scriptonly"},
						},
					},
				},
			},
		},
	}
}

type channelInstallPlanEnvelope struct {
	Apps  []agentapi.PlannedApp `json:"apps"`
	Roots []string              `json:"roots"`
	Error *agentapi.Error       `json:"error"`
}

var _ = Describe("Install Channels CLI", func() {
	var (
		tempHome string
		repo     *mocks.MockRepository
		settings config.CrossPlatformSettings
		out      bytes.Buffer
		errOut   bytes.Buffer
	)

	runRoot := func(args ...string) error {
		out.Reset()
		errOut.Reset()
		cmd := NewRootCmd("test", repo, settings)
		cmd.SetOut(&out)
		cmd.SetErr(&errOut)
		cmd.SetArgs(args)
		return cmd.Execute()
	}

	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{OS: "linux", Distribution: "ubuntu", Version: "26.04"}))

		tempHome = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), tempHome)
		GinkgoT().Setenv("DEVEX_CHANNEL", "")

		repo = mocks.NewMockRepository()
		settings = channelTestSettings(tempHome)
		out.Reset()
		errOut.Reset()
	})

	Describe("dependencies on a per-app channel preference (CR r10)", func() {
		BeforeEach(func() {
			settings.ApplicationOverrides = append(settings.ApplicationOverrides, types.CrossPlatformApp{
				Name:      "Ghostty Theme",
				Category:  "Terminal Emulators",
				DependsOn: []string{"ghostty"},
				Install:   []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Official: true, Config: map[string]any{"packages": []string{"ghostty-theme"}}}},
			})
			viper.Set("channels", map[string]string{"Ghostty": "snap"})
		})

		It("still resolves a dependency named by the catalog command after its channel changes", func() {
			settings.ApplicationOverrides = append(settings.ApplicationOverrides,
				types.CrossPlatformApp{
					Name:     "Tool",
					Category: "Development Tools",
					Install: []types.InstallOption{
						{Provider: "apt", Platforms: []string{"linux"}, Official: true, Config: map[string]any{"packages": []string{"tool-pkg"}}},
						{Provider: "snap", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"tool-snap"}}},
					},
				},
				types.CrossPlatformApp{
					Name:      "Tool Plugin",
					Category:  "Development Tools",
					DependsOn: []string{"tool-pkg"},
					Install:   []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Official: true, Config: map[string]any{"packages": []string{"tool-plugin"}}}},
				},
			)
			viper.Set("channels", map[string]string{"Ghostty": "snap", "Tool": "snap"})
			plan, err := agentapi.PlanInstall(context.Background(), settings, agentapi.PlanRequest{Names: []string{"Tool Plugin"}, Repo: repo})
			Expect(err).NotTo(HaveOccurred())
			Expect(plan.DependencyOrder).To(Equal([]string{"Tool", "Tool Plugin"}))
		})

		It("leaves an installed dependency on its recorded channel instead of switching it (#721)", func() {
			aptGhostty, err := settings.ApplicationOverrides[1].WithChannel("apt")
			Expect(err).NotTo(HaveOccurred())
			Expect(repo.AddApp(aptGhostty.Name)).To(Succeed())
			Expect(inventory.Record(context.Background(), repo, aptGhostty, inventory.RecordOptions{
				Query: func(context.Context, string, string) (bool, string, error) { return true, "1.0.0", nil },
			})).To(Succeed())

			plan, err := agentapi.PlanInstall(context.Background(), settings, agentapi.PlanRequest{Names: []string{"Ghostty Theme"}, Repo: repo, RefuseChannelSwitch: true})
			Expect(err).NotTo(HaveOccurred())
			Expect(plan.DependencyOrder).To(Equal([]string{"Ghostty Theme"}))
		})
	})

	It("blocks a channel switch when the old provider has no catalog metadata", func() {
		Expect(repo.SaveApp(types.AppConfig{BaseConfig: types.BaseConfig{Name: "Ghostty"}, Channel: "apt", InstallMethod: "apt", UninstallCommand: "old-ghostty"})).To(Succeed())
		next, err := settings.ApplicationOverrides[1].WithChannel("snap")
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(providers.PinForTesting())
		plan, switching := detectChannelSwitch(repo, next)
		Expect(switching).To(BeTrue())
		Expect(plan.CanRemove).To(BeFalse())
		Expect(plan.Reason).To(ContainSubstring("missing catalog metadata"))
	})
	It("removes the tracked package, not today's catalog package, when switching without a receipt (CR r10)", func() {
		Expect(repo.SaveApp(types.AppConfig{
			BaseConfig:       types.BaseConfig{Name: "Ghostty"},
			Channel:          "apt",
			InstallMethod:    "apt",
			InstallCommand:   "old-ghostty",
			UninstallCommand: "old-ghostty",
		})).To(Succeed())
		snapGhostty, err := settings.ApplicationOverrides[1].WithChannel("snap")
		Expect(err).NotTo(HaveOccurred())

		plan, switching := detectChannelSwitch(repo, snapGhostty)
		Expect(switching).To(BeTrue())
		Expect(plan.OldChannel).To(Equal("apt"))
		Expect(plan.OldConfig.InstallCommand).To(Equal("old-ghostty"))
	})

	Describe("channel preference resolution through root command", func() {
		It("selects an alternative channel via --channel on install dry-run JSON", func() {
			Expect(runRoot("install", "Kimi Code", "--channel", "mise", "--dry-run", "--format", "json", "--offline")).To(Succeed())

			var env channelInstallPlanEnvelope
			Expect(json.Unmarshal(out.Bytes(), &env)).To(Succeed())
			Expect(env.Error).To(BeNil())
			Expect(env.Apps).To(HaveLen(1))
			Expect(env.Apps[0].Channel).To(Equal("mise"))
			Expect(env.Apps[0].Method).To(Equal("mise"))
			Expect(env.Apps[0].Channels).To(ConsistOf(
				agentapi.PlanChannel{Name: "curlpipe", Official: true, Default: true},
				agentapi.PlanChannel{Name: "mise", Official: true, Default: false},
			))
		})

		It("honors DEVEX_CHANNEL through root without being shadowed by BindPFlags", func() {
			GinkgoT().Setenv("DEVEX_CHANNEL", "mise")

			Expect(runRoot("install", "Kimi Code", "--dry-run", "--format", "json", "--offline")).To(Succeed())

			var env channelInstallPlanEnvelope
			Expect(json.Unmarshal(out.Bytes(), &env)).To(Succeed())
			Expect(env.Error).To(BeNil())
			Expect(env.Apps).To(HaveLen(1))
			Expect(env.Apps[0].Channel).To(Equal("mise"))
			Expect(env.Apps[0].Method).To(Equal("mise"))
		})

		It("reads channels: and stack: from config.yaml and obeys flag > env > channels > stack", func() {
			cfgDir := devexpaths.ForHome(tempHome).Config
			Expect(os.MkdirAll(cfgDir, 0o700)).To(Succeed())
			cfgYAML := "channels:\n  kimi-code: mise\nstack:\n  default:\n    - snap\n    - curlpipe\n    - apt\n"
			Expect(os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte(cfgYAML), 0o600)).To(Succeed())

			// Config applies channels: to Kimi Code and stack.default to Ghostty.
			Expect(runRoot("install", "Kimi Code", "Ghostty", "--dry-run", "--format", "json", "--offline")).To(Succeed())
			var env channelInstallPlanEnvelope
			Expect(json.Unmarshal(out.Bytes(), &env)).To(Succeed())
			Expect(env.Error).To(BeNil())
			byName := map[string]agentapi.PlannedApp{}
			for _, app := range env.Apps {
				byName[app.Name] = app
			}
			Expect(byName["Kimi Code"].Channel).To(Equal("mise"))
			Expect(byName["Ghostty"].Channel).To(Equal("snap"))

			// DEVEX_CHANNEL overrides channels:, and --channel overrides DEVEX_CHANNEL.
			GinkgoT().Setenv("DEVEX_CHANNEL", "curlpipe")
			for _, tc := range []struct {
				args []string
				want string
			}{
				{[]string{"install", "Kimi Code", "--dry-run", "--format", "json", "--offline"}, "curlpipe"},
				{[]string{"install", "Kimi Code", "--channel", "mise", "--dry-run", "--format", "json", "--offline"}, "mise"},
			} {
				Expect(runRoot(tc.args...)).To(Succeed())
				env = channelInstallPlanEnvelope{}
				Expect(json.Unmarshal(out.Bytes(), &env)).To(Succeed())
				Expect(env.Error).To(BeNil())
				Expect(env.Apps[0].Channel).To(Equal(tc.want), "%v", tc.args)
			}
			GinkgoT().Setenv("DEVEX_CHANNEL", "")

			// --channel official overrides config preferences.
			Expect(runRoot("install", "Ghostty", "--channel", "official", "--dry-run", "--format", "json", "--offline")).To(Succeed())
			env = channelInstallPlanEnvelope{}
			Expect(json.Unmarshal(out.Bytes(), &env)).To(Succeed())
			Expect(env.Error).To(BeNil())
			Expect(env.Apps[0].Channel).To(Equal("apt"))
		})

		It("refuses an install channel with --template", func() {
			err := runRoot("install", "--template", "databases", "--channel", "mise", "--dry-run", "--offline")
			Expect(err).To(MatchError(ContainSubstring("--template does not support install channels")))
		})

		It("reports offered channels when --channel is unknown or missing on some selected apps", func() {
			err := runRoot("install", "Kimi Code", "--channel", "brew", "--dry-run", "--offline")
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring(`Kimi Code has no channel "brew" on linux`))
			Expect(err.Error()).To(ContainSubstring(`curlpipe (official, default)`))
			Expect(err.Error()).To(ContainSubstring(`mise`))

			// Multi-app request: Kimi Code offers mise, Ghostty does not.
			err = runRoot("install", "Kimi Code", "Ghostty", "--channel", "mise", "--dry-run", "--offline")
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring(`Ghostty`))
			Expect(err.Error()).To(ContainSubstring(`channel "mise"`))
		})
	})

	Describe("showing channels in list and status", func() {
		It("includes selected channel and offered channels in devex list available JSON and table output", func() {
			Expect(runRoot("list", "available", "--search", "Ghostty", "--format", "json", "--offline")).To(Succeed())
			var apps []agentapi.AvailableApp
			Expect(json.Unmarshal(out.Bytes(), &apps)).To(Succeed())
			Expect(apps).To(HaveLen(1))
			Expect(apps[0].Channel).To(Equal("apt"))
			Expect(apps[0].Channels).To(HaveLen(2))
			Expect(apps[0].Channels[0].Name).To(Equal("apt"))
			Expect(apps[0].Channels[0].Official).To(BeTrue())
			Expect(apps[0].Channels[1].Name).To(Equal("snap"))
			Expect(apps[0].Channels[1].Official).To(BeFalse())

			Expect(runRoot("list", "available", "--search", "Ghostty", "--offline")).To(Succeed())
			Expect(out.String()).To(ContainSubstring("apt (official)"))
			Expect(out.String()).To(ContainSubstring("snap"))
		})

		It("uses the recorded channel in devex status even when config prefers another channel", func() {
			viper.Set("stack", map[string]any{"default": []any{"snap"}})

			aptGhostty, err := settings.ApplicationOverrides[1].WithChannel("apt")
			Expect(err).NotTo(HaveOccurred())
			Expect(repo.SaveApp(aptGhostty.ToLegacyAppConfig())).To(Succeed())
			Expect(inventory.Record(context.Background(), repo, aptGhostty, inventory.RecordOptions{
				Query: func(context.Context, string, string) (bool, string, error) {
					return true, "1.0.0", nil
				},
			})).To(Succeed())

			statusResult, err := agentapi.Status(context.Background(), settings, repo, agentapi.StatusRequest{Names: []string{"Ghostty"}}, func(_ context.Context, _ types.AppConfig) (bool, error) {
				return true, nil
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(statusResult).To(HaveLen(1))
			Expect(statusResult[0].Channel).To(Equal("apt"))
			Expect(statusResult[0].InstallMethod).To(Equal("apt"))
		})
	})

	Describe("status with a recorded channel it cannot resolve", func() {
		It("reports unknown with the reason and never probes, also under a category filter (M4/T1)", func() {
			Expect(repo.AddApp("Ghostty")).To(Succeed())
			Expect(repo.Set(inventory.ReceiptKey("Ghostty"), `{"manager":"flatpak","channel":"flatpak"}`)).To(Succeed())
			probed := false
			probe := func(context.Context, types.AppConfig) (bool, error) {
				probed = true
				return true, nil
			}
			for _, req := range []agentapi.StatusRequest{{Names: []string{"Ghostty"}}, {Category: "Terminal Emulators"}} {
				results, _ := agentapi.Status(context.Background(), settings, repo, req, probe)
				Expect(results).To(HaveLen(1))
				Expect(results[0].Status).To(Equal("unknown"))
				Expect(results[0].InstallMethod).To(BeEmpty())
				Expect(results[0].Issues).To(ContainElement(ContainSubstring(`Recorded install channel cannot be resolved`)))
			}
			Expect(probed).To(BeFalse())
		})

		It("names the unresolved channel for devex status --fix --category (M4)", func() {
			Expect(repo.AddApp("Ghostty")).To(Succeed())
			Expect(repo.Set(inventory.ReceiptKey("Ghostty"), `{"manager":"flatpak","channel":"flatpak"}`)).To(Succeed())
			tracked, err := listTrackedApps(repo, settings)
			Expect(err).NotTo(HaveOccurred())
			Expect(tracked).To(HaveLen(1))
			Expect(tracked[0].Category).To(Equal("Terminal Emulators"))
			Expect(tracked[0].InstallMethod).To(BeEmpty())
			Expect(unresolvedChannelReason(repo, settings, tracked[0])).To(ContainSubstring(`"flatpak"`))
		})

		It("names the unresolved channel for a lowercase devex status --fix --app (V1)", func() {
			Expect(repo.AddApp("Ghostty")).To(Succeed())
			Expect(repo.Set(inventory.ReceiptKey("Ghostty"), `{"manager":"flatpak","channel":"flatpak"}`)).To(Succeed())
			captured, err := os.CreateTemp(GinkgoT().TempDir(), "status")
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(captured.Close)
			realStdout := os.Stdout
			os.Stdout = captured
			DeferCleanup(func() { os.Stdout = realStdout })
			cmd := NewStatusCmdWithPluginProvider(repo, settings, nil)
			cmd.SetOut(&out)
			cmd.SetErr(&errOut)
			cmd.SetArgs([]string{"--app", "ghostty", "--fix", "--format", "yaml"})
			_ = cmd.Execute()
			os.Stdout = realStdout
			printed, err := os.ReadFile(captured.Name())
			Expect(err).NotTo(HaveOccurred())
			Expect(string(printed)).To(ContainSubstring("Recorded install channel cannot be resolved"))
			var decoded []status.AppStatus
			Expect(yaml.Unmarshal(printed, &decoded)).To(Succeed())
			Expect(decoded).To(HaveLen(1))
			Expect(decoded[0].Status).To(Equal("unknown"))
			Expect(decoded[0].InstallMethod).To(BeEmpty())
			Expect(decoded[0].Issues).To(ContainElement(ContainSubstring("Recorded install channel cannot be resolved")))
		})

		It("checks the catalog's definition when a saved one disagrees with the recorded channel (Q2/T2)", func() {
			// The saved definition selected apt, but the receipt records snap,
			// whose catalog package differs from the saved snap alternative.
			saved := settings.ApplicationOverrides[1]
			saved.Install = append([]types.InstallOption(nil), saved.Install...)
			saved.Install[1].Config = map[string]any{
				"packages": []string{"ghostty-legacy"},
				"options":  map[string]any{"flags": []string{"--classic"}, "uninstall_command": "ghostty"},
			}
			data, err := json.Marshal(saved)
			Expect(err).NotTo(HaveOccurred())
			Expect(repo.AddApp("Ghostty")).To(Succeed())
			Expect(repo.Set("installed-app-definition:ghostty", string(data))).To(Succeed())
			Expect(repo.Set(inventory.ReceiptKey("Ghostty"), `{"manager":"snap","channel":"snap","packages":["ghostty"]}`)).To(Succeed())

			var checked types.AppConfig
			results, err := agentapi.Status(context.Background(), settings, repo, agentapi.StatusRequest{Names: []string{"Ghostty"}}, func(_ context.Context, app types.AppConfig) (bool, error) {
				checked = app
				return true, nil
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(results).To(HaveLen(1))
			Expect(checked.InstallMethod).To(Equal("snap"))
			Expect(checked.Packages).To(Equal([]string{"ghostty"}))
			Expect(checked.Options).To(Equal([]string{"--classic"}))
		})
	})

	Describe("recorded channel precedence for update, upgrade, and uninstall", func() {
		It("uses the recorded channel (explicit and legacy receipts) for update and upgrade despite config preferences", func() {
			viper.Set("stack", map[string]any{"default": []any{"snap"}})

			recorder := &maintenanceRecorder{}
			oldExec := maintenanceExecutor
			DeferCleanup(func() { maintenanceExecutor = oldExec })
			maintenanceExecutor = func(context.Context, pluginBootstrapProvider) (packageMaintenanceExecutor, error) {
				return recorder, nil
			}

			// Explicit receipt channel: apt (while config prefers snap).
			aptGhostty, err := settings.ApplicationOverrides[1].WithChannel("apt")
			Expect(err).NotTo(HaveOccurred())
			Expect(inventory.Record(context.Background(), repo, aptGhostty, inventory.RecordOptions{
				Query: func(context.Context, string, string) (bool, string, error) {
					return true, "1.0.0", nil
				},
			})).To(Succeed())

			cmd := newPackageMaintenanceCmdWithRepo("upgrade", repo, settings, nil)
			cmd.SetOut(&out)
			cmd.SetErr(&errOut)
			cmd.SetArgs([]string{"Ghostty"})
			Expect(cmd.Execute()).To(Succeed())
			Expect(recorder.calls).To(Equal([]string{"package-manager-apt upgrade ghostty"}))

			// Legacy receipt with only Manager="apt" and no Channel field still selects apt over snap preference.
			recorder.calls = nil
			Expect(repo.Set(inventory.ReceiptKey("Ghostty"), `{"manager":"apt","packages":["ghostty"]}`)).To(Succeed())
			cmdUpdate := newPackageMaintenanceCmdWithRepo("update", repo, settings, nil)
			cmdUpdate.SetOut(&out)
			cmdUpdate.SetErr(&errOut)
			cmdUpdate.SetArgs([]string{"Ghostty"})
			Expect(cmdUpdate.Execute()).To(Succeed())
			Expect(recorder.calls).To(Equal([]string{"package-manager-apt update"}))
		})

		It("fails maintenance for a legacy receipt whose manager the catalog no longer offers (N3)", func() {
			recorder := &maintenanceRecorder{}
			oldExec := maintenanceExecutor
			DeferCleanup(func() { maintenanceExecutor = oldExec })
			maintenanceExecutor = func(context.Context, pluginBootstrapProvider) (packageMaintenanceExecutor, error) {
				return recorder, nil
			}
			Expect(repo.Set(inventory.ReceiptKey("Ghostty"), `{"manager":"flatpak","packages":["com.mitchellh.ghostty"]}`)).To(Succeed())

			cmd := newPackageMaintenanceCmdWithRepo("upgrade", repo, settings, nil)
			cmd.SetOut(&out)
			cmd.SetErr(&errOut)
			cmd.SetArgs([]string{"Ghostty", "--dry-run"})
			err := cmd.Execute()
			Expect(err).To(MatchError(ContainSubstring(`Ghostty is installed through channel "flatpak", which the catalog no longer offers`)))
			Expect(out.String()).NotTo(ContainSubstring("package-manager-apt"))
			Expect(recorder.calls).To(BeEmpty())
		})

		It("upgrades an installed app through its receipt even when DEVEX_CHANNEL names a channel it lacks (M3)", func() {
			recorder := &maintenanceRecorder{}
			oldExec := maintenanceExecutor
			DeferCleanup(func() { maintenanceExecutor = oldExec })
			maintenanceExecutor = func(context.Context, pluginBootstrapProvider) (packageMaintenanceExecutor, error) {
				return recorder, nil
			}
			viper.Set("channel", "flatpak")
			Expect(repo.Set(inventory.ReceiptKey("Ghostty"), `{"manager":"apt","channel":"apt","packages":["ghostty"]}`)).To(Succeed())

			cmd := newPackageMaintenanceCmdWithRepo("upgrade", repo, settings, nil)
			cmd.SetOut(&out)
			cmd.SetErr(&errOut)
			cmd.SetArgs([]string{"Ghostty"})
			Expect(cmd.Execute()).To(Succeed())
			Expect(recorder.calls).To(Equal([]string{"package-manager-apt upgrade ghostty"}))
		})

		It("maintains a retired recorded channel through its saved definition (N3)", func() {
			recorder := &maintenanceRecorder{}
			oldExec := maintenanceExecutor
			DeferCleanup(func() { maintenanceExecutor = oldExec })
			maintenanceExecutor = func(context.Context, pluginBootstrapProvider) (packageMaintenanceExecutor, error) {
				return recorder, nil
			}
			retired := settings.ApplicationOverrides[1]
			retired.Install = []types.InstallOption{{
				ID:        "retired-snap",
				Provider:  "snap",
				Platforms: []string{"linux"},
				Official:  true,
				Config: map[string]any{
					"packages": []string{"ghostty"},
					"options":  map[string]any{"flags": []string{"--classic"}, "uninstall_command": "ghostty"},
				},
			}}
			data, err := json.Marshal(retired)
			Expect(err).NotTo(HaveOccurred())
			Expect(repo.Set("installed-app-definition:ghostty", string(data))).To(Succeed())
			Expect(repo.Set(inventory.ReceiptKey("Ghostty"), `{"manager":"snap","channel":"retired-snap","packages":["ghostty"]}`)).To(Succeed())

			cmd := newPackageMaintenanceCmdWithRepo("upgrade", repo, settings, nil)
			cmd.SetOut(&out)
			cmd.SetErr(&errOut)
			cmd.SetArgs([]string{"Ghostty"})
			Expect(cmd.Execute()).To(Succeed())
			Expect(recorder.calls).To(Equal([]string{"package-manager-snap upgrade ghostty"}))
		})

		It("uses the recorded channel for uninstall even when config prefers another channel", func() {
			viper.Set("stack", map[string]any{"default": []any{"snap"}})

			// Legacy receipt with Manager="apt" (no channel field) and tracked Ghostty.
			aptGhostty, err := settings.ApplicationOverrides[1].WithChannel("apt")
			Expect(err).NotTo(HaveOccurred())
			Expect(repo.SaveApp(aptGhostty.ToLegacyAppConfig())).To(Succeed())
			Expect(repo.Set(inventory.ReceiptKey("Ghostty"), `{"manager":"apt","packages":["ghostty"]}`)).To(Succeed())

			var usedMethods []string
			inst := &channelTestInstaller{}
			DeferCleanup(SetUninstallInstallerForTest(func(_ context.Context, method string) types.BaseInstaller {
				usedMethods = append(usedMethods, method)
				return inst
			}))

			cmd := NewUninstallCmd(repo, settings)
			cmd.SetOut(&out)
			cmd.SetErr(&errOut)
			cmd.SetArgs([]string{"--app", "Ghostty", "--force"})
			Expect(cmd.Execute()).To(Succeed())
			Expect(usedMethods).To(Equal([]string{"apt"}))
			Expect(inst.uninstalled).To(Equal([]string{"ghostty"}))
		})
	})

	Describe("channel switching on install", func() {
		It("describes a channel switch in dry-run without executing or mutating repo", func() {
			aptGhostty, err := settings.ApplicationOverrides[1].WithChannel("apt")
			Expect(err).NotTo(HaveOccurred())
			Expect(repo.SaveApp(aptGhostty.ToLegacyAppConfig())).To(Succeed())
			Expect(inventory.Record(context.Background(), repo, aptGhostty, inventory.RecordOptions{
				Query: func(context.Context, string, string) (bool, string, error) {
					return true, "1.0.0", nil
				},
			})).To(Succeed())

			DeferCleanup(SetUninstallInstallerForTest(func(context.Context, string) types.BaseInstaller {
				Fail("dry-run must never execute an uninstall installer")
				return nil
			}))

			snapGhostty, err := settings.ApplicationOverrides[1].WithChannel("snap")
			Expect(err).NotTo(HaveOccurred())

			Expect(previewInstallationWithSettings(context.Background(), []types.CrossPlatformApp{snapGhostty}, repo, config.CrossPlatformSettings{}, nil, &out, nil)).To(Succeed())
			Expect(out.String()).To(ContainSubstring(`Would switch Ghostty from channel apt to snap`))

			// Repo still has the old apt receipt intact.
			rec, ok := inventory.ReadReceipt(repo, "Ghostty")
			Expect(ok).To(BeTrue())
			Expect(rec.Channel).To(Equal("apt"))
		})

		It("uninstalls the recorded channel first when switching channels", func() {
			aptGhostty, err := settings.ApplicationOverrides[1].WithChannel("apt")
			Expect(err).NotTo(HaveOccurred())
			Expect(repo.SaveApp(aptGhostty.ToLegacyAppConfig())).To(Succeed())
			Expect(inventory.Record(context.Background(), repo, aptGhostty, inventory.RecordOptions{
				Query: func(context.Context, string, string) (bool, string, error) {
					return true, "1.0.0", nil
				},
			})).To(Succeed())

			var usedMethods []string
			inst := &channelTestInstaller{}
			DeferCleanup(SetUninstallInstallerForTest(func(_ context.Context, method string) types.BaseInstaller {
				usedMethods = append(usedMethods, method)
				return inst
			}))

			snapGhostty, err := settings.ApplicationOverrides[1].WithChannel("snap")
			Expect(err).NotTo(HaveOccurred())

			installers.EnableTestMode()
			DeferCleanup(installers.DisableTestMode)
			Expect((&channelSwitchRun{settings: settings}).prepareChannelSwitches(context.Background(), &out, []types.CrossPlatformApp{snapGhostty}, repo)).To(Succeed())
			Expect(out.String()).To(ContainSubstring("Switching Ghostty from channel apt to snap: uninstalling apt channel first"))
			Expect(usedMethods).To(ContainElement("apt"))
			Expect(inst.uninstalled).To(Equal([]string{"ghostty"}))

			// Old tracking records were cleared so the new channel can install cleanly.
			_, err = repo.GetApp("Ghostty")
			Expect(err).To(HaveOccurred())
			_, ok := inventory.ReadReceipt(repo, "Ghostty")
			Expect(ok).To(BeFalse())
		})

		It("keeps the recorded channel when it cannot uninstall", func() {
			curlScript, err := settings.ApplicationOverrides[2].WithChannel("curlpipe")
			Expect(err).NotTo(HaveOccurred())
			Expect(repo.SaveApp(curlScript.ToLegacyAppConfig())).To(Succeed())
			Expect(inventory.Record(context.Background(), repo, curlScript, inventory.RecordOptions{
				Query: func(context.Context, string, string) (bool, string, error) {
					return true, "1.0.0", nil
				},
			})).To(Succeed())

			miseScript, err := settings.ApplicationOverrides[2].WithChannel("mise")
			Expect(err).NotTo(HaveOccurred())

			err = (&channelSwitchRun{settings: settings}).prepareChannelSwitches(context.Background(), &out, []types.CrossPlatformApp{miseScript}, repo)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring(`kept ScriptOnly on channel curlpipe`))
			Expect(err.Error()).To(ContainSubstring("uninstall_command"))

			// Repo was not mutated.
			rec, ok := inventory.ReadReceipt(repo, "ScriptOnly")
			Expect(ok).To(BeTrue())
			Expect(rec.Channel).To(Equal("curlpipe"))
		})

		It("keeps the recorded non-default channel on install when no explicit preference is set (S1)", func() {
			snapGhostty, err := settings.ApplicationOverrides[1].WithChannel("snap")
			Expect(err).NotTo(HaveOccurred())
			Expect(repo.AddApp(snapGhostty.Name)).To(Succeed())
			Expect(inventory.Record(context.Background(), repo, snapGhostty, inventory.RecordOptions{
				Query: func(context.Context, string, string) (bool, string, error) {
					return true, "1.0.0", nil
				},
			})).To(Succeed())

			// Text dry-run with no explicit preference must keep snap and not switch to apt.
			Expect(runRoot("install", "Ghostty", "--dry-run", "--offline")).To(Succeed())
			Expect(out.String()).NotTo(ContainSubstring("Would switch"))
			Expect(out.String()).To(ContainSubstring("Would install Ghostty via channel snap"))

			// JSON dry-run with no explicit preference must keep snap as well.
			Expect(runRoot("install", "Ghostty", "--dry-run", "--format", "json", "--offline")).To(Succeed())
			var env channelInstallPlanEnvelope
			Expect(json.Unmarshal(out.Bytes(), &env)).To(Succeed())
			Expect(env.Error).To(BeNil())
			Expect(env.Apps).To(HaveLen(1))
			Expect(env.Apps[0].Channel).To(Equal("snap"))

			// Explicit --channel apt does describe the switch on plain dry-run.
			Expect(runRoot("install", "Ghostty", "--channel", "apt", "--dry-run", "--offline")).To(Succeed())
			Expect(out.String()).To(ContainSubstring("Would switch Ghostty from channel snap to apt"))
		})

		It("refuses uninstall without clearing receipt when recorded channel is no longer in catalog and saved definition does not match (S5)", func() {
			// Save a mismatched apt definition alongside a receipt naming a removed channel.
			aptGhostty, err := settings.ApplicationOverrides[1].WithChannel("apt")
			Expect(err).NotTo(HaveOccurred())
			Expect(repo.AddApp("Ghostty")).To(Succeed())
			defData, err := json.Marshal(aptGhostty)
			Expect(err).NotTo(HaveOccurred())
			Expect(repo.Set("installed-app-definition:ghostty", string(defData))).To(Succeed())
			Expect(repo.Set(inventory.ReceiptKey("Ghostty"), `{"manager":"legacy-mgr","channel":"legacy-ppa","packages":["ghostty"]}`)).To(Succeed())

			inst := &channelTestInstaller{}
			DeferCleanup(SetUninstallInstallerForTest(func(context.Context, string) types.BaseInstaller {
				return inst
			}))

			cmd := NewUninstallCmd(repo, settings)
			cmd.SetOut(&out)
			cmd.SetErr(&errOut)
			cmd.SetArgs([]string{"--app", "Ghostty", "--force"})
			err = cmd.Execute()
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("legacy-ppa"))
			Expect(inst.uninstalled).To(BeEmpty())

			// Receipt must still be present.
			rec, ok := inventory.ReadReceipt(repo, "Ghostty")
			Expect(ok).To(BeTrue())
			Expect(rec.Channel).To(Equal("legacy-ppa"))

			// channel_switch must also reject the mismatched saved definition rather than uninstalling apt.
			snapGhostty, err := settings.ApplicationOverrides[1].WithChannel("snap")
			Expect(err).NotTo(HaveOccurred())
			err = (&channelSwitchRun{settings: settings}).prepareChannelSwitches(context.Background(), &out, []types.CrossPlatformApp{snapGhostty}, repo)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("legacy-ppa"))
			Expect(inst.uninstalled).To(BeEmpty())
		})

		It("shows selected channel and offered channels in text dry-run even when not switching (S10)", func() {
			Expect(runRoot("install", "Kimi Code", "--channel", "mise", "--dry-run", "--offline")).To(Succeed())
			Expect(out.String()).To(ContainSubstring("Would install Kimi Code via channel mise (channels: curlpipe (official, default), mise (official))"))

			Expect(runRoot("install", "Kimi Code", "--dry-run", "--offline")).To(Succeed())
			Expect(out.String()).To(ContainSubstring("Would install Kimi Code via channel curlpipe (channels: curlpipe (official, default), mise (official))"))
		})

		It("refuses channel switches on JSON dry-run, --expect-plan, and executeSnapshotObserved (S3)", func() {
			// Prepare a valid plan digest for Ghostty via snap before Ghostty is installed.
			Expect(runRoot("install", "Ghostty", "--channel", "snap", "--dry-run", "--format", "json", "--offline")).To(Succeed())
			var planned struct {
				Digest string          `json:"digest"`
				Error  *agentapi.Error `json:"error"`
			}
			Expect(json.Unmarshal(out.Bytes(), &planned)).To(Succeed())
			Expect(planned.Error).To(BeNil())
			Expect(planned.Digest).NotTo(BeEmpty())

			// Now record Ghostty as installed through apt.
			aptGhostty, err := settings.ApplicationOverrides[1].WithChannel("apt")
			Expect(err).NotTo(HaveOccurred())
			Expect(repo.AddApp(aptGhostty.Name)).To(Succeed())
			Expect(inventory.Record(context.Background(), repo, aptGhostty, inventory.RecordOptions{
				Query: func(context.Context, string, string) (bool, string, error) {
					return true, "1.0.0", nil
				},
			})).To(Succeed())

			expectedMsg := `Ghostty is installed through channel "apt"; run 'devex uninstall --app "Ghostty"' first, then install it with --channel snap`

			// JSON dry-run refuses the switch.
			err = runRoot("install", "Ghostty", "--channel", "snap", "--dry-run", "--format", "json", "--offline")
			Expect(err).To(HaveOccurred())
			var switchErrEnv channelInstallPlanEnvelope
			Expect(json.Unmarshal(out.Bytes(), &switchErrEnv)).To(Succeed())
			Expect(switchErrEnv.Error).NotTo(BeNil())
			Expect(switchErrEnv.Error.Message).To(ContainSubstring(expectedMsg))

			// Confirmed plan (--expect-plan) refuses the switch before any removal or install.
			DeferCleanup(SetUninstallInstallerForTest(func(context.Context, string) types.BaseInstaller {
				Fail("confirmed plan must never uninstall an existing channel")
				return nil
			}))
			err = runRoot("install", "Ghostty", "--channel", "snap", "--expect-plan", planned.Digest, "--offline")
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring(expectedMsg))

			// Re-check inside executeSnapshotObserved also refuses directly.
			snapGhostty, err := settings.ApplicationOverrides[1].WithChannel("snap")
			Expect(err).NotTo(HaveOccurred())
			err = executeSnapshotObserved(context.Background(), &out, &errOut, agentapi.ExecutionSnapshot{
				Roots:    []types.CrossPlatformApp{snapGhostty},
				Settings: settings,
			}, repo, nil, nil)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring(expectedMsg))

			// Receipt remains intact.
			rec, ok := inventory.ReadReceipt(repo, "Ghostty")
			Expect(ok).To(BeTrue())
			Expect(rec.Channel).To(Equal("apt"))
		})

		It("refuses channel switches on --rollback-on-failure before any removal (S6)", func() {
			aptGhostty, err := settings.ApplicationOverrides[1].WithChannel("apt")
			Expect(err).NotTo(HaveOccurred())
			Expect(repo.AddApp(aptGhostty.Name)).To(Succeed())
			Expect(inventory.Record(context.Background(), repo, aptGhostty, inventory.RecordOptions{
				Query: func(context.Context, string, string) (bool, string, error) {
					return true, "1.0.0", nil
				},
			})).To(Succeed())

			DeferCleanup(SetUninstallInstallerForTest(func(context.Context, string) types.BaseInstaller {
				Fail("--rollback-on-failure must never uninstall an existing channel")
				return nil
			}))

			expectedMsg := `Ghostty is installed through channel "apt"; run 'devex uninstall --app "Ghostty"' first, then install it with --channel snap`

			err = runRoot("install", "Ghostty", "--channel", "snap", "--rollback-on-failure", "--offline")
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring(expectedMsg))

			// Direct runRollbackBatch call also refuses before any removal or install.
			snapGhostty, err := settings.ApplicationOverrides[1].WithChannel("snap")
			Expect(err).NotTo(HaveOccurred())
			err = runRollbackBatch(context.Background(), &errOut, []types.CrossPlatformApp{snapGhostty}, repo, settings, nil)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring(expectedMsg))

			rec, ok := inventory.ReadReceipt(repo, "Ghostty")
			Expect(ok).To(BeTrue())
			Expect(rec.Channel).To(Equal("apt"))
		})
	})
})
