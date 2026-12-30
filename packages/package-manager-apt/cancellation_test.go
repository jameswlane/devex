//go:build unix

package main_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	main "github.com/jameswlane/devex/packages/package-manager-apt"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("APT native cancellation", func() {
	// replaceNative replaces the native command that has marker as an argument,
	// or its sudo call, with the command that fixture returns.
	replaceNative := func(marker string, fixture func(ctx context.Context) *exec.Cmd) {
		GinkgoHelper()
		// These specs cover the terminal, not the unattended path.
		GinkgoT().Setenv(sdk.UnattendedEnv, "")
		GinkgoT().Setenv("CI", "")
		recorder := sdktest.NewRecorder(GinkgoT(), "apt", "apt-get", "apt-cache", "dpkg-query")
		recorder.Fallback("dpkg-query", sdktest.Response{ExitCode: 1})
		original := sdk.NewCommandContext
		DeferCleanup(func() { sdk.NewCommandContext = original })
		sdk.NewCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
			if slices.Contains(args, marker) && !slices.Contains(args, "policy") {
				return fixture(ctx)
			}
			return original(ctx, name, args...)
		}
	}
	gitRequest := func(command string) sdk.Request {
		return sdktest.NewRequest(command).Item(sdk.PackagesItem{ID: "git", Packages: []string{"git"}}).Build()
	}

	DescribeTable("cancels a running operation and terminates the native process",
		func(command, marker string) {
			started := filepath.Join(GinkgoT().TempDir(), "started")
			replaceNative(marker, func(ctx context.Context) *exec.Cmd {
				return exec.CommandContext(ctx, "/bin/sh", "-c", `echo $$ > "$1.new"; /bin/mv "$1.new" "$1"; exec /bin/sleep 60`, "fixture", started)
			})
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var resp sdk.Response
			done := make(chan error, 1)
			go func() {
				var err error
				resp, err = sdktest.RunProvider(ctx, main.NewAPTPlugin(), gitRequest(command))
				done <- err
			}()
			Eventually(started, 5*time.Second).Should(BeAnExistingFile())
			data, err := os.ReadFile(started)
			Expect(err).NotTo(HaveOccurred())
			pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
			Expect(err).NotTo(HaveOccurred())
			defer func() { _ = syscall.Kill(pid, syscall.SIGKILL) }()

			cancel()

			Eventually(done, 3*time.Second).Should(Receive(MatchError(ContainSubstring("context canceled"))))
			Eventually(func() error { return syscall.Kill(pid, 0) }, 3*time.Second).Should(Equal(syscall.ESRCH))
			for _, result := range resp.Results {
				Expect(result.Status).To(Equal(sdk.StatusFailed))
			}
		},
		Entry(nil, "search", "search"),
		Entry(nil, "list", "list"),
		Entry(nil, "install", "install"),
		Entry(nil, "upgrade", "--only-upgrade"),
	)

	It("lets the user answer a question of an interactive upgrade", func() {
		answers, terminal, err := os.Pipe()
		Expect(err).NotTo(HaveOccurred())
		defer func() { _ = answers.Close() }()
		stdin := os.Stdin
		os.Stdin = answers
		defer func() { os.Stdin = stdin }()
		_, err = terminal.WriteString("Y\n")
		Expect(err).NotTo(HaveOccurred())
		Expect(terminal.Close()).To(Succeed())

		replaceNative("--only-upgrade", func(ctx context.Context) *exec.Cmd {
			return exec.CommandContext(ctx, "/bin/sh", "-c", `read -r answer && [ "$answer" = Y ]`)
		})
		resp, err := sdktest.RunProvider(context.Background(), main.NewAPTPlugin(), gitRequest("upgrade"))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusUpgraded))
	})

	It("does not launch an operation after cancellation", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "apt")
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		req := sdktest.NewRequest("search").
			Item(sdk.PackagesItem{ID: "git", Packages: []string{"git"}}).
			Build()
		_, err := sdktest.RunProvider(ctx, main.NewAPTPlugin(), req)
		Expect(err).To(MatchError(ContainSubstring("context canceled")))
		Expect(recorder.Calls("apt")).To(BeEmpty())
		Expect(recorder.Calls("sudo")).To(BeEmpty())
	})
})
