package templateexec_test

import (
	"context"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/templateexec"
	"github.com/jameswlane/devex/apps/cli/internal/templates"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var _ = Describe("Template dry-run organization policy", func() {
	writePolicy := func(contents string) {
		GinkgoHelper()
		teamDir := os.Getenv("DEVEX_TEAM_CONFIG_DIR")
		Expect(os.MkdirAll(teamDir, 0o750)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(teamDir, "policy.yaml"), []byte(contents), 0o600)).To(Succeed())
	}

	makePlan := func(action templates.LifecycleAction) templates.ExecutionPlan {
		return templates.ExecutionPlan{
			ID:         "plan-" + string(action),
			TemplateID: "policy-test",
			Action:     action,
			Steps: []templates.PlannedStep{
				{
					ID:   "step-a",
					Type: templates.StepTypeApp,
					App: &types.AppConfig{
						BaseConfig:    types.BaseConfig{Name: "denied-one"},
						InstallMethod: "apt",
					},
				},
				{
					ID:   "step-b",
					Type: templates.StepTypeApp,
					App: &types.AppConfig{
						BaseConfig:    types.BaseConfig{Name: "denied-two"},
						InstallMethod: "apt",
					},
				},
			},
		}
	}

	It("fails dry-run Execute and lists every denied app step", func() {
		writePolicy("version: '1'\napplications:\n  deny: [denied-one, denied-two]\n")
		runtime := templateexec.NewExecutionRuntime(nil, nil)

		_, err := runtime.Execute(context.Background(), makePlan(templates.LifecycleInstall), templateexec.ExecuteOptions{DryRun: true})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("organization policy denied installation:"))
		Expect(err.Error()).To(ContainSubstring(`"denied-one"`))
		Expect(err.Error()).To(ContainSubstring(`"denied-two"`))
	})

	It("redacts sensitive answers a denied app name contains", func() {
		writePolicy("version: '1'\napplications:\n  deny: ['denied-*']\n")
		plan := makePlan(templates.LifecycleInstall)
		plan.SensitiveValues = []string{"one"}

		_, err := templateexec.NewExecutionRuntime(nil, nil).Execute(context.Background(), plan, templateexec.ExecuteOptions{DryRun: true})
		Expect(err).To(MatchError(And(
			ContainSubstring(`"denied-[REDACTED]"`),
			Not(ContainSubstring("denied-one")),
			ContainSubstring(`"denied-two"`),
		)))
	})

	It("allows dry-run Execute under an approval-only policy", func() {
		_, public, err := security.GenerateApprovalKey()
		Expect(err).NotTo(HaveOccurred())
		writePolicy("version: '1'\napproval:\n  required: true\n  approvers:\n    - id: it\n      public_key: " + public + "\n")

		runtime := templateexec.NewExecutionRuntime(nil, nil)
		for _, action := range []templates.LifecycleAction{templates.LifecycleInstall, templates.LifecycleMaintain} {
			res, execErr := runtime.Execute(context.Background(), makePlan(action), templateexec.ExecuteOptions{DryRun: true})
			Expect(execErr).NotTo(HaveOccurred())
			Expect(res.DryRun).To(BeTrue())
			Expect(res.StepsPlanned).To(Equal(2))
		}
	})
})
