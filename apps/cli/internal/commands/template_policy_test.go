package commands

import (
	"context"
	"os"
	"path/filepath"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/security/policytest"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/templates"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

var _ = Describe("Template dry-run organization policy", func() {
	var (
		home         string
		teamDir      string
		templatePath string
		settings     config.CrossPlatformSettings
	)

	writePolicy := func(contents string) {
		GinkgoHelper()
		Expect(os.MkdirAll(teamDir, 0o750)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(teamDir, "policy.yaml"), []byte(contents), 0o600)).To(Succeed())
	}

	BeforeEach(func() {
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		viper.Reset()
		DeferCleanup(viper.Reset)

		home = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		teamDir = filepath.Join(home, "team")
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", teamDir)
		GinkgoT().Setenv("DEVEX_STATE_DB", filepath.Join(home, "state.db"))
		previous := security.SystemOrgPolicyPath
		security.SystemOrgPolicyPath = filepath.Join(home, "system-policy.yaml")
		DeferCleanup(func() { security.SystemOrgPolicyPath = previous })

		templatePath = filepath.Join(home, "policy-template.yaml")
		Expect(os.WriteFile(templatePath, []byte(`schema_version: devex.template/v1
id: policy-template
name: Policy Template
version: 1.0.0
lifecycle:
  install:
    - id: install-blocked
      app:
        ref: blocked-app
  maintain:
    - id: maintain-blocked
      app:
        ref: blocked-app
  remove:
    - id: remove-blocked
      app:
        ref: blocked-app
        command: uninstall
`), 0o600)).To(Succeed())

		settings = config.CrossPlatformSettings{
			HomeDir: home,
			ApplicationOverrides: []types.CrossPlatformApp{{
				Name: "blocked-app",
				Install: []types.InstallOption{{
					Provider:  "apt",
					Platforms: []string{"linux"},
					Config:    map[string]any{"packages": []string{"blocked-app"}},
				}},
			}},
		}
	})

	seedInstallRun := func() {
		GinkgoHelper()
		dbPath, err := state.ConfiguredDBPath()
		Expect(err).NotTo(HaveOccurred())
		store, err := state.OpenBoltStore(dbPath, 0o600)
		Expect(err).NotTo(HaveOccurred())
		now := time.Now()
		Expect(store.CreateRun(context.Background(), state.TemplateRun{
			ID:              "install-run-1",
			TemplateID:      "policy-template",
			TemplateVersion: "1.0.0",
			Action:          templates.LifecycleInstall,
			Status:          state.RunStatusSucceeded,
			StartedAt:       now,
		})).To(Succeed())
		Expect(store.UpsertResource(context.Background(), state.ManagedResource{
			ID:           "res-1",
			RunID:        "install-run-1",
			TemplateID:   "policy-template",
			StepID:       "install-blocked",
			Type:         "package",
			Name:         "blocked-app",
			ExternalID:   "blocked-app",
			Plugin:       "package-manager-apt",
			DesiredState: state.ResourceStatePresent,
			CurrentState: state.ResourceStatePresent,
			Metadata: map[string]any{
				"removal": map[string]any{
					"plugin":  "package-manager-apt",
					"command": "remove",
					"args":    []string{"blocked-app"},
				},
			},
			CreatedAt: now,
			UpdatedAt: now,
		})).To(Succeed())
		Expect(store.Close()).To(Succeed())
	}

	It("fails template install dry run and prints no plan when policy denies an app", func() {
		writePolicy("version: '1'\napplications:\n  deny: [blocked-app]\n")

		var runErr error
		out := sdktest.CaptureStdout(GinkgoT(), func() {
			runErr = executeTemplateInstall(context.Background(), templatePath, templateInstallOptions{
				DryRun:         true,
				NonInteractive: true,
			}, settings, nil)
		})

		Expect(runErr).To(MatchError(And(
			ContainSubstring("organization policy denied installation:"),
			ContainSubstring("applications.deny"),
			ContainSubstring(`"blocked-app"`),
		)))
		Expect(out).To(BeEmpty())
	})

	It("denies maintain dry runs and allows remove dry runs under a denying policy", func() {
		writePolicy("version: '1'\napplications:\n  deny: [blocked-app]\n")
		seedInstallRun()

		var maintainErr error
		maintainOut := sdktest.CaptureStdout(GinkgoT(), func() {
			maintainErr = executeTemplateLifecycle(context.Background(), templatePath, templates.LifecycleMaintain, templateLifecycleOptions{
				DryRun:         true,
				NonInteractive: true,
				Format:         "table",
			}, settings, nil)
		})
		Expect(maintainErr).To(MatchError(And(
			ContainSubstring("organization policy denied installation:"),
			ContainSubstring(`"blocked-app"`),
		)))
		Expect(maintainOut).To(BeEmpty())

		var removeErr error
		removeOut := sdktest.CaptureStdout(GinkgoT(), func() {
			removeErr = executeTemplateLifecycle(context.Background(), templatePath, templates.LifecycleRemove, templateLifecycleOptions{
				DryRun:         true,
				NonInteractive: true,
				Format:         "table",
			}, settings, nil)
		})
		Expect(removeErr).NotTo(HaveOccurred())
		Expect(removeOut).To(ContainSubstring("remove-blocked"))
	})

	It("fails template plan for install and maintain in table, json and yaml and allows remove under a denying policy", func() {
		writePolicy("version: '1'\napplications:\n  deny: [blocked-app]\n")

		for _, action := range []string{"install", "maintain"} {
			for _, format := range []string{"table", "json", "yaml"} {
				var runErr error
				out := sdktest.CaptureStdout(GinkgoT(), func() {
					cmd := newTemplatePlanCmd(nil, settings, nil)
					cmd.SilenceUsage = true
					cmd.SilenceErrors = true
					cmd.SetArgs([]string{
						templatePath,
						"--action", action,
						"--format", format,
						"--non-interactive",
					})
					runErr = cmd.Execute()
				})

				Expect(runErr).To(MatchError(And(
					ContainSubstring("organization policy denied installation:"),
					ContainSubstring(`"blocked-app"`),
				)), "action=%s format=%s", action, format)
				Expect(out).To(BeEmpty(), "action=%s format=%s", action, format)
			}
		}

		var removeErr error
		removeOut := sdktest.CaptureStdout(GinkgoT(), func() {
			cmd := newTemplatePlanCmd(nil, settings, nil)
			cmd.SilenceUsage = true
			cmd.SilenceErrors = true
			cmd.SetArgs([]string{
				templatePath,
				"--action", "remove",
				"--non-interactive",
			})
			removeErr = cmd.Execute()
		})
		Expect(removeErr).NotTo(HaveOccurred())
		Expect(removeOut).To(ContainSubstring("remove-blocked"))
	})

	It("fails install and maintain dry runs and template plan, printing no plan, when plugin settings contain a denied source", func() {
		policytest.Use(policytest.Schemas{"package-manager-apt": policytest.APTSources()})
		writePolicy("version: '1'\nsources:\n  deny: ['https://denied.example/']\n")
		seedInstallRun()

		settings.Plugins = map[string]map[string]any{
			"package-manager-apt": {
				"sources": []any{
					map[string]any{"name": "blocked", "uri": "https://denied.example/apt"},
				},
			},
		}

		var installErr error
		installOut := sdktest.CaptureStdout(GinkgoT(), func() {
			installErr = executeTemplateInstall(context.Background(), templatePath, templateInstallOptions{
				DryRun:         true,
				NonInteractive: true,
			}, settings, nil)
		})
		Expect(installErr).To(MatchError(And(
			ContainSubstring("organization policy denied installation:"),
			ContainSubstring("sources.deny"),
		)))
		Expect(installOut).To(BeEmpty())

		var maintainErr error
		maintainOut := sdktest.CaptureStdout(GinkgoT(), func() {
			maintainErr = executeTemplateLifecycle(context.Background(), templatePath, templates.LifecycleMaintain, templateLifecycleOptions{
				DryRun:         true,
				NonInteractive: true,
				Format:         "table",
			}, settings, nil)
		})
		Expect(maintainErr).To(MatchError(And(
			ContainSubstring("organization policy denied installation:"),
			ContainSubstring("sources.deny"),
		)))
		Expect(maintainOut).To(BeEmpty())

		var planErr error
		planOut := sdktest.CaptureStdout(GinkgoT(), func() {
			cmd := newTemplatePlanCmd(nil, settings, nil)
			cmd.SilenceUsage = true
			cmd.SilenceErrors = true
			cmd.SetArgs([]string{templatePath, "--action", "install", "--non-interactive"})
			planErr = cmd.Execute()
		})
		Expect(planErr).To(MatchError(ContainSubstring("sources.deny")))
		Expect(planOut).To(BeEmpty())
	})
})
