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
	var root, pidFile string

	BeforeEach(func() {
		root = testhost.TempDir(GinkgoT())
		pidFile = filepath.Join(root, "pid")
	})

	// restart runs the built plugin with plasmashell as the shell's script.
	restart := func(plasmashell string) error {
		GinkgoHelper()
		binary := filepath.Join(root, "plugin")
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		output, err := exec.CommandContext(ctx, "go", "build", "-o", binary, ".").CombinedOutput()
		Expect(err).NotTo(HaveOccurred(), string(output))

		bin := filepath.Join(root, "bin")
		Expect(os.Mkdir(bin, 0o700)).To(Succeed())
		for name, script := range map[string]string{
			"kwriteconfig5": "exit 0",
			// The plugin gets a stop signal right after the old shell is gone.
			"killall": `: > "$PLASMA_PID"; kill -TERM "$PPID"`,
			// Like the real pgrep, this finds a process that ended but was never waited for.
			"pgrep":       `[ -s "$PLASMA_PID" ] && kill -0 "$(cat "$PLASMA_PID")"`,
			"plasmashell": `echo $$ > "$PLASMA_PID"; ` + plasmashell,
		} {
			Expect(os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+script+"\n"), 0o700)).To(Succeed())
		}
		GinkgoT().Setenv("PATH", bin+":"+os.Getenv("PATH"))
		GinkgoT().Setenv("PLASMA_PID", pidFile)
		GinkgoT().Setenv("XDG_CURRENT_DESKTOP", "KDE")

		var out bytes.Buffer
		_, err = sdk.RunBinary(ctx, binary, sdk.NewRequest("restart-plasma"), nil, sdk.PluginRunOptions{
			IO: sdk.OperationIO{Stdout: &out, Stderr: &out},
		})
		GinkgoWriter.Print(out.String())
		return err
	}

	shellPID := func() int {
		GinkgoHelper()
		data, err := os.ReadFile(pidFile)
		Expect(err).NotTo(HaveOccurred())
		pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
		Expect(err).NotTo(HaveOccurred())
		return pid
	}

	It("leaves the new shell running in its own session after the plugin exits", func() {
		Expect(restart("exec /bin/sleep 60")).To(Succeed())
		pid := shellPID()
		defer func() { _ = syscall.Kill(pid, syscall.SIGKILL) }()

		Consistently(func() error { return syscall.Kill(pid, 0) }, 2*time.Second).Should(Succeed())
		// A Ctrl+C or a closed terminal reaches the plugin's group, not the shell.
		group, err := syscall.Getpgid(pid)
		Expect(err).NotTo(HaveOccurred())
		Expect(group).To(Equal(pid))
	})

	It("still starts the new shell when it is stopped after ending the old one", func() {
		// This process stands in for the old shell.
		Expect(os.WriteFile(pidFile, []byte(strconv.Itoa(os.Getpid())), 0o600)).To(Succeed())
		Expect(restart("exec /bin/sleep 60")).To(Succeed())
		pid := shellPID()
		defer func() { _ = syscall.Kill(pid, syscall.SIGKILL) }()
		Expect(syscall.Kill(pid, 0)).To(Succeed())
	})

	DescribeTable("fails when the new shell ends at once",
		func(script, reason string) {
			Expect(restart(script)).To(MatchError(ContainSubstring(reason)))
		},
		Entry("with an error", "exit 3", "plasmashell failed to start properly: exit status 3"),
		Entry("without an error", "exit 0", "plasmashell failed to start properly"),
	)
})
