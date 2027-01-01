package commands

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/cobra"

	"github.com/jameswlane/devex/apps/cli/internal/commands/setup"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/undo"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
)

var _ = Describe("devex setup --setup-config", func() {
	DescribeTable("records the startup files its actions change for undo", func(ctx SpecContext, exit string, succeeds bool) {
		if _, err := exec.LookPath("sh"); err != nil {
			Skip("execute actions run through sh")
		}
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		bashrc := filepath.Join(home, ".bashrc")
		Expect(os.WriteFile(bashrc, []byte("# mine\n"), 0o600)).To(Succeed())
		GinkgoT().Setenv("DEMO_RC", bashrc)

		block := `printf '# >>> devex >>>\nexport DEMO=1\n# <<< devex <<<\n' >> "$DEMO_RC"; exit ` + exit
		model := setup.NewDynamicSetupModel(&types.SetupConfig{Steps: []types.SetupStep{{
			ID: "apps", Title: "Apps", Type: types.StepTypeAction,
			Action: &types.StepAction{Type: types.ActionTypeExecute, OnError: types.ErrorBehaviorStop, Params: map[string]any{"command": block}},
		}}}, mocks.NewMockRepository(), config.CrossPlatformSettings{HomeDir: home}, platform.DetectionResult{OS: "linux"}, nil)
		cmd := &cobra.Command{}
		var out bytes.Buffer
		cmd.SetIn(strings.NewReader("\r"))
		cmd.SetOut(&out)

		err := runSetupWizard(ctx, cmd, model)
		Expect(err == nil).To(Equal(succeeds), "error: %v", err)
		Expect(os.ReadFile(bashrc)).To(ContainSubstring("export DEMO=1"))
		Expect(out.String()).To(ContainSubstring("Undo the setup changes with: devex undo setup-"))

		result, err := undoNewest(undo.NewUndoManager(devexpaths.ForHome(home).Config), false)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Success).To(BeTrue())
		Expect(os.ReadFile(bashrc)).To(BeEquivalentTo("# mine\n"))
	},
		Entry("after a finished workflow", "0", true),
		Entry("after a failed action", "1", false),
	)
})
