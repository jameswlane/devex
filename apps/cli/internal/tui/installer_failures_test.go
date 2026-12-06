package tui

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gopkg.in/yaml.v3"
)

var _ = Describe("Installer failure reporting", func() {
	It("returns each failed app while continuing to install successful apps", func(ctx SpecContext) {
		repo := &MockRepository{}
		installer := NewStreamingInstaller(nil, repo, ctx, config.CrossPlatformSettings{})
		DeferCleanup(installer.cancel)
		installer.performanceAnalyzer = nil
		okCmd, failCmd := "true", "false"
		if runtime.GOOS == "windows" {
			okCmd, failCmd = "cmd /c exit 0", "cmd /c exit 1"
		}
		apps := []types.CrossPlatformApp{
			{Name: "first-failure", Install: []types.InstallOption{{Provider: "generic", Config: map[string]any{"options": map[string]any{"command": failCmd}}}}},
			{Name: "success", Install: []types.InstallOption{{Provider: "generic", Config: map[string]any{"options": map[string]any{"command": okCmd}}}}},
			{Name: "second-failure", Install: []types.InstallOption{{Provider: "generic", Config: map[string]any{"options": map[string]any{"command": failCmd}}}}},
		}
		err := installer.InstallApps(ctx, apps, config.CrossPlatformSettings{})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("first-failure: installation failed"))
		Expect(err.Error()).To(ContainSubstring("second-failure: installation failed"))
		installed, err := repo.GetApps()
		Expect(err).NotTo(HaveOccurred())
		Expect(installed).To(Equal([]string{"success"}))
	})

	It("rejects a method without a plugin before any pre-install hook runs (#813)", func(ctx SpecContext) {
		marker := filepath.Join(GinkgoT().TempDir(), "hook-ran")
		installer := NewStreamingInstaller(nil, &MockRepository{}, ctx, config.CrossPlatformSettings{})
		DeferCleanup(installer.cancel)
		installer.performanceAnalyzer = nil
		app := types.CrossPlatformApp{Name: "lazydocker", Install: []types.InstallOption{{
			Provider: "asdf",
			Config:   map[string]any{"packages": []string{"lazydocker", "latest"}},
			Hooks:    types.Hooks{PreInstall: []types.InstallCommand{{Shell: "echo > " + marker}}},
		}}}
		Expect(installer.InstallApp(ctx, app, config.CrossPlatformSettings{})).To(MatchError(ContainSubstring("install method 'asdf' is not supported")))
		Expect(marker).NotTo(BeAnExistingFile())
	})

	It("warns about optional post-install failures and still registers the installed package", func(ctx SpecContext) {
		testhelper.SetProfileEnv(GinkgoT(), GinkgoT().TempDir())
		GinkgoT().Setenv("XDG_STATE_HOME", GinkgoT().TempDir())
		Expect(log.InitFileLogger(false)).To(Succeed())
		DeferCleanup(func() { Expect(log.Close()).To(Succeed()); log.InitTestLogger() })
		repo := &MockRepository{}
		installer := NewStreamingInstaller(nil, repo, ctx, config.CrossPlatformSettings{})
		DeferCleanup(installer.cancel)
		installer.performanceAnalyzer = nil
		okCmd := "true"
		if runtime.GOOS == "windows" {
			okCmd = "cmd /c exit 0"
		}
		app := types.CrossPlatformApp{Name: "fd-find", Install: []types.InstallOption{{
			Provider: "generic",
			Config:   map[string]any{"options": map[string]any{"command": okCmd}},
			Hooks:    types.Hooks{PostInstall: []types.InstallCommand{{Shell: "false"}}},
		}}}
		Expect(installer.InstallApp(ctx, app, config.CrossPlatformSettings{})).To(Succeed())
		installed, err := repo.GetApps()
		Expect(err).NotTo(HaveOccurred())
		Expect(installed).To(ContainElement("fd-find"))
		content, err := os.ReadFile(log.GetLogFile())
		Expect(err).NotTo(HaveOccurred())
		Expect(string(content)).To(ContainSubstring("Optional post-install step for fd-find failed"))
		Expect(string(content)).To(ContainSubstring("WARN"))
	})

	It("creates and preserves the fd link with spaces in HOME and the executable path", func(ctx SpecContext) {
		if runtime.GOOS != "linux" {
			Skip("runs the Linux post-install hook, which uses GNU ln -T")
		}
		_, source, _, ok := runtime.Caller(0)
		Expect(ok).To(BeTrue())
		content, err := os.ReadFile(filepath.Join(filepath.Dir(source), "../../config/applications/development/fd-find.yaml"))
		Expect(err).NotTo(HaveOccurred())
		var app types.CrossPlatformApp
		Expect(yaml.Unmarshal(content, &app)).To(Succeed())
		home := filepath.Join(GinkgoT().TempDir(), "home with spaces")
		bin := filepath.Join(GinkgoT().TempDir(), "bin with spaces")
		Expect(os.MkdirAll(bin, 0755)).To(Succeed())
		target := filepath.Join(bin, "fdfind")
		Expect(os.WriteFile(target, []byte("#!/bin/sh\nexit 0\n"), 0755)).To(Succeed())
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		var postInstall []types.InstallCommand
		for _, opt := range app.Install {
			if opt.Provider == "apt" {
				postInstall = app.ResolvedOption(opt).Hooks.PostInstall
				break
			}
		}
		Expect(postInstall).NotTo(BeEmpty())
		runHooks := func() {
			for _, hook := range postInstall {
				output, err := exec.CommandContext(ctx, "sh", "-c", hook.Shell).CombinedOutput()
				Expect(err).NotTo(HaveOccurred(), string(output))
			}
		}
		runHooks()
		link := filepath.Join(home, ".local/bin/fd")
		actual, err := os.Readlink(link)
		Expect(err).NotTo(HaveOccurred())
		Expect(actual).To(Equal(target))
		before, err := os.Lstat(link)
		Expect(err).NotTo(HaveOccurred())
		runHooks()
		after, err := os.Lstat(link)
		Expect(err).NotTo(HaveOccurred())
		Expect(os.SameFile(before, after)).To(BeTrue(), "an already-correct link should not be replaced")
	})

	It("preserves structured argument boundaries via ShellPackageArguments for streaming package managers", func(ctx SpecContext) {
		if runtime.GOOS == "windows" {
			Skip("uses POSIX shell script stub")
		}
		binDir := GinkgoT().TempDir()
		argsLog := filepath.Join(binDir, "brew-args.txt")
		brewStub := "#!/bin/sh\nfor arg in \"$@\"; do printf '%s\\n' \"$arg\" >> '" + argsLog + "'; done\n"
		Expect(os.WriteFile(filepath.Join(binDir, "brew"), []byte(brewStub), 0o755)).To(Succeed()) //nolint:gosec // test executable
		GinkgoT().Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

		installer := NewStreamingInstaller(nil, &MockRepository{}, ctx, config.CrossPlatformSettings{})
		DeferCleanup(installer.cancel)
		installer.performanceAnalyzer = nil

		opt := types.InstallOption{
			Provider: "brew",
			Config: map[string]any{
				"packages": []string{"my formula"},
				"options":  map[string]any{"flags": []string{"--cask"}},
			},
		}
		app := types.CrossPlatformApp{Name: "my-app", Install: []types.InstallOption{opt}}
		Expect(installer.executeInstallCommand(ctx, app, &opt)).To(Succeed())

		data, err := os.ReadFile(argsLog)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).To(Equal("install\n--cask\nmy formula\n"))
	})
})
