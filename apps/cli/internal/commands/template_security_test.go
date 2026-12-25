package commands

import (
	"context"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/templates"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var _ = Describe("Template app steps and security.yaml (#697)", func() {
	It("checks script commands with the configured security level", func() {
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		marker := filepath.Join(home, "marker")
		step := templates.PlannedStep{
			ID: "tool", Type: templates.StepTypeApp,
			Request: templates.ExecutionRequest{Command: "install"},
			App: &types.AppConfig{
				BaseConfig:     types.BaseConfig{Name: "Tool"},
				InstallMethod:  "script",
				InstallCommand: "{ printf ran > " + marker + "; }",
			},
		}
		run := func(level security.SecurityLevel) error {
			settings := config.CrossPlatformSettings{HomeDir: home, ResolvedSecurity: &security.SecurityConfig{Level: level}}
			runtime, err := newTemplateRuntime(nil, nil, settings)
			Expect(err).NotTo(HaveOccurred())
			_, err = runtime.Executors[templates.StepTypeApp].ExecuteStep(context.Background(), step)
			return err
		}

		Expect(run(security.SecurityLevelStrict)).To(MatchError(ContainSubstring(`install hook policy rejected shell for app "Tool"`)))
		Expect(marker).NotTo(BeAnExistingFile())
		Expect(run(security.SecurityLevelModerate)).To(Succeed())
		Expect(os.ReadFile(marker)).To(Equal([]byte("ran")))
	})
})
