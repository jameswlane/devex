package main

import (
	"context"
	"os"
	"path/filepath"
	"runtime"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func writeProcFile(root, rel, value string) {
	path := filepath.Join(root, filepath.FromSlash(rel))
	Expect(os.MkdirAll(filepath.Dir(path), 0o755)).To(Succeed())
	Expect(os.WriteFile(path, []byte(value), 0o644)).To(Succeed())
}

var _ = Describe("Linux sysctl configuration", func() {
	var (
		plugin   *SystemSetupPlugin
		procRoot string
		confPath string
	)

	BeforeEach(func() {
		tmpDir := GinkgoT().TempDir()
		procRoot = filepath.Join(tmpDir, "proc", "sys")
		confPath = filepath.Join(tmpDir, "etc", "sysctl.d", "99-devex.conf")

		plugin = NewSystemSetupPlugin()
		plugin.goos = "linux"
		plugin.procSysRoot = procRoot
		plugin.sysctlConf = confPath
	})

	Describe("live value checks", func() {
		It("treats 2097152 watches as configured and 8192 as not configured", func() {
			writeProcFile(procRoot, "fs/inotify/max_user_watches", "524288\n")
			Expect(plugin.checkLinuxSysctl(linuxSysctlWatches)).To(BeTrue())

			writeProcFile(procRoot, "fs/inotify/max_user_watches", "2097152\n")
			Expect(plugin.checkLinuxSysctl(linuxSysctlWatches)).To(BeTrue())

			writeProcFile(procRoot, "fs/inotify/max_user_watches", "8192\n")
			Expect(plugin.checkLinuxSysctl(linuxSysctlWatches)).To(BeFalse())

			writeProcFile(procRoot, "fs/inotify/max_user_watches", "524287\n")
			Expect(plugin.checkLinuxSysctl(linuxSysctlWatches)).To(BeFalse())

			writeProcFile(procRoot, "fs/inotify/max_user_watches", "not-a-number\n")
			Expect(plugin.checkLinuxSysctl(linuxSysctlWatches)).To(BeFalse())
		})

		It("treats only 10 swappiness as configured", func() {
			writeProcFile(procRoot, "vm/swappiness", "10\n")
			Expect(plugin.checkLinuxSysctl(linuxSysctlSwappiness)).To(BeTrue())

			writeProcFile(procRoot, "vm/swappiness", "60\n")
			Expect(plugin.checkLinuxSysctl(linuxSysctlSwappiness)).To(BeFalse())

			writeProcFile(procRoot, "vm/swappiness", "invalid\n")
			Expect(plugin.checkLinuxSysctl(linuxSysctlSwappiness)).To(BeFalse())
		})

		It("treats unreadable proc files as not configured", func() {
			Expect(plugin.checkLinuxSysctl(linuxSysctlWatches)).To(BeFalse())
			Expect(plugin.checkLinuxSysctl(linuxSysctlSwappiness)).To(BeFalse())
		})
	})

	Describe("renderSysctlConf", func() {
		It("keeps vm.swappiness=10 when applying watches to a file that already has it", func() {
			existing := "vm.swappiness=10\n"
			out, _ := renderSysctlConf(existing, linuxSysctlWatches.key, map[string]string{
				linuxSysctlSwappiness.key: "10",
			})
			Expect(out).To(Equal("fs.inotify.max_user_watches=524288\nvm.swappiness=10\n"))
		})

		It("records live vm.swappiness=10 when applying watches to a file that lost it", func() {
			existing := "fs.inotify.max_user_watches=65536\n"
			out, _ := renderSysctlConf(existing, linuxSysctlWatches.key, map[string]string{
				linuxSysctlSwappiness.key: "10",
			})
			Expect(out).To(Equal("fs.inotify.max_user_watches=524288\nvm.swappiness=10\n"))
		})

		It("replaces a stale vm.swappiness with the live 10 when applying watches", func() {
			out, _ := renderSysctlConf("vm.swappiness=60\n", linuxSysctlWatches.key, map[string]string{
				linuxSysctlSwappiness.key: "10",
			})
			Expect(out).To(Equal("fs.inotify.max_user_watches=524288\nvm.swappiness=10\n"))
		})

		It("omits the other managed key when absent from the file and not acceptable live", func() {
			out, _ := renderSysctlConf("", linuxSysctlSwappiness.key, map[string]string{
				linuxSysctlWatches.key: "8192",
			})
			Expect(out).To(Equal("vm.swappiness=10\n"))
		})

		It("does not lower a persisted 1048576 watcher value when only swappiness is applied", func() {
			existing := "fs.inotify.max_user_watches = 1048576\n"
			out, _ := renderSysctlConf(existing, linuxSysctlSwappiness.key, map[string]string{
				linuxSysctlWatches.key: "1048576",
			})
			Expect(out).To(Equal("fs.inotify.max_user_watches=1048576\nvm.swappiness=10\n"))
		})

		It("does not lower a live 1048576 watcher value when only swappiness is applied and file has none", func() {
			out, _ := renderSysctlConf("", linuxSysctlSwappiness.key, map[string]string{
				linuxSysctlWatches.key: "1048576",
			})
			Expect(out).To(Equal("fs.inotify.max_user_watches=1048576\nvm.swappiness=10\n"))
		})

		It("keeps unmanaged lines and comments, collapses duplicates, and is idempotent", func() {
			existing := "# DevEx managed sysctl\n" +
				"net.core.somaxconn = 4096\n" +
				"; semicolon comment\n" +
				"vm.swappiness = 60\n" +
				"fs.inotify.max_user_watches = 8192\n" +
				"# keep this comment\n" +
				"vm.swappiness=10\n" +
				"fs.inotify.max_user_watches=65536\n" +
				"\n\n"

			expected := "# DevEx managed sysctl\n" +
				"net.core.somaxconn = 4096\n" +
				"; semicolon comment\n" +
				"# keep this comment\n" +
				"fs.inotify.max_user_watches=524288\n" +
				"vm.swappiness=10\n"

			first, _ := renderSysctlConf(existing, linuxSysctlWatches.key, map[string]string{
				linuxSysctlSwappiness.key: "60",
			})
			Expect(first).To(Equal(expected))

			second, _ := renderSysctlConf(first, linuxSysctlWatches.key, map[string]string{
				linuxSysctlSwappiness.key: "60",
			})
			Expect(second).To(Equal(first))
		})
	})

	Describe("configure command on Linux", func() {
		var recorder *sdktest.Recorder

		BeforeEach(func() {
			if runtime.GOOS == "windows" {
				Skip("Linux sudo elevation exec specs run on Unix")
			}
			recorder = sdktest.NewRecorder(GinkgoT(), "install", "sysctl")
		})

		It("elevates both persist and live write in order when non-root", func() {
			writeProcFile(procRoot, "fs/inotify/max_user_watches", "8192\n")
			writeProcFile(procRoot, "vm/swappiness", "60\n")

			resp, err := runSystemCommand(plugin, "configure", map[string]any{"apply": true})
			Expect(err).NotTo(HaveOccurred())

			watchesRes, ok := resp.ResultFor("file-watcher-limit")
			Expect(ok).To(BeTrue())
			Expect(watchesRes.Status).To(Equal(sdk.StatusInstalled))

			swapRes, ok := resp.ResultFor("swappiness")
			Expect(ok).To(BeTrue())
			Expect(swapRes.Status).To(Equal(sdk.StatusInstalled))

			installCalls := recorder.Calls("install")
			Expect(installCalls).To(HaveLen(2))
			for _, call := range installCalls {
				Expect(call.ElevationRequested).To(BeTrue())
				Expect(call.Args).To(HaveLen(5))
				Expect(call.Args[:3]).To(Equal([]string{"-D", "-m", "0644"}))
				Expect(call.Args[4]).To(Equal(confPath))
				_, statErr := os.Stat(call.Args[3])
				Expect(os.IsNotExist(statErr)).To(BeTrue(), "temp file should be removed after install")
			}

			sysctlCalls := recorder.Calls("sysctl")
			Expect(sysctlCalls).To(Equal([]sdktest.Call{
				{Args: []string{"-w", "fs.inotify.max_user_watches=524288"}, ElevationRequested: true},
				{Args: []string{"-w", "vm.swappiness=10"}, ElevationRequested: true},
			}))

			sudoCalls := recorder.Calls("sudo")
			Expect(sudoCalls).To(HaveLen(4))
			Expect(sudoCalls[0].Args[:2]).To(Equal([]string{"--", "install"}))
			Expect(sudoCalls[1].Args).To(Equal([]string{"--", "sysctl", "-w", "fs.inotify.max_user_watches=524288"}))
			Expect(sudoCalls[2].Args[:2]).To(Equal([]string{"--", "install"}))
			Expect(sudoCalls[3].Args).To(Equal([]string{"--", "sysctl", "-w", "vm.swappiness=10"}))
		})

		It("applies only watches when live swappiness is already 10", func() {
			writeProcFile(procRoot, "fs/inotify/max_user_watches", "8192\n")
			writeProcFile(procRoot, "vm/swappiness", "10\n")

			resp, err := runSystemCommand(plugin, "configure", map[string]any{"apply": true})
			Expect(err).NotTo(HaveOccurred())

			watchesRes, ok := resp.ResultFor("file-watcher-limit")
			Expect(ok).To(BeTrue())
			Expect(watchesRes.Status).To(Equal(sdk.StatusInstalled))

			swapRes, ok := resp.ResultFor("swappiness")
			Expect(ok).To(BeTrue())
			Expect(swapRes.Status).To(Equal(sdk.StatusAlreadyInstalled))

			Expect(recorder.Calls("install")).To(HaveLen(1))
			Expect(recorder.Calls("install")[0].ElevationRequested).To(BeTrue())
			Expect(recorder.Calls("sysctl")).To(Equal([]sdktest.Call{
				{Args: []string{"-w", "fs.inotify.max_user_watches=524288"}, ElevationRequested: true},
			}))
		})

		It("applies a higher watcher limit the file already asks for", func() {
			writeProcFile(procRoot, "fs/inotify/max_user_watches", "8192\n")
			writeProcFile(procRoot, "vm/swappiness", "10\n")
			Expect(os.MkdirAll(filepath.Dir(confPath), 0o755)).To(Succeed())
			Expect(os.WriteFile(confPath, []byte("fs.inotify.max_user_watches=1048576\n"), 0o644)).To(Succeed())

			_, err := runSystemCommand(plugin, "configure", map[string]any{"apply": true})
			Expect(err).NotTo(HaveOccurred())
			Expect(recorder.Calls("sysctl")).To(Equal([]sdktest.Call{
				{Args: []string{"-w", "fs.inotify.max_user_watches=1048576"}, ElevationRequested: true},
			}))
		})

		It("fails without running any command when conf path is unreadable", func() {
			writeProcFile(procRoot, "fs/inotify/max_user_watches", "8192\n")
			writeProcFile(procRoot, "vm/swappiness", "60\n")
			plugin.sysctlConf = GinkgoT().TempDir()

			resp, err := runSystemCommand(plugin, "configure", map[string]any{"apply": true})
			Expect(err).To(HaveOccurred())

			watchesRes, ok := resp.ResultFor("file-watcher-limit")
			Expect(ok).To(BeTrue())
			Expect(watchesRes.Status).To(Equal(sdk.StatusFailed))
			Expect(watchesRes.Error).To(ContainSubstring("read "))

			swapRes, ok := resp.ResultFor("swappiness")
			Expect(ok).To(BeTrue())
			Expect(swapRes.Status).To(Equal(sdk.StatusFailed))
			Expect(swapRes.Error).To(ContainSubstring("read "))

			Expect(recorder.Calls("install")).To(BeEmpty())
			Expect(recorder.Calls("sysctl")).To(BeEmpty())
			Expect(recorder.Calls("sudo")).To(BeEmpty())
		})

		It("does not run sysctl and reports a failed result when install fails", func() {
			writeProcFile(procRoot, "fs/inotify/max_user_watches", "8192\n")
			writeProcFile(procRoot, "vm/swappiness", "10\n")
			recorder.Fallback("install", sdktest.Response{ExitCode: 1, Stderr: "install failed"})

			resp, err := runSystemCommand(plugin, "configure", map[string]any{"apply": true})
			Expect(err).To(HaveOccurred())

			watchesRes, ok := resp.ResultFor("file-watcher-limit")
			Expect(ok).To(BeTrue())
			Expect(watchesRes.Status).To(Equal(sdk.StatusFailed))
			Expect(watchesRes.Error).To(ContainSubstring("persist"))

			swapRes, ok := resp.ResultFor("swappiness")
			Expect(ok).To(BeTrue())
			Expect(swapRes.Status).To(Equal(sdk.StatusAlreadyInstalled))

			Expect(recorder.Calls("install")).To(HaveLen(1))
			Expect(recorder.Calls("sysctl")).To(BeEmpty())
		})

		It("runs nothing on dry run", func() {
			writeProcFile(procRoot, "fs/inotify/max_user_watches", "8192\n")
			writeProcFile(procRoot, "vm/swappiness", "60\n")

			req := sdktest.NewRequest("configure").
				Settings(map[string]any{"apply": true}).
				DryRun(true).
				Build()
			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())

			watchesRes, ok := resp.ResultFor("file-watcher-limit")
			Expect(ok).To(BeTrue())
			Expect(watchesRes.Status).To(Equal(sdk.StatusPlanned))

			swapRes, ok := resp.ResultFor("swappiness")
			Expect(ok).To(BeTrue())
			Expect(swapRes.Status).To(Equal(sdk.StatusPlanned))

			Expect(recorder.Calls("install")).To(BeEmpty())
			Expect(recorder.Calls("sysctl")).To(BeEmpty())
			Expect(recorder.Calls("sudo")).To(BeEmpty())
		})
	})
})
