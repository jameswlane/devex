package commands

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/templates"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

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
			return displayExecutionPlan(plan, "table")
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(tableOut).To(ContainSubstring("skipped docker-catalog: Docker has no install option for linux/opensuse-tumbleweed"))

		jsonOut, err := captureStdoutGinkgo(func() error {
			return displayExecutionPlan(plan, "json")
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(jsonOut).To(ContainSubstring(`"skipped_steps"`))
		Expect(jsonOut).To(ContainSubstring("Docker has no install option for linux/opensuse-tumbleweed"))

		yamlOut, err := captureStdoutGinkgo(func() error {
			return displayExecutionPlan(plan, "yaml")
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
})
