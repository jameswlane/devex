//go:build linux

package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
)

// These specs run the built plugin, because the shell has to survive the end of
// the plugin's process, not only of the function that starts it.
var _ = Describe("restart-plasma as its own process", func() {
	var (
		root, pidFile string
		files         *os.Root
	)

	BeforeEach(func() {
		root = testhost.TempDir(GinkgoT())
		pidFile = filepath.Join(root, "pid")
		var err error
		files, err = os.OpenRoot(root)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(files.Close)
	})

	// restart runs the built plugin with plasmashell as the shell's script.
	// The caller may stop it through stop, which the CLI does with a signal
	// and, two seconds later, a kill.
	restart := func(plasmashell string, stop <-chan struct{}) error {
		GinkgoHelper()
		binary := filepath.Join(root, "plugin")
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		go func() {
			select {
			case <-stop:
				cancel()
			case <-ctx.Done():
			}
		}()
		output, err := exec.CommandContext(ctx, "go", "build", "-o", binary, ".").CombinedOutput()
		Expect(err).NotTo(HaveOccurred(), string(output))

		Expect(files.Mkdir("bin", 0o700)).To(Succeed())
		for name, script := range map[string]string{
			"kwriteconfig5": "exit 0",
			// The old shell ignores the first signal, and takes a moment to end
			// after the second one.
			"killall": `: > "$PLASMA_PID.ending"
case "$*" in *9*|*KILL*) (/bin/sleep 0.2; : > "$PLASMA_PID") >/dev/null 2>&1 & esac`,
			// Like the real pgrep, this finds a process that ended but was never waited for.
			"pgrep": `[ -s "$PLASMA_PID" ] && kill -0 "$(cat "$PLASMA_PID")"`,
			// Like the real shell, this one ends when another one is running.
			"plasmashell": `[ -s "$PLASMA_PID" ] && exit 0; echo $$ > "$PLASMA_PID"; ` + plasmashell,
		} {
			Expect(files.WriteFile(filepath.Join("bin", name), []byte("#!/bin/sh\n"+script+"\n"), 0o700)).To(Succeed())
		}
		GinkgoT().Setenv("PATH", filepath.Join(root, "bin")+":"+os.Getenv("PATH"))
		GinkgoT().Setenv("PLASMA_PID", pidFile)
		GinkgoT().Setenv("XDG_CURRENT_DESKTOP", "KDE")

		var stdout, stderr bytes.Buffer
		_, err = sdk.RunBinary(ctx, binary, sdk.NewRequest("restart-plasma"), nil, sdk.PluginRunOptions{
			IO: sdk.OperationIO{Stdout: &stdout, Stderr: &stderr},
		})
		GinkgoWriter.Print(stdout.String())
		GinkgoWriter.Print(stderr.String())
		return err
	}

	shellPID := func() int {
		GinkgoHelper()
		data, err := files.ReadFile("pid")
		Expect(err).NotTo(HaveOccurred())
		pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
		Expect(err).NotTo(HaveOccurred())
		return pid
	}

	It("leaves the new shell running in its own session after the plugin exits", func() {
		Expect(restart("exec /bin/sleep 60", nil)).To(Succeed())
		pid := shellPID()
		defer func() { _ = syscall.Kill(pid, syscall.SIGKILL) }()

		Consistently(func() error { return syscall.Kill(pid, 0) }, 2*time.Second).Should(Succeed())
		// A Ctrl+C or a closed terminal reaches the plugin's group, not the shell.
		group, err := syscall.Getpgid(pid)
		Expect(err).NotTo(HaveOccurred())
		Expect(group).To(Equal(pid))
	})

	It("still starts the new shell when it is stopped while the old one ends", func() {
		// This process stands in for the old shell.
		Expect(files.WriteFile("pid", []byte(strconv.Itoa(os.Getpid())), 0o600)).To(Succeed())
		stop := make(chan struct{})
		go func() {
			defer close(stop)
			for range 6000 {
				if _, err := files.Stat("pid.ending"); err == nil {
					return
				}
				time.Sleep(10 * time.Millisecond)
			}
		}()
		Expect(restart("exec /bin/sleep 60", stop)).To(MatchError(context.Canceled))
		pid := shellPID()
		Expect(pid).NotTo(Equal(os.Getpid()), "the old shell is still the only one")
		defer func() { _ = syscall.Kill(pid, syscall.SIGKILL) }()
		Expect(syscall.Kill(pid, 0)).To(Succeed())
	})

	It("accepts a shell that hands over to another one before it ends with an error", func() {
		// Without working OpenGL, plasmashell does this to use software rendering.
		Expect(restart(`/bin/sleep 60 & echo $! > "$PLASMA_PID"; exit 255`, nil)).To(Succeed())
		pid := shellPID()
		defer func() { _ = syscall.Kill(pid, syscall.SIGKILL) }()
		Expect(syscall.Kill(pid, 0)).To(Succeed())
	})

	DescribeTable("fails when the new shell ends at once",
		func(script, reason string) {
			Expect(restart(script, nil)).To(MatchError(ContainSubstring(reason)))
		},
		Entry("with an error", "exit 3", "plasmashell failed to start properly: exit status 3"),
		Entry("without an error", "exit 0", "plasmashell failed to start properly"),
	)
})
