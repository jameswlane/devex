package commands_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/commands"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
)

var _ = Describe("Setup config flags", func() {
	var settings config.CrossPlatformSettings

	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)

		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		for _, key := range []string{"DEVEX_CONFIG", "DEVEX_CONFIG_DIR", "XDG_CONFIG_HOME", "DEVEX_TEAM_CONFIG_DIR", "DEVEX_APPLICATIONS", "DEVEX_SETUP_CONFIG"} {
			GinkgoT().Setenv(key, "")
		}
		GinkgoT().Setenv("DEVEX_OFFLINE", "true")
		GinkgoT().Setenv("DEVEX_DISABLE_UPDATE_CHECK", "true")

		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(types.PinCatalogArchForTesting("amd64"))
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{
			OS: "linux", Distribution: "ubuntu", Version: "24.04", Architecture: "amd64",
		}))

		base := config.CrossPlatformSettings{HomeDir: home}
		Expect(config.WriteDefaultConfig(base.GetConfigDir())).To(Succeed())
		var err error
		settings, err = config.LoadCrossPlatformSettingsContext(context.Background(), home)
		Expect(err).NotTo(HaveOccurred())
	})

	writeFile := func(contents string) string {
		path := filepath.Join(GinkgoT().TempDir(), "rig.yaml")
		Expect(os.WriteFile(path, []byte(contents), 0o600)).To(Succeed())
		return path
	}

	runRootSetup := func(args ...string) (string, error) {
		viper.Reset()
		root := commands.NewRootCmd("test", mocks.NewMockRepository(), settings)
		var buf bytes.Buffer
		root.SetIn(strings.NewReader("q"))
		root.SetOut(&buf)
		root.SetErr(&buf)
		root.SetArgs(append([]string{"setup", "--dry-run"}, args...))
		stdout, err := captureCmdStdout(root.Execute)
		return stdout + buf.String(), err
	}

	ripgrepPreview := func(out string) string {
		for _, line := range strings.Split(out, "\n") {
			if strings.Contains(line, "Would install ripgrep") {
				return strings.TrimSpace(line)
			}
		}
		return ""
	}

	It("previews the applications list of the --config file, not the default selections", func() {
		out, err := runRootSetup("--non-interactive", "--config", writeFile("applications: [ripgrep]\n"))
		Expect(err).NotTo(HaveOccurred())
		Expect(out).To(ContainSubstring("Would install ripgrep"))
		Expect(strings.Count(out, "Would install")).To(Equal(1))
		Expect(out).NotTo(ContainSubstring("Starting automated DevEx setup"))
	})

	It("reads the setup workflow from --setup-config", func() {
		_, err := runRootSetup("--non-interactive", "--setup-config", writeFile("applications: [ripgrep]\n"))
		Expect(err).To(MatchError(ContainSubstring("field applications not found in type types.SetupConfig")))
	})

	Context("in a simulated terminal", func() {
		BeforeEach(func() {
			for _, key := range []string{"CI", "GITHUB_ACTIONS", "GITLAB_CI", "DEVEX_NONINTERACTIVE", "DEVEX_NON_INTERACTIVE"} {
				GinkgoT().Setenv(key, "")
			}
			GinkgoT().Setenv("TERM", "xterm-256color")
		})

		It("previews the applications list without opening the wizard", func() {
			cfg := writeFile("applications: [ripgrep]\n")

			out, err := runRootSetup("--config", cfg)
			Expect(err).NotTo(HaveOccurred())
			Expect(strings.Count(out, "Would install ripgrep")).To(Equal(1))
			Expect(out).NotTo(ContainSubstring("Welcome to DevEx Setup"))

			nonInteractiveOut, err := runRootSetup("--non-interactive", "--config", cfg)
			Expect(err).NotTo(HaveOccurred())
			Expect(ripgrepPreview(out)).To(Equal(ripgrepPreview(nonInteractiveOut)))
		})

		It("rejects an applications key with no value", func() {
			_, err := runRootSetup("--config", writeFile("applications:\n"))
			Expect(err).To(MatchError(ContainSubstring(`"applications:" key with no value`)))
		})

		It("rejects --ai-agents combined with an applications list", func() {
			cfg := writeFile("applications: [ripgrep]\n")

			_, err := runRootSetup("--config", cfg, "--ai-agents", "Claude Code")
			Expect(err).To(MatchError(ContainSubstring("cannot be combined with an applications list")))
		})
	})

	It("stops a custom flow under sudo before its first step when tool-git is too old", func(ctx SpecContext) {
		if runtime.GOOS == "windows" {
			Skip("sudo and shell plugin fixtures need a POSIX host")
		}
		for _, key := range []string{"CI", "GITHUB_ACTIONS", "GITLAB_CI", "DEVEX_NONINTERACTIVE", "DEVEX_NON_INTERACTIVE"} {
			GinkgoT().Setenv(key, "")
		}
		GinkgoT().Setenv("TERM", "xterm")
		viper.Set("offline", true)
		viper.Set("setup-config", writeFile("metadata: {name: Git, version: 1.0.0}\nsteps:\n  - id: git\n    title: Git\n    type: action\n    action: {type: configure, params: {configure_git: true}}\n"))
		plugins := devexpaths.ForHome(settings.HomeDir).Plugins()
		Expect(os.MkdirAll(plugins, 0o700)).To(Succeed())
		script := "#!/bin/sh\necho '{\"name\":\"tool-git\",\"api_version\":2,\"version\":\"0.6.4\"}'\n"
		Expect(os.WriteFile(filepath.Join(plugins, "devex-plugin-tool-git"), []byte(script), 0o500)).To(Succeed())
		DeferCleanup(testhelper.FakeSudo(GinkgoT().TempDir(), settings.HomeDir, "alice", os.Geteuid()+100, os.Getegid()+100))
		DeferCleanup(commands.SetSetupHasTerminalForTest(func(*cobra.Command) bool { return true }))

		cmd := commands.NewSetupCmd(mocks.NewMockRepository(), settings)
		cmd.SetIn(strings.NewReader("q"))
		cmd.SetOut(GinkgoWriter)
		cmd.SetErr(GinkgoWriter)
		cmd.SetArgs([]string{})
		Expect(cmd.ExecuteContext(ctx)).To(MatchError(And(ContainSubstring("older than the required 0.6.5"), ContainSubstring("devex plugin update tool-git"))))
	})
})
