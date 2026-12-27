//go:build !windows

package tui

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Curlpipe install authorization", func() {
	curlpipe := func(scope string, config map[string]any) []types.CrossPlatformApp {
		return []types.CrossPlatformApp{{Install: []types.InstallOption{{Provider: "curlpipe", Scope: scope, Config: config}}}}
	}
	It("requests sudo credentials up front for a system-scope curlpipe install", func() {
		// The plugin declares system privilege and runs under `sudo -n`; without
		// this the attended prompt never appears (#878). macOS prompts natively.
		Expect(NeedsElevation(curlpipe("", map[string]any{"url": "https://example.com/install.sh"}))).To(Equal(runtime.GOOS != "darwin"))
	})
	It("leaves user-scope curlpipe installs alone", func() {
		Expect(NeedsElevation(curlpipe("user", map[string]any{"url": "https://example.com/install.sh"}))).To(BeFalse())
	})
	It("leaves hook-driven curlpipe options to the hook checks", func() {
		apps := curlpipe("", nil)
		apps[0].Install[0].Hooks.PreInstall = []types.InstallCommand{{Shell: "curl -fsSL https://example.com/install.sh | sh"}}
		Expect(NeedsElevation(apps)).To(BeFalse())
	})
	It("authorizes sudo before running a system-scope curlpipe install", func() {
		if os.Geteuid() == 0 || runtime.GOOS == "darwin" {
			Skip("root and macOS do not use the sudo pre-authorization")
		}
		recorder := sdktest.NewRecorder(GinkgoT())
		recorder.Script("sudo", []string{"-n", "-v"}, sdktest.Response{ExitCode: 1, Stderr: "sudo: a password is required\n"})
		recorder.Script("sudo", []string{"-n", "true"}, sdktest.Response{ExitCode: 1, Stderr: "sudo: a password is required\n"})
		err := AuthorizeInstallation(context.Background(), curlpipe("", map[string]any{"url": "https://example.com/install.sh"}), false)
		Expect(errors.Is(err, ErrSudoAuthorization)).To(BeTrue())
		Expect(recorder.Calls("sudo")).To(Equal([]sdktest.Call{{Args: []string{"-n", "-v"}}, {Args: []string{"-n", "true"}}}))
	})
	It("authorizes a NOPASSWD user whom `sudo -n -v` refuses", func() {
		if os.Geteuid() == 0 || runtime.GOOS == "darwin" {
			Skip("root and macOS do not use the sudo pre-authorization")
		}
		// sudo's verifypw=all default refuses -v when another sudoers entry
		// needs a password (openSUSE's `ALL ALL=(ALL) ALL`); `sudo -n CMD` works.
		recorder := sdktest.NewRecorder(GinkgoT())
		recorder.Script("sudo", []string{"-n", "-v"}, sdktest.Response{ExitCode: 1, Stderr: "sudo: a password is required\n"})
		recorder.Script("sudo", []string{"-n", "true"}, sdktest.Response{})
		Expect(AuthorizeInstallation(context.Background(), curlpipe("", map[string]any{"url": "https://example.com/install.sh"}), false)).To(Succeed())
	})
	It("authorizes cached credentials when sudoers does not allow `true`", func() {
		if os.Geteuid() == 0 || runtime.GOOS == "darwin" {
			Skip("root and macOS do not use the sudo pre-authorization")
		}
		recorder := sdktest.NewRecorder(GinkgoT())
		recorder.Script("sudo", []string{"-n", "-v"}, sdktest.Response{})
		recorder.Script("sudo", []string{"-n", "true"}, sdktest.Response{ExitCode: 1, Stderr: "Sorry, user tester is not allowed to execute '/usr/bin/true' as root\n"})
		Expect(AuthorizeInstallation(context.Background(), curlpipe("", map[string]any{"url": "https://example.com/install.sh"}), false)).To(Succeed())
		Expect(recorder.Calls("sudo")).To(Equal([]sdktest.Call{{Args: []string{"-n", "-v"}}}))
	})
})

var _ = Describe("Noninteractive installer authorization", func() {
	var recorder *sdktest.Recorder
	var installer *StreamingInstaller
	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), "apt-get")
		installer = &StreamingInstaller{ctx: context.Background(), config: DefaultInstallerConfig(), executor: NewDefaultCommandExecutor()}
	})
	It("stops before opening the installer when non-TTY authorization fails", func() {
		if os.Geteuid() == 0 {
			Skip("root does not require sudo authorization")
		}
		recorder.Script("sudo", []string{"-n", "-v"}, sdktest.Response{ExitCode: 1})
		recorder.Script("sudo", []string{"-n", "true"}, sdktest.Response{ExitCode: 1})
		stdin, err := os.Open(os.DevNull)
		Expect(err).NotTo(HaveOccurred())
		originalStdin := os.Stdin
		os.Stdin = stdin
		DeferCleanup(func() { os.Stdin = originalStdin; Expect(stdin.Close()).To(Succeed()) })
		apps := []types.CrossPlatformApp{{Install: []types.InstallOption{{Provider: "apt", Config: map[string]any{"packages": []string{"git"}}}}}}
		err = StartInstallation(context.Background(), apps, nil, config.CrossPlatformSettings{})
		Expect(errors.Is(err, ErrSudoAuthorization)).To(BeTrue())
		Expect(recorder.Calls("apt-get")).To(BeEmpty())
	})
	It("fails promptly with guidance when credentials are missing without prompting", func() {
		recorder.Script("sudo", []string{"-n", "true"}, sdktest.Response{ExitCode: 1})
		recorder.Script("sudo", []string{"-n", "--", "apt-get", "update"}, sdktest.Response{ExitCode: 1, Stderr: "sudo: a password is required\n"})
		recorder.Script("sudo", []string{"-n", "-v"}, sdktest.Response{ExitCode: 1})
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		err := installer.executeCommandStream(ctx, "sudo -n apt-get update")
		Expect(errors.Is(err, ErrSudoAuthorization)).To(BeTrue())
		Expect(ctx.Err()).NotTo(HaveOccurred())
		for _, call := range recorder.Calls("sudo") {
			Expect(call.Args[0]).To(Equal("-n"))
		}
		Expect(recorder.Calls("apt-get")).To(BeEmpty())
	})
	It("executes privileged commands after foreground authorization and refreshes noninteractively", func() {
		Expect(exec.CommandContext(context.Background(), "sudo", "-v").Run()).To(Succeed())
		Expect(authorizeSudo(context.Background(), false)).To(Succeed())
		Expect(installer.executeCommandStream(context.Background(), "sudo -n apt-get update")).To(Succeed())
		Expect(recorder.Calls("apt-get")).To(Equal([]sdktest.Call{{Args: []string{"update"}, ElevationRequested: true}}))
	})
	It("never prompts when a catalog pipeline invokes sudo", func() {
		bash, err := exec.LookPath("bash")
		// The recorder deliberately isolates PATH; append the host shell's directory
		// so the recorded fake sudo still wins over a real (possibly passwordless) one.
		if err != nil {
			bash = "/bin/bash"
		}
		GinkgoT().Setenv("PATH", os.Getenv("PATH")+string(os.PathListSeparator)+filepath.Dir(bash))
		recorder.Script("sudo", []string{"-n", "-n", "apt-get", "update"}, sdktest.Response{ExitCode: 1})
		recorder.Script("sudo", []string{"-n", "apt-get", "update"}, sdktest.Response{ExitCode: 1})
		recorder.Script("sudo", []string{"-n", "-v"}, sdktest.Response{ExitCode: 1})
		recorder.Script("sudo", []string{"-n", "true"}, sdktest.Response{ExitCode: 1})
		err = installer.executeCommandStream(context.Background(), "echo ready | sudo apt-get update")
		Expect(err).To(MatchError(ContainSubstring("sudo authorization expired")))
		// The recorded fake, not the host's sudo, must have handled the pipeline.
		Expect(recorder.Calls("sudo")).NotTo(BeEmpty())
		for _, call := range recorder.Calls("sudo") {
			Expect(call.Args[0]).To(Equal("-n"))
		}
	})
	It("kills and reaps a running sudo child on cancellation", func() {
		sudo, err := exec.LookPath("sudo")
		Expect(err).NotTo(HaveOccurred())
		pidFile := filepath.Join(GinkgoT().TempDir(), "pid")
		GinkgoT().Setenv("SUDO_PID_FILE", pidFile)
		Expect(os.WriteFile(sudo, []byte("#!/bin/sh\nif [ \"$2\" = true ]; then exit 0; fi\nprintf '%s' \"$$\" > \"$SUDO_PID_FILE\"\nexec /bin/sleep 60\n"), 0700)).To(Succeed())
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- installer.executeCommandStream(ctx, "sudo -n apt-get update") }()
		// The shell's redirect creates the pid file before printf writes to it, so
		// wait for a parseable pid rather than mere file existence.
		var pid int
		Eventually(func() error {
			data, err := os.ReadFile(pidFile)
			if err != nil {
				return err
			}
			pid, err = strconv.Atoi(strings.TrimSpace(string(data)))
			return err
		}).Should(Succeed())
		cancel()
		Eventually(done).Should(Receive(MatchError(context.Canceled)))
		Expect(syscall.Kill(pid, 0)).To(Equal(syscall.ESRCH))
	})
})

var _ = Describe("Pre-TUI plugin sudo authorization (#1265)", func() {
	nonTTYStdin := func() {
		stdin, err := os.Open(os.DevNull)
		Expect(err).NotTo(HaveOccurred())
		orig := os.Stdin
		os.Stdin = stdin
		DeferCleanup(func() { os.Stdin = orig; Expect(stdin.Close()).To(Succeed()) })
	}

	flatpakApp := func(name string) types.CrossPlatformApp {
		return types.CrossPlatformApp{
			Name: name,
			Install: []types.InstallOption{{
				Provider:  "flatpak",
				Platforms: []string{"linux"},
				Config:    map[string]any{"packages": []string{"app.zen_browser.zen"}},
			}},
		}
	}

	BeforeEach(func() {
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
	})

	It("authorizes sudo when a plugin reports system access is needed", func() {
		if os.Geteuid() == 0 || runtime.GOOS != "linux" {
			Skip("Linux non-root pre-TUI authorization only")
		}
		nonTTYStdin()
		recorder := sdktest.NewRecorder(GinkgoT())
		recorder.Script("sudo", []string{"-n", "-v"}, sdktest.Response{ExitCode: 1})
		recorder.Script("sudo", []string{"-n", "true"}, sdktest.Response{ExitCode: 1})

		orig := appNeedsSystemAccess
		DeferCleanup(func() { appNeedsSystemAccess = orig })
		var checked []string
		appNeedsSystemAccess = func(_ context.Context, app types.CrossPlatformApp) (bool, error) {
			checked = append(checked, app.Name)
			return app.Name == "zen-browser", nil
		}

		err := StartInstallation(context.Background(), []types.CrossPlatformApp{
			flatpakApp("zen-browser"),
			flatpakApp("second-app"),
		}, nil, config.CrossPlatformSettings{})
		Expect(errors.Is(err, ErrSudoAuthorization)).To(BeTrue())
		Expect(checked).To(Equal([]string{"zen-browser"}))
		Expect(recorder.Calls("sudo")).NotTo(BeEmpty())
	})

	It("does not prompt for sudo when no plugin needs system access", func() {
		if os.Geteuid() == 0 || runtime.GOOS != "linux" {
			Skip("Linux non-root pre-TUI authorization only")
		}
		nonTTYStdin()
		recorder := sdktest.NewRecorder(GinkgoT())

		orig := appNeedsSystemAccess
		DeferCleanup(func() { appNeedsSystemAccess = orig })
		calls := 0
		appNeedsSystemAccess = func(_ context.Context, _ types.CrossPlatformApp) (bool, error) {
			calls++
			return false, nil
		}

		Expect(authorizeBeforeTUI(context.Background(), []types.CrossPlatformApp{flatpakApp("zen-browser")})).To(Succeed())
		Expect(calls).To(Equal(1))
		Expect(recorder.Calls("sudo")).To(BeEmpty())
	})

	It("skips plugin checks when NeedsElevation is already true", func() {
		if os.Geteuid() == 0 {
			Skip("root does not require sudo authorization")
		}
		nonTTYStdin()
		recorder := sdktest.NewRecorder(GinkgoT())
		recorder.Script("sudo", []string{"-n", "-v"}, sdktest.Response{})

		orig := appNeedsSystemAccess
		DeferCleanup(func() { appNeedsSystemAccess = orig })
		calls := 0
		appNeedsSystemAccess = func(_ context.Context, _ types.CrossPlatformApp) (bool, error) {
			calls++
			return true, nil
		}

		aptApp := types.CrossPlatformApp{
			Name:    "git",
			Install: []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"git"}}}},
		}
		Expect(authorizeBeforeTUI(context.Background(), []types.CrossPlatformApp{aptApp, flatpakApp("zen-browser")})).To(Succeed())
		Expect(calls).To(Equal(0))
		Expect(recorder.Calls("sudo")).To(Equal([]sdktest.Call{{Args: []string{"-n", "-v"}}}))
	})

	It("ignores plugin check errors and continues to remaining apps", func() {
		if os.Geteuid() == 0 || runtime.GOOS != "linux" {
			Skip("Linux non-root pre-TUI authorization only")
		}
		nonTTYStdin()
		recorder := sdktest.NewRecorder(GinkgoT())

		orig := appNeedsSystemAccess
		DeferCleanup(func() { appNeedsSystemAccess = orig })
		var checked []string
		appNeedsSystemAccess = func(_ context.Context, app types.CrossPlatformApp) (bool, error) {
			checked = append(checked, app.Name)
			if app.Name == "broken" {
				return false, errors.New("describe failed")
			}
			return false, nil
		}

		Expect(authorizeBeforeTUI(context.Background(), []types.CrossPlatformApp{
			flatpakApp("broken"),
			flatpakApp("ok"),
		})).To(Succeed())
		Expect(checked).To(Equal([]string{"broken", "ok"}))
		Expect(recorder.Calls("sudo")).To(BeEmpty())
	})
})
