package templateexec_test

import (
	"context"
	"encoding/json"
	"os"
	"os/user"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/pluginschema"
	"github.com/jameswlane/devex/apps/cli/internal/templateexec"
	"github.com/jameswlane/devex/apps/cli/internal/templates"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var _ = Describe("Template app step install lifecycle parity (#697)", func() {
	var (
		home     string
		recorder *orderingHookRecorder
		plugin   *recordingPluginExecutor
	)

	BeforeEach(func() {
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		home = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		origResolver, origAdapter := sdk.NewPrivilegeResolver, sdk.DefaultPrivilegeAdapter
		DeferCleanup(func() {
			sdk.NewPrivilegeResolver, sdk.DefaultPrivilegeAdapter = origResolver, origAdapter
		})
		sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
			return sdk.PrivilegeResolver{
				CurrentUser: func() (*user.User, error) {
					return &user.User{Username: "alice", Uid: "1000", Gid: "1000", HomeDir: home}, nil
				},
				LookupUser: func(string) (*user.User, error) {
					return &user.User{Username: "alice", Uid: "1000", Gid: "1000", HomeDir: home}, nil
				},
				Getenv: func(string) string { return "" },
			}
		}
		recorder = &orderingHookRecorder{}
		sdk.DefaultPrivilegeAdapter = recorder
		plugin = &recordingPluginExecutor{}
	})

	Describe("install_scope propagation", func() {
		It("passes app install_scope on structured provider requests", func() {
			step := templates.PlannedStep{
				ID:   "claude-code",
				Type: templates.StepTypeApp,
				Request: templates.ExecutionRequest{
					Plugin:  "package-manager-curlpipe",
					Command: sdk.CommandInstall,
				},
				App: &types.AppConfig{
					BaseConfig:    types.BaseConfig{Name: "Claude Code"},
					InstallMethod: "curlpipe",
					InstallScope:  "user",
					ProviderConfig: map[string]any{
						"url":              "https://claude.ai/install.sh",
						"installed_binary": "claude",
					},
				},
			}

			_, err := (templateexec.PluginStepExecutor{PluginExecutor: plugin}).ExecuteStep(context.Background(), step)
			Expect(err).NotTo(HaveOccurred())
			Expect(plugin.calls).To(HaveLen(1))
			Expect(plugin.calls[0].req.Options.Scope).To(Equal("user"))
			Expect(plugin.calls[0].req.Items).To(HaveLen(1))
			var item map[string]any
			Expect(json.Unmarshal(plugin.calls[0].req.Items[0], &item)).To(Succeed())
			Expect(item["url"]).To(Equal("https://claude.ai/install.sh"))
		})

		It("passes app install_scope on package-form requests", func() {
			step := templates.PlannedStep{
				ID:   "user-pkg",
				Type: templates.StepTypeApp,
				Request: templates.ExecutionRequest{
					Plugin:  "package-manager-winget",
					Command: sdk.CommandInstall,
					Args:    []string{"Example.App"},
				},
				App: &types.AppConfig{
					BaseConfig:    types.BaseConfig{Name: "Example App"},
					InstallMethod: "winget",
					InstallScope:  "user",
					Packages:      []string{"Example.App"},
				},
			}

			_, err := (templateexec.PluginStepExecutor{PluginExecutor: plugin}).ExecuteStep(context.Background(), step)
			Expect(err).NotTo(HaveOccurred())
			Expect(plugin.calls).To(HaveLen(1))
			Expect(plugin.calls[0].req.Options.Scope).To(Equal("user"))
		})

		It("lets an explicit --scope flag in step args win over app install_scope", func() {
			step := templates.PlannedStep{
				ID:   "override-scope",
				Type: templates.StepTypeApp,
				Request: templates.ExecutionRequest{
					Plugin:  "package-manager-winget",
					Command: sdk.CommandInstall,
					Args:    []string{"--scope=system", "Example.App"},
				},
				App: &types.AppConfig{
					BaseConfig:    types.BaseConfig{Name: "Example App"},
					InstallMethod: "winget",
					InstallScope:  "user",
					Packages:      []string{"Example.App"},
				},
			}

			_, err := (templateexec.PluginStepExecutor{PluginExecutor: plugin}).ExecuteStep(context.Background(), step)
			Expect(err).NotTo(HaveOccurred())
			Expect(plugin.calls).To(HaveLen(1))
			Expect(plugin.calls[0].req.Options.Scope).To(Equal("system"))
		})
	})

	Describe("hook-driven curlpipe apps", func() {
		It("runs pre and post hooks without calling the curlpipe plugin or validating an item", func() {
			schemaExec := &schemaAdvertisingPluginExecutor{
				installed: map[string]sdk.PluginMetadata{
					"package-manager-curlpipe": {
						PluginInfo: sdk.PluginInfo{
							Name:    "package-manager-curlpipe",
							Version: "1.0.0",
							Schemas: []string{"item"},
						},
						Path: "/fake/devex-plugin-package-manager-curlpipe",
					},
				},
				schemaJSON: json.RawMessage(`{"type":"object","properties":{"item":{"type":"object","required":["url"],"properties":{"id":{"type":"string"},"url":{"type":"string"},"installed_binary":{"type":"string"}}}}}`),
			}
			schemaExec.store = pluginschema.NewStore(GinkgoT().TempDir(), schemaExec)

			step := templates.PlannedStep{
				ID:   "ollama",
				Type: templates.StepTypeApp,
				Request: templates.ExecutionRequest{
					Plugin:  "package-manager-curlpipe",
					Command: sdk.CommandInstall,
				},
				App: &types.AppConfig{
					BaseConfig:    types.BaseConfig{Name: "Ollama"},
					InstallMethod: "curlpipe",
					ProviderConfig: map[string]any{
						"installed_binary": "/usr/local/bin/ollama",
					},
					PreInstall:  []types.InstallCommand{{Shell: "pre-ollama"}},
					PostInstall: []types.InstallCommand{{Scope: "system", Shell: "install-ollama-tarball"}},
				},
			}

			_, err := (templateexec.PluginStepExecutor{PluginExecutor: schemaExec}).ExecuteStep(context.Background(), step)
			Expect(err).NotTo(HaveOccurred())
			Expect(schemaExec.calls).To(BeEmpty(), "hook-driven curlpipe must never invoke package-manager-curlpipe install")
			Expect(recorder.events).To(Equal([]string{"pre-ollama", "install-ollama-tarball"}))
		})
	})

	Describe("config_files stage", func() {
		It("applies config_files after install and before post_install hooks", func() {
			src := filepath.Join(home, "app.conf.src")
			dst := filepath.Join(home, ".config", "demo", "app.conf")
			Expect(os.WriteFile(src, []byte("theme=dark\n"), 0o600)).To(Succeed())

			var existsDuringPost bool
			var contentDuringPost string
			recorder.onRun = func(script string) {
				if script == "post-hook" {
					data, err := os.ReadFile(dst)
					if err == nil {
						existsDuringPost = true
						contentDuringPost = string(data)
					}
				}
			}

			step := templates.PlannedStep{
				ID:   "demo",
				Type: templates.StepTypeApp,
				Request: templates.ExecutionRequest{
					Plugin:  "package-manager-apt",
					Command: sdk.CommandInstall,
					Args:    []string{"demo"},
				},
				App: &types.AppConfig{
					BaseConfig:    types.BaseConfig{Name: "demo"},
					InstallMethod: "apt",
					Packages:      []string{"demo"},
					PreInstall:    []types.InstallCommand{{Shell: "pre-hook"}},
					ConfigFiles: []types.ConfigFile{{
						Source:      src,
						Destination: dst,
					}},
					PostInstall: []types.InstallCommand{{Shell: "post-hook"}},
				},
			}

			_, err := (templateexec.PluginStepExecutor{PluginExecutor: recorder}).ExecuteStep(context.Background(), step)
			Expect(err).NotTo(HaveOccurred())
			Expect(recorder.events).To(Equal([]string{"pre-hook", "install", "post-hook"}))
			Expect(existsDuringPost).To(BeTrue(), "config_files must be written before post_install runs")
			Expect(contentDuringPost).To(Equal("theme=dark\n"))
		})
	})

	Describe("system requirements", func() {
		It("stops before pre_install hooks or plugin dispatch when requirements are unmet", func() {
			GinkgoT().Setenv("DEVEX_MISSING_TEMPLATE_REQ_TEST", "")

			step := templates.PlannedStep{
				ID:   "req-app",
				Type: templates.StepTypeApp,
				Request: templates.ExecutionRequest{
					Plugin:  "package-manager-apt",
					Command: sdk.CommandInstall,
					Args:    []string{"req-app"},
				},
				App: &types.AppConfig{
					BaseConfig:    types.BaseConfig{Name: "req-app"},
					InstallMethod: "apt",
					Packages:      []string{"req-app"},
					SystemRequirements: types.SystemRequirements{
						RequiredEnvVars: []string{"DEVEX_MISSING_TEMPLATE_REQ_TEST"},
					},
					PreInstall:  []types.InstallCommand{{Shell: "should-not-run-pre"}},
					PostInstall: []types.InstallCommand{{Shell: "should-not-run-post"}},
				},
			}

			_, err := (templateexec.PluginStepExecutor{PluginExecutor: recorder}).ExecuteStep(context.Background(), step)
			Expect(err).To(MatchError(And(
				ContainSubstring("system requirements failed"),
				ContainSubstring("DEVEX_MISSING_TEMPLATE_REQ_TEST"),
			)))
			Expect(recorder.events).To(BeEmpty())
		})
	})

	Describe("script provider apps", func() {
		It("runs the script command in the CLI shell between pre_install and post_install hooks", func() {
			step := templates.PlannedStep{
				ID:   "custom-script",
				Type: templates.StepTypeApp,
				Request: templates.ExecutionRequest{
					Command: sdk.CommandInstall,
				},
				App: &types.AppConfig{
					BaseConfig:     types.BaseConfig{Name: "custom-script"},
					InstallMethod:  "script",
					InstallCommand: "echo installed-via-script",
					PreInstall:     []types.InstallCommand{{Shell: "pre-script"}},
					PostInstall:    []types.InstallCommand{{Shell: "post-script"}},
				},
			}

			_, err := (templateexec.PluginStepExecutor{PluginExecutor: nil}).ExecuteStep(context.Background(), step)
			Expect(err).NotTo(HaveOccurred())
			Expect(recorder.events).To(Equal([]string{"pre-script", "echo installed-via-script", "post-script"}))
		})

		It("runs packages-form script apps as space-joined command tokens", func() {
			step := templates.PlannedStep{
				ID:   "pkg-script",
				Type: templates.StepTypeApp,
				Request: templates.ExecutionRequest{
					Command: sdk.CommandInstall,
				},
				App: &types.AppConfig{
					BaseConfig:    types.BaseConfig{Name: "pkg-script"},
					InstallMethod: "script",
					Packages:      []string{"echo", "hello-from-packages"},
				},
			}

			_, err := (templateexec.PluginStepExecutor{PluginExecutor: plugin}).ExecuteStep(context.Background(), step)
			Expect(err).NotTo(HaveOccurred())
			Expect(plugin.calls).To(BeEmpty())
			Expect(recorder.events).To(Equal([]string{"echo hello-from-packages"}))
		})

		It("uses manual compensation and never prepares a plugin for a script app step", func() {
			step := templates.PlannedStep{
				ID:   "script-step",
				Type: templates.StepTypeApp,
				Request: templates.ExecutionRequest{
					Command: sdk.CommandInstall,
				},
				App: &types.AppConfig{
					BaseConfig:     types.BaseConfig{Name: "script-step"},
					InstallMethod:  "script",
					InstallCommand: "echo hi",
				},
			}
			comp, err := (templateexec.PluginStepExecutor{PluginExecutor: plugin}).PrepareCompensation(context.Background(), step)
			Expect(err).NotTo(HaveOccurred())
			Expect(comp.Kind).To(Equal("manual"))

			prepExec := &preparingPluginExecutor{}
			writeTestOrgPolicy("version: '1'\nsources:\n  deny: ['https://denied.example/']\n")
			plan := templates.ExecutionPlan{
				ID:         "script-plan",
				TemplateID: "script-template",
				Action:     templates.LifecycleInstall,
				Steps:      []templates.PlannedStep{step},
			}
			Expect(templateexec.CheckOrgPolicy(context.Background(), plan, prepExec, templateexec.ExecuteOptions{})).To(Succeed())
			Expect(prepExec.prepared).To(BeEmpty())
		})
	})

	It("runs only the hooks of an app that installs no package (#847)", func() {
		step := templates.PlannedStep{
			ID: "ssh", Type: templates.StepTypeApp, Request: templates.ExecutionRequest{Command: sdk.CommandInstall},
			App: &types.AppConfig{
				BaseConfig:    types.BaseConfig{Name: "ssh-config"},
				InstallMethod: types.InstallMethodConfig,
				PreInstall:    []types.InstallCommand{{Shell: "pre"}},
				PostInstall:   []types.InstallCommand{{Shell: "post"}},
			},
		}
		_, err := (templateexec.PluginStepExecutor{PluginExecutor: plugin}).ExecuteStep(context.Background(), step)
		Expect(err).NotTo(HaveOccurred())
		Expect(plugin.calls).To(BeEmpty())
		Expect(recorder.events).To(Equal([]string{"pre", "post"}))

		step.Request.Command = sdk.CommandUninstall
		_, err = (templateexec.PluginStepExecutor{PluginExecutor: plugin}).ExecuteStep(context.Background(), step)
		Expect(err).To(MatchError(ContainSubstring("does not support command")))
	})

	Describe("ordering with org policy and step options", func() {
		It("denies a forbidden app via org policy before pre_install hooks run", func() {
			writeTestOrgPolicy("version: '1'\napplications:\n  deny: [blocked-app]\n")
			step := templates.PlannedStep{
				ID:   "blocked",
				Type: templates.StepTypeApp,
				Request: templates.ExecutionRequest{
					Plugin:  "package-manager-apt",
					Command: sdk.CommandInstall,
					Args:    []string{"blocked-app"},
				},
				App: &types.AppConfig{
					BaseConfig:    types.BaseConfig{Name: "blocked-app"},
					InstallMethod: "apt",
					Packages:      []string{"blocked-app"},
					PreInstall:    []types.InstallCommand{{Shell: "should-not-run"}},
				},
			}
			_, err := (templateexec.PluginStepExecutor{PluginExecutor: recorder}).ExecuteStep(context.Background(), step)
			Expect(err).To(MatchError(ContainSubstring("applications.deny")))
			Expect(recorder.events).To(BeEmpty())
		})

		It("preserves step env, working_dir, and min_version when applying app install_scope", func() {
			workDir := GinkgoT().TempDir()
			step := templates.PlannedStep{
				ID:   "scoped-with-opts",
				Type: templates.StepTypeApp,
				Request: templates.ExecutionRequest{
					Plugin:           "package-manager-curlpipe",
					Command:          sdk.CommandInstall,
					Env:              map[string]string{"FOO": "bar"},
					WorkingDir:       workDir,
					MinPluginVersion: "0.2.0",
				},
				App: &types.AppConfig{
					BaseConfig:    types.BaseConfig{Name: "Scoped Tool"},
					InstallMethod: "curlpipe",
					InstallScope:  "user",
					ProviderConfig: map[string]any{
						"url": "https://example.test/install.sh",
					},
				},
			}

			_, err := (templateexec.PluginStepExecutor{PluginExecutor: plugin}).ExecuteStep(context.Background(), step)
			Expect(err).NotTo(HaveOccurred())
			Expect(plugin.calls).To(HaveLen(1))
			Expect(plugin.calls[0].req.Options.Scope).To(Equal("user"))
			Expect(plugin.calls[0].opts.Env).To(Equal(map[string]string{"FOO": "bar"}))
			Expect(plugin.calls[0].opts.WorkingDir).To(Equal(workDir))
			Expect(plugin.calls[0].opts.MinVersion).To(Equal("0.2.0"))
		})
	})
})
