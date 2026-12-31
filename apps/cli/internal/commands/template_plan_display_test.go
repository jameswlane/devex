package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/cobra"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/templates"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
)

var _ = Describe("Template provider discovery", func() {
	It("checks installed item metadata before the plugin runtime starts", func() {
		if runtime.GOOS == "windows" {
			Skip("fake plugin uses a POSIX shell")
		}
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv("DEVEX_DATA_DIR", filepath.Join(home, "data"))
		dir := devexpaths.ForHome(home).Plugins()
		Expect(os.MkdirAll(dir, 0o700)).To(Succeed())
		script := `#!/bin/sh
[ "$1" = --plugin-info ] || exit 1
echo '{"name":"package-manager-brew","schemas":["item"]}'
`
		Expect(os.WriteFile(filepath.Join(dir, "devex-plugin-package-manager-brew"), []byte(script), 0o700)).To(Succeed())
		path := filepath.Join(home, "template.yaml")
		Expect(os.WriteFile(path, []byte(`schema_version: devex.template/v1
id: override
name: Override
version: 1.0.0
lifecycle:
  install:
    - id: install-tool
      app:
        ref: tool
        args: [other]
`), 0o600)).To(Succeed())
		settings := config.CrossPlatformSettings{HomeDir: home, ApplicationOverrides: []types.CrossPlatformApp{
			{Name: "tool", Install: []types.InstallOption{{Provider: "brew", Config: map[string]any{"packages": []string{"tool"}}}}},
		}}
		err := executeTemplateInstall(context.Background(), path, templateInstallOptions{DryRun: true}, settings, nil)
		Expect(err).To(MatchError(ContainSubstring("step install-tool: args cannot override the packages of catalog app tool")))
	})
})

var _ = Describe("Template plan and dry-run skipped step reporting", func() {
	captureStdoutGinkgo := func(fn func() error) (string, error) {
		GinkgoHelper()
		orig := os.Stdout
		r, w, err := os.Pipe()
		Expect(err).NotTo(HaveOccurred())
		os.Stdout = w
		defer func() {
			os.Stdout = orig
		}()

		runErr := fn()
		Expect(w.Close()).To(Succeed())
		var buf bytes.Buffer
		_, copyErr := io.Copy(&buf, r)
		Expect(copyErr).NotTo(HaveOccurred())
		Expect(r.Close()).To(Succeed())
		return buf.String(), runErr
	}

	It("hides a secret plugin setting that is not a template answer (#889)", func() {
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		path := filepath.Join(home, "template.yaml")
		Expect(os.WriteFile(path, []byte(`schema_version: devex.template/v1
id: marked
name: Marked
version: 1.0.0
lifecycle:
  install:
    - id: use-token
      plugin:
        name: tool-git
        command: config
        args: [--token=M4rkedFlag, --name=visible]
`), 0o600)).To(Succeed())

		out, err := captureStdoutGinkgo(func() error {
			cmd := newTemplatePlanCmd(nil, config.CrossPlatformSettings{HomeDir: home}, nil)
			cmd.SetArgs([]string{path, "--format", "json"})
			return cmd.ExecuteContext(context.Background())
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(out).To(ContainSubstring("--token=[REDACTED]"))
		Expect(out).To(ContainSubstring("--name=visible"))
		Expect(out).NotTo(ContainSubstring("M4rkedFlag"))
	})

	It("prints omitted optional steps in table, json, and yaml plan output", func() {
		plan := &templates.ExecutionPlan{
			ID:              "databases-install-1",
			TemplateID:      "databases",
			TemplateVersion: "1.0.0",
			Action:          templates.LifecycleInstall,
			Steps: []templates.PlannedStep{{
				ID:    "docker-engine",
				Order: 10,
				Type:  templates.StepTypePlugin,
				Request: templates.ExecutionRequest{
					Plugin:  "package-manager-docker",
					Command: "ensure-installed",
					Args:    []string{"--add-user"},
				},
			}},
			SkippedSteps: []templates.SkippedStep{{
				ID:     "docker-catalog",
				Reason: "Docker has no install option for linux/opensuse-tumbleweed",
			}},
		}

		tableOut, err := captureStdoutGinkgo(func() error {
			return displayExecutionPlan(context.Background(), os.Stdout, plan, "table", nil)
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(tableOut).To(ContainSubstring("skipped docker-catalog: Docker has no install option for linux/opensuse-tumbleweed"))

		jsonOut, err := captureStdoutGinkgo(func() error {
			return displayExecutionPlan(context.Background(), os.Stdout, plan, "json", nil)
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(jsonOut).To(ContainSubstring(`"skipped_steps"`))
		Expect(jsonOut).To(ContainSubstring("Docker has no install option for linux/opensuse-tumbleweed"))

		yamlOut, err := captureStdoutGinkgo(func() error {
			return displayExecutionPlan(context.Background(), os.Stdout, plan, "yaml", nil)
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(yamlOut).To(ContainSubstring("skipped_steps:"))
		Expect(yamlOut).To(ContainSubstring("Docker has no install option for linux/opensuse-tumbleweed"))
	})

	It("prints omitted optional steps in template install dry-run output", func() {
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{
			OS:               "linux",
			Distribution:     "opensuse-tumbleweed",
			DistributionLike: []string{"opensuse", "suse"},
			Architecture:     "amd64",
		}))

		templatePath := filepath.Join(GinkgoT().TempDir(), "optional-skip.yaml")
		Expect(os.WriteFile(templatePath, []byte(`
schema_version: devex.template/v1
id: optional-skip
name: Optional Skip
version: 1.0.0
lifecycle:
  install:
    - id: docker-catalog
      order: 5
      app:
        ref: Docker
        optional: true
    - id: docker-engine
      order: 10
      depends_on:
        - docker-catalog
      plugin:
        name: package-manager-docker
        command: ensure-installed
        args:
          - --add-user
`), 0o600)).To(Succeed())

		settings := config.CrossPlatformSettings{
			ApplicationOverrides: []types.CrossPlatformApp{{
				Name:     "Docker",
				Category: "Development Tools",
				Install: []types.InstallOption{{
					Provider:  "apt",
					Platforms: []string{"ubuntu"},
					Config:    map[string]any{"packages": []string{"docker-ce"}},
				}},
			}},
		}

		out, err := captureStdoutGinkgo(func() error {
			return executeTemplateInstall(context.Background(), templatePath, templateInstallOptions{
				DryRun:         true,
				NonInteractive: true,
			}, settings, nil)
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(out).To(ContainSubstring("contains 1 step(s)"))
		Expect(out).To(ContainSubstring("docker-engine"))
		Expect(out).To(ContainSubstring("skipped docker-catalog: Docker has no install option for linux/opensuse-tumbleweed"))
	})

	It("shows what the hooks of installed apps do, without their secrets (#1409)", func() {
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv("SHELL", "/bin/bash")
		path := filepath.Join(home, "template.yaml")
		Expect(os.WriteFile(path, []byte(`schema_version: devex.template/v1
id: hooked
name: Hooked
version: 1.0.0
lifecycle:
  install:
    - id: install-tool
      app: {ref: tool}
`), 0o600)).To(Succeed())
		source := filepath.Join(home, "tool.conf")
		Expect(os.WriteFile(source, []byte("x"), 0o600)).To(Succeed())
		settings := config.CrossPlatformSettings{HomeDir: home, ApplicationOverrides: []types.CrossPlatformApp{{
			Name: "tool", Category: "Utilities",
			Install: []types.InstallOption{{
				Provider: "script", Config: map[string]any{"command": "true", "uninstall_command": "true"},
				Hooks: types.Hooks{
					PreInstall: []types.InstallCommand{{Shell: "TOOL_TOKEN=hunter2 setup-tool"}, {Shell: "tool login from-plugin-settings"}},
					PostInstall: []types.InstallCommand{{
						ShellInit: map[string]string{"bash": "export TOOL=1"},
						Path:      []string{filepath.Join(home, "tool", "bin")},
					}},
				},
				ConfigFiles: []types.ConfigFile{{Source: source, Destination: filepath.Join(home, "copied.conf")}},
			}},
		}}, Plugins: map[string]map[string]any{"tool-git": {"token": "from-plugin-settings"}}}

		out, err := captureStdoutGinkgo(func() error {
			return executeTemplateInstall(context.Background(), path, templateInstallOptions{DryRun: true, NonInteractive: true}, settings, nil)
		})
		Expect(err).NotTo(HaveOccurred())
		bashrc := filepath.Join(home, ".bashrc")
		Expect(out).To(MatchRegexp(`(?s)Hooks and configuration files of install-tool:\n.*Pre-install hook: TOOL_TOKEN=\[REDACTED\] setup-tool\n.*copied\.conf.*Post-install shell_init: `))
		Expect(out).To(ContainSubstring("Post-install shell_init: add export TOOL=1 to " + bashrc + "\n"))
		Expect(out).To(ContainSubstring("Post-install PATH: add " + filepath.Join(home, "tool", "bin") + " to " + bashrc + "\n"))
		Expect(out).To(ContainSubstring("Pre-install hook: tool login [REDACTED]\n"))
		Expect(out).NotTo(Or(ContainSubstring("hunter2"), ContainSubstring("from-plugin-settings")))
		Expect(bashrc).NotTo(BeAnExistingFile())
		Expect(filepath.Join(home, "copied.conf")).NotTo(BeAnExistingFile())
	})

	DescribeTable("writes a lifecycle result where the command writes", func(newCmd func(types.Repository, config.CrossPlatformSettings, pluginBootstrapProvider) *cobra.Command, action templates.LifecycleAction, lifecycle string) {
		m := newTemplateMachine("shown", "  install:\n    - {id: a, plugin: {name: tool-demo, command: provision, args: [a]}, resources: [{type: container, name: a}]}\n"+lifecycle)
		Expect(m.install()).To(Succeed())
		cmd, written := newCmd(nil, config.CrossPlatformSettings{}, nil), &bytes.Buffer{}
		cmd.SetOut(written)
		cmd.SetArgs([]string{"--template", m.template, "--format", "json"})
		stdout, err := captureStdoutGinkgo(cmd.Execute)
		Expect(err).NotTo(HaveOccurred())
		Expect(stdout).To(BeEmpty())
		var result templateLifecycleResult
		Expect(json.Unmarshal(written.Bytes(), &result)).To(Succeed(), written.String())
		Expect(result.Action).To(Equal(action))
		Expect(result.SelectedRunID).NotTo(BeEmpty())
	},
		Entry("status", NewStatusCmdWithPluginProvider, templates.LifecycleStatus, ""),
		Entry("maintain", NewMaintainCmdWithPluginProvider, templates.LifecycleMaintain, "  maintain:\n    - {id: b, plugin: {name: tool-demo, command: provision, args: [b]}}\n"),
	)
})
