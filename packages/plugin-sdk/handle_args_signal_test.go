package sdk_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// signalFixtureEnv re-executes the test binary as a plugin process that calls
// sdk.Run, so signal delivery is observed across a real process boundary.
const signalFixtureEnv = "DEVEX_SDK_RUN_SIGNAL_FIXTURE"

// runSignalFixture runs inside the child process and never returns.
func runSignalFixture(dir string) {
	provider := sdk.NewProvider[sdk.PackagesItem, struct{}](sdk.PluginInfo{Name: "signal-fixture"})
	provider.Handle("run", func(ctx context.Context, _ *sdk.CommandContext, _ []sdk.PackagesItem, _ struct{}) ([]sdk.Result, error) {
		fmt.Println("ready")
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Minute):
			return nil, fmt.Errorf("context was not cancelled")
		}
	})
	reqPath := filepath.Join(dir, "request.json")
	respPath := filepath.Join(dir, "events.ndjson")
	code := sdk.Run(provider, []string{"--request", reqPath, "--response", respPath}, os.Stdout, os.Stderr)
	os.Exit(code)
}

var _ = Describe("Run signal handling", func() {
	It("cancels a v2 provider's context on SIGTERM and exits with an error", func() {
		if runtime.GOOS == "windows" {
			Skip("POSIX signals")
		}
		runDir := GinkgoT().TempDir()
		reqBytes, err := json.Marshal(sdk.NewRequest("run"))
		Expect(err).NotTo(HaveOccurred())
		Expect(os.WriteFile(filepath.Join(runDir, "request.json"), reqBytes, 0o600)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(runDir, "events.ndjson"), nil, 0o600)).To(Succeed())

		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		DeferCleanup(cancel)
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestSDK$")
		cmd.WaitDelay = time.Second
		cmd.Env = append(os.Environ(), signalFixtureEnv+"="+runDir)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		stdout, err := cmd.StdoutPipe()
		Expect(err).NotTo(HaveOccurred())
		Expect(cmd.Start()).To(Succeed())
		reader := bufio.NewReader(stdout)
		line, readErr := reader.ReadString('\n')
		done := make(chan struct{})
		go func() {
			_, _ = io.Copy(io.Discard, reader)
			_ = cmd.Wait()
			close(done)
		}()
		DeferCleanup(func() { _ = cmd.Process.Kill(); <-done })
		Expect(readErr).NotTo(HaveOccurred())
		Expect(line).To(Equal("ready\n"))

		Expect(cmd.Process.Signal(syscall.SIGTERM)).To(Succeed())
		Eventually(done).WithTimeout(10 * time.Second).Should(BeClosed())
		Expect(cmd.ProcessState.ExitCode()).To(Equal(1))
		Expect(stderr.String()).To(ContainSubstring("Error: context canceled"))
	})
})
