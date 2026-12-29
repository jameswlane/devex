package agentapply_test

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/agentapply"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
)

var _ = Describe("agentapply helpers", func() {
	It("adds existing user-scope binary directories to PATH once", func() {
		home := GinkgoT().TempDir()
		localBin := filepath.Join(home, ".local", "bin")
		Expect(os.MkdirAll(localBin, 0o750)).To(Succeed())
		GinkgoT().Setenv("PATH", "/usr/bin")
		GinkgoT().Setenv("MISE_DATA_DIR", "")
		GinkgoT().Setenv("XDG_DATA_HOME", "")
		GinkgoT().Setenv("LOCALAPPDATA", filepath.Join(home, "AppData", "Local"))

		agentapply.EnsureUserBinDirsOnPath(home)
		agentapply.EnsureUserBinDirsOnPath(home)

		entries := filepath.SplitList(os.Getenv("PATH"))
		Expect(entries).To(Equal([]string{"/usr/bin", localBin}))
		Expect(strings.Contains(os.Getenv("PATH"), "shims")).To(BeFalse())
	})

	It("adds OpenCode's install directory and mise shims under XDG_DATA_HOME", func() {
		home := GinkgoT().TempDir()
		dataHome := filepath.Join(home, "data")
		openCodeBin := filepath.Join(home, ".opencode", "bin")
		shims := filepath.Join(dataHome, "mise", "shims")
		Expect(os.MkdirAll(openCodeBin, 0o750)).To(Succeed())
		Expect(os.MkdirAll(shims, 0o750)).To(Succeed())
		GinkgoT().Setenv("PATH", "/usr/bin")
		GinkgoT().Setenv("MISE_DATA_DIR", "")
		GinkgoT().Setenv("XDG_DATA_HOME", dataHome)

		agentapply.EnsureUserBinDirsOnPath(home)

		Expect(filepath.SplitList(os.Getenv("PATH"))).To(Equal([]string{"/usr/bin", openCodeBin, shims}))
	})

	It("looks for mise and pnpm in the invoking user's home when sudo sets root's XDG_DATA_HOME", func() {
		if runtime.GOOS != "linux" {
			Skip("the default data folder below is Linux's")
		}
		rootHome, aliceHome := GinkgoT().TempDir(), GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), rootHome)
		DeferCleanup(testhelper.FakeSudo(rootHome, aliceHome, "alice", 4242, 4242))
		GinkgoT().Setenv("XDG_DATA_HOME", filepath.Join(rootHome, ".local", "share"))
		GinkgoT().Setenv("MISE_DATA_DIR", "")
		GinkgoT().Setenv("PNPM_HOME", "")
		GinkgoT().Setenv("PATH", "/usr/bin")
		for _, home := range []string{rootHome, aliceHome} {
			Expect(os.MkdirAll(filepath.Join(home, ".local", "share", "mise", "shims"), 0o750)).To(Succeed())
			Expect(os.MkdirAll(filepath.Join(home, ".local", "share", "pnpm", "bin"), 0o750)).To(Succeed())
		}

		agentapply.EnsureUserBinDirsOnPath(aliceHome)
		agentapply.EnsurePNPMBinOnPath(nil)

		data := filepath.Join(aliceHome, ".local", "share")
		Expect(filepath.SplitList(os.Getenv("PATH"))).To(Equal([]string{
			"/usr/bin", filepath.Join(data, "mise", "shims"), filepath.Join(data, "pnpm", "bin"), filepath.Join(data, "pnpm"),
		}))
	})

	It("prefers MISE_DATA_DIR for mise shims", func() {
		home := GinkgoT().TempDir()
		miseData := filepath.Join(home, "custom-mise")
		Expect(os.MkdirAll(filepath.Join(miseData, "shims"), 0o750)).To(Succeed())
		GinkgoT().Setenv("PATH", "/usr/bin")
		GinkgoT().Setenv("MISE_DATA_DIR", miseData)
		GinkgoT().Setenv("XDG_DATA_HOME", filepath.Join(home, "data"))

		agentapply.EnsureUserBinDirsOnPath(home)

		Expect(filepath.SplitList(os.Getenv("PATH"))).To(Equal([]string{"/usr/bin", filepath.Join(miseData, "shims")}))
	})

	It("adds pnpm's global bin directory from the configured global_dir", func() {
		home := GinkgoT().TempDir()
		pnpmHome := filepath.Join(home, "pnpm-global")
		pnpmBin := filepath.Join(pnpmHome, "bin")
		Expect(os.MkdirAll(pnpmBin, 0o750)).To(Succeed())
		envHome := filepath.Join(home, "env-pnpm")
		Expect(os.MkdirAll(filepath.Join(envHome, "bin"), 0o750)).To(Succeed())
		GinkgoT().Setenv("PATH", "/usr/bin")
		GinkgoT().Setenv("HOME", home)
		GinkgoT().Setenv("USERPROFILE", home)
		GinkgoT().Setenv("PNPM_HOME", envHome)
		plugins := map[string]map[string]any{agentapply.PNPMPluginName: {"global_dir": "~/pnpm-global"}}

		agentapply.EnsurePNPMBinOnPath(plugins)
		agentapply.EnsurePNPMBinOnPath(plugins)

		Expect(filepath.SplitList(os.Getenv("PATH"))).To(Equal([]string{"/usr/bin", pnpmBin, pnpmHome}))
	})

	It("falls back to PNPM_HOME and skips missing directories", func() {
		home := GinkgoT().TempDir()
		envHome := filepath.Join(home, "env-pnpm")
		Expect(os.MkdirAll(filepath.Join(envHome, "bin"), 0o750)).To(Succeed())
		GinkgoT().Setenv("PATH", "/usr/bin")
		GinkgoT().Setenv("PNPM_HOME", envHome)
		disabled := map[string]map[string]any{agentapply.PNPMPluginName: {"enabled": false, "global_dir": filepath.Join(home, "missing")}}

		agentapply.EnsurePNPMBinOnPath(disabled)

		Expect(filepath.SplitList(os.Getenv("PATH"))).To(Equal([]string{"/usr/bin", filepath.Join(envHome, "bin"), envHome}))
	})

	It("resolves pnpm's home like the pnpm plugin", func() {
		env := func(values map[string]string) func(string) string {
			return func(key string) string { return values[key] }
		}
		none := env(nil)
		Expect(agentapply.PNPMHomeDir("linux", env(map[string]string{"PNPM_HOME": "/p"}), "/home/u", "~/g")).To(Equal(filepath.Join("/home/u", "g")))
		Expect(agentapply.PNPMHomeDir("linux", env(map[string]string{"PNPM_HOME": "/p"}), "/home/u", "")).To(Equal("/p"))
		Expect(agentapply.PNPMHomeDir("linux", env(map[string]string{"XDG_DATA_HOME": "/xdg"}), "/home/u", "")).To(Equal(filepath.Join("/xdg", "pnpm")))
		Expect(agentapply.PNPMHomeDir("linux", none, "/home/u", "")).To(Equal(filepath.Join("/home/u", ".local", "share", "pnpm")))
		Expect(agentapply.PNPMHomeDir("darwin", none, "/home/u", "")).To(Equal(filepath.Join("/home/u", "Library", "pnpm")))
		Expect(agentapply.PNPMHomeDir("windows", env(map[string]string{"LOCALAPPDATA": "/appdata"}), "/home/u", "")).To(Equal(filepath.Join("/appdata", "pnpm")))
		Expect(agentapply.PNPMGlobalDirSetting(nil)).To(BeEmpty())
	})

	It("resolves the mise data directory per platform", func() {
		env := func(values map[string]string) func(string) string {
			return func(key string) string { return values[key] }
		}
		Expect(agentapply.MiseDataDir("windows", env(map[string]string{"LOCALAPPDATA": "/appdata"}), "/home/u")).To(Equal(filepath.Join("/appdata", "mise")))
		Expect(agentapply.MiseDataDir("linux", env(map[string]string{"LOCALAPPDATA": "/appdata"}), "/home/u")).To(Equal(filepath.Join("/home/u", ".local", "share", "mise")))
		Expect(agentapply.MiseDataDir("windows", env(map[string]string{"XDG_DATA_HOME": "/xdg", "LOCALAPPDATA": "/appdata"}), "/home/u")).To(Equal(filepath.Join("/xdg", "mise")))
		Expect(agentapply.MiseDataDir("windows", env(map[string]string{"MISE_DATA_DIR": "/m", "XDG_DATA_HOME": "/xdg"}), "/home/u")).To(Equal("/m"))
	})

	It("reports the agents tool-agents skipped", func() {
		out := "configured: codex\nskipped (not installed): claude\n"
		Expect(agentapply.SkippedAgents(out)).To(Equal([]string{"skipped (not installed): claude"}))
		Expect(agentapply.SkippedAgents("configured: codex\n")).To(BeEmpty())
	})
})
