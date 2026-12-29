//go:build !windows

package commands

import (
	"context"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"sync"
	"syscall"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/onsi/gomega/gbytes"
	"github.com/spf13/cobra"

	"github.com/jameswlane/devex/apps/cli/internal/commands/setup"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

const setupSignalHelper = "DEVEX_TEST_SETUP_SIGNAL_HELPER"

// The spec re-runs the test binary as the wizard: Ginkgo handles SIGTERM itself.
func init() {
	if os.Getenv(setupSignalHelper) == "" {
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM) // as in cmd/main.go
	defer stop()
	model := setup.NewDynamicSetupModel(&types.SetupConfig{Steps: []types.SetupStep{{
		ID: "start", Title: "First screen", Type: types.StepTypeInfo, Info: &types.InfoContent{Message: "start"},
	}}}, mocks.NewMockRepository(), config.CrossPlatformSettings{}, platform.DetectionResult{OS: "linux"}, nil)
	if err := runSetupWizard(ctx, &cobra.Command{}, model); err != nil {
		os.Exit(3)
	}
	os.Exit(0)
}

var _ = Describe("The setup wizard on SIGTERM (#1440)", func() {
	It("ends with an error every time", func() {
		const runs = 32 // which signal handler won used to be random
		codes := make([]int, runs)
		var wg sync.WaitGroup
		for i := range runs {
			wg.Go(func() {
				defer GinkgoRecover()
				wizard := exec.Command(os.Args[0])
				wizard.Env = append(os.Environ(), setupSignalHelper+"=1")
				stdin, err := wizard.StdinPipe()
				Expect(err).NotTo(HaveOccurred())
				defer func() { _ = stdin.Close() }()
				screen := gbytes.NewBuffer()
				wizard.Stdout, wizard.Stderr = screen, io.Discard
				Expect(wizard.Start()).To(Succeed())
				var reap sync.Once
				wait := func() { reap.Do(func() { _ = wizard.Wait() }) }
				// Also ends the wizard when an assertion below fails.
				defer func() { _ = wizard.Process.Kill(); wait() }()
				hung := time.AfterFunc(20*time.Second, func() { _ = wizard.Process.Kill() })
				defer hung.Stop()

				Eventually(screen, 15*time.Second).Should(gbytes.Say("First screen"))
				Expect(wizard.Process.Signal(syscall.SIGTERM)).To(Succeed())
				wait()
				codes[i] = wizard.ProcessState.ExitCode()
			})
		}
		wg.Wait()
		Expect(codes).To(HaveEach(3), "0 is a false success, -1 a wizard that hung")
	})
})
