package commands

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"
)

var _ = Describe("Bare root command", func() {
	var repo *mocks.MockRepository
	var output bytes.Buffer
	var options rootOptions
	var calls int

	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		for _, key := range []string{"CI", "GITHUB_ACTIONS", "GITLAB_CI", "DEVEX_NONINTERACTIVE", "DEVEX_NON_INTERACTIVE", "TERM", "DEVEX_CONFIG"} {
			GinkgoT().Setenv(key, "")
		}
		testhelper.SetProfileEnv(GinkgoT(), GinkgoT().TempDir())
		repo = mocks.NewMockRepository()
		output.Reset()
		calls = 0
		options = rootOptions{
			runSetup:    func(*cobra.Command, []string) error { calls++; return nil },
			hasTerminal: func(*cobra.Command) bool { return true },
		}
	})

	run := func() error {
		cmd := newRootCmd("test", repo, config.CrossPlatformSettings{}, options)
		cmd.SetOut(&output)
		cmd.SetErr(&output)
		cmd.SetArgs([]string{})
		return cmd.Execute()
	}

	It("invokes setup exactly once with no args, preserves context, and returns without root bootstrap", func() {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		options.runSetup = func(cmd *cobra.Command, args []string) error {
			calls++
			Expect(cmd.Context()).To(BeIdenticalTo(ctx))
			Expect(args).To(BeEmpty())
			return nil
		}
		cmd := newRootCmd("test", repo, config.CrossPlatformSettings{}, options)
		cmd.SetOut(&output)
		cmd.SetArgs([]string{})
		preRuns := 0
		preRun := cmd.PersistentPreRunE
		cmd.PersistentPreRunE = func(cmd *cobra.Command, args []string) error {
			preRuns++
			return preRun(cmd, args)
		}
		Expect(cmd.ExecuteContext(ctx)).To(Succeed())
		Expect(calls).To(Equal(1))
		Expect(preRuns).To(Equal(1))
		Expect(devexpaths.ForHome(os.Getenv("HOME")).Plugins()).NotTo(BeADirectory())
	})

	It("propagates setup errors without retrying", func() {
		failure := errors.New("setup failed")
		options.runSetup = func(*cobra.Command, []string) error { calls++; return failure }
		Expect(run()).To(MatchError(failure))
		Expect(calls).To(Equal(1))
	})

	It("prints next steps when applications are already tracked", func() {
		Expect(repo.AddApp("git")).To(Succeed())
		Expect(run()).To(Succeed())
		Expect(calls).To(BeZero())
		Expect(output.String()).To(ContainSubstring("devex status"))
	})

	DescribeTable("prints next steps for non-interactive environments", func(key, value string) {
		GinkgoT().Setenv(key, value)
		Expect(run()).To(Succeed())
		Expect(calls).To(BeZero())
		Expect(output.String()).To(ContainSubstring("devex setup"))
	},
		Entry("CI", "CI", "true"),
		Entry("dumb terminal", "TERM", "dumb"),
		Entry("environment opt-out", "DEVEX_NONINTERACTIVE", "1"),
		Entry("conventional environment opt-out", "DEVEX_NON_INTERACTIVE", "true"),
	)

	It("honors non-interactive configuration", func() {
		viper.SetConfigType("yaml")
		Expect(viper.ReadConfig(strings.NewReader("non-interactive: true\n"))).To(Succeed())
		Expect(run()).To(Succeed())
		Expect(calls).To(BeZero())
	})

	It("does not start setup with redirected streams even when TERM suggests a terminal", func() {
		GinkgoT().Setenv("TERM", "xterm-256color")
		options.hasTerminal = nil // Exercise the real TTY check with pipes/buffers.
		Expect(run()).To(Succeed())
		Expect(calls).To(BeZero())
		Expect(output.String()).To(ContainSubstring("devex --help"))
	})

	DescribeTable("warns only for tier sections in CLI settings", func(explicit bool) {
		home, err := devexHomeDir()
		Expect(err).NotTo(HaveOccurred())
		settings := config.CrossPlatformSettings{HomeDir: home}
		file := filepath.Join(devexpaths.ForHome(home).Config, "config.yaml")
		if explicit {
			file = filepath.Join(home, "chosen.yaml")
			GinkgoT().Setenv("DEVEX_CONFIG", file)
		}
		Expect(os.MkdirAll(filepath.Dir(file), 0750)).To(Succeed())
		Expect(os.WriteFile(file, []byte("Plugins: {private: hidden-value}\ngit:\nsecurity: {}\nagents: {}\nshell: []\napplications: []\ngnome: {settings: []}\nstack: {}\nchannels: {}\nsetup: {}\n"), 0600)).To(Succeed())
		Expect(run()).To(Succeed())
		Expect(strings.Count(output.String(), "Warning:")).To(Equal(6))
		Expect(output.String()).To(ContainSubstring(file))
		Expect(output.String()).NotTo(ContainSubstring("hidden-value"))
		result, err := agentapi.ValidateConfigFiles(context.Background(), settings, nil, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Valid).To(BeTrue())
		Expect(result.Warnings).To(Equal(6))
		for _, name := range []string{"plugins.yaml", "dotfiles.yaml", "agents.yaml", "shell.yaml", filepath.Join("desktop", "gnome", "settings", "settings.yaml")} {
			Expect(output.String()).To(ContainSubstring(filepath.Join(settings.GetUserConfigDir(), name)))
		}
		Expect(output.String()).To(ContainSubstring(filepath.Join(devexpaths.ForHome(home).Config, "security.yaml")))
	}, Entry("standard file", false), Entry("explicit file", true))

	It("binds plugin flags to their environment overrides", func() {
		GinkgoT().Setenv("DEVEX_SKIP_PLUGIN_DOWNLOAD", "true")
		GinkgoT().Setenv("DEVEX_OFFLINE", "true")
		cmd := NewRootCmd("test", repo, config.CrossPlatformSettings{})
		Expect(initializeConfig(cmd)).To(Succeed())
		Expect(viper.GetBool("skip-plugin-download")).To(BeTrue())
		Expect(viper.GetBool("offline")).To(BeTrue())
	})
})

var _ = Describe("Runtime logging configuration", func() {
	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		DeferCleanup(log.InitTestLogger)
		testhelper.SetProfileEnv(GinkgoT(), GinkgoT().TempDir())
		for _, key := range []string{"DEVEX_LOG_LEVEL", "DEVEX_VERBOSE", "DEVEX_DEBUG", "DEBUG", "DEVEX_QUIET", "DEVEX_CONFIG"} {
			GinkgoT().Setenv(key, "")
		}
	})
	DescribeTable("filters logs after resolving flags, environment and config", func(args []string, env, configText, expected string) {
		var output bytes.Buffer
		log.InitDefaultLogger(&output)
		if env != "" {
			GinkgoT().Setenv("DEVEX_LOG_LEVEL", env)
		}
		cmd := NewRootCmd("test", nil, config.CrossPlatformSettings{})
		if configText != "" {
			path := filepath.Join(GinkgoT().TempDir(), "config.yaml")
			Expect(os.WriteFile(path, []byte(configText), 0600)).To(Succeed())
			args = append(args, "--config", path)
		}
		Expect(cmd.ParseFlags(args)).To(Succeed())
		Expect(initializeConfig(cmd)).To(Succeed())
		log.Debug("debug-marker")
		log.Info("info-marker")
		log.Warn("warn-marker")
		log.Error("error-marker", errors.New("action needed"))
		for _, level := range []string{"debug", "info", "warn", "error"} {
			if strings.Contains(expected, level) {
				Expect(output.String()).To(ContainSubstring(level + "-marker"))
			} else {
				Expect(output.String()).NotTo(ContainSubstring(level + "-marker"))
			}
		}
	},
		Entry("debug flag", []string{"--log-level", "debug"}, "", "", "debug info warn error"),
		Entry("default info", []string{}, "", "", "info warn error"),
		Entry("warn env overrides config", []string{}, "warn", "log-level: debug", "warn error"),
		Entry("error flag overrides env", []string{"--log-level", "error"}, "debug", "", "error"),
		Entry("config level", []string{}, "", "log-level: warn", "warn error"),
		Entry("verbose shorthand", []string{"--verbose"}, "", "", "debug info warn error"),
		Entry("explicit info beats verbose", []string{"--verbose", "--log-level", "info"}, "", "", "info warn error"),
		Entry("quiet beats debug", []string{"--quiet", "--log-level", "debug", "--verbose"}, "", "", "error"),
		Entry("quiet config", []string{}, "", "quiet: true", "error"),
	)
	DescribeTable("keeps debug environment aliases compatible", func(key string) {
		GinkgoT().Setenv(key, "true")
		var output bytes.Buffer
		log.InitDefaultLogger(&output)
		cmd := NewRootCmd("test", nil, config.CrossPlatformSettings{})
		Expect(initializeConfig(cmd)).To(Succeed())
		log.Debug("legacy-debug-marker")
		Expect(output.String()).To(ContainSubstring("legacy-debug-marker"))
	}, Entry("DEVEX_DEBUG", "DEVEX_DEBUG"), Entry("DEBUG", "DEBUG"))
	It("lets an explicit false quiet flag override the environment", func() {
		GinkgoT().Setenv("DEVEX_QUIET", "true")
		var output bytes.Buffer
		log.InitDefaultLogger(&output)
		cmd := NewRootCmd("test", nil, config.CrossPlatformSettings{})
		Expect(cmd.ParseFlags([]string{"--quiet=false"})).To(Succeed())
		Expect(initializeConfig(cmd)).To(Succeed())
		log.Info("visible-info-marker")
		Expect(output.String()).To(ContainSubstring("visible-info-marker"))
	})

	It("rejects invalid levels even with quiet", func() {
		cmd := NewRootCmd("test", nil, config.CrossPlatformSettings{})
		Expect(cmd.ParseFlags([]string{"--log-level", "trace", "--quiet"})).To(Succeed())
		Expect(initializeConfig(cmd)).To(MatchError(ContainSubstring("invalid log-level")))
	})
})

var _ = Describe("Read-only command classification", func() {
	It("routes agent subcommands through the shared inspection policy", func() {
		cmd := NewRootCmd("test", nil, config.CrossPlatformSettings{})
		for _, sub := range []string{"install-skill", "init", "sandbox", "doctor", "login"} {
			agentSub, _, err := cmd.Find([]string{"agent", sub})
			Expect(err).NotTo(HaveOccurred())
			Expect(agentSub.Name()).To(Equal(sub))
			Expect(readAPICommand(agentSub)).To(BeTrue(), "expected readAPICommand true for agent %s", sub)
		}
	})
})

var _ = Describe("Root platform support help", func() {
	DescribeTable("labels support without starting setup or creating plugin state", func(args []string) {
		viper.Reset()
		DeferCleanup(viper.Reset)
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		var output, diagnostics bytes.Buffer
		cmd := newRootCmd("test", mocks.NewMockRepository(), config.CrossPlatformSettings{}, rootOptions{
			runSetup: func(*cobra.Command, []string) error {
				Fail("help must not start setup")
				return nil
			},
		})
		cmd.SetOut(&output)
		cmd.SetErr(&diagnostics)
		cmd.SetArgs(args)
		Expect(cmd.Execute()).To(Succeed())
		Expect(output.String()).To(ContainSubstring("Stable: APT (Debian/Ubuntu)"))
		Expect(output.String()).To(ContainSubstring("Experimental: DNF (Fedora/RHEL), Pacman (Arch), Flatpak, Snap, Homebrew"))
		Expect(output.String()).To(ContainSubstring("winget, Chocolatey\n"))
		Expect(output.String()).To(ContainSubstring("Planned (no plugin): Scoop\n"))
		Expect(output.String()).To(ContainSubstring("https://docs.devex.sh/platforms"))
		Expect(diagnostics.String()).To(BeEmpty())
		Expect(devexpaths.ForHome(home).Plugins()).NotTo(BeADirectory())
	},
		Entry("help flag", []string{"--help"}),
		Entry("help command", []string{"help"}),
	)
})

var _ = Describe("Root flag validation before config load", func() {
	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		testhelper.SetProfileEnv(GinkgoT(), GinkgoT().TempDir())
		malformed := filepath.Join(GinkgoT().TempDir(), "config.yaml")
		Expect(os.WriteFile(malformed, []byte(":\n\tinvalid: [yaml\n"), 0600)).To(Succeed())
		GinkgoT().Setenv("DEVEX_CONFIG", malformed)
	})

	DescribeTable("reports flag validation errors before loading configuration",
		func(args []string, wantErr string) {
			var output bytes.Buffer
			cmd := NewRootCmd("test", mocks.NewMockRepository(), config.CrossPlatformSettings{})
			cmd.SetOut(&output)
			cmd.SetErr(&output)
			cmd.SetArgs(args)
			Expect(cmd.Execute()).To(MatchError(ContainSubstring(wantErr)))
		},
		Entry("mutually exclusive flags on self-update",
			[]string{"self-update", "--rollback", "--check"},
			"if any flags in the group [rollback check] are set none of the others can be"),
		Entry("missing required flag on template custom update",
			[]string{"template", "custom", "update", "foo"},
			`required flag(s) "version" not set`),
	)
})

var _ = Describe("Command group unknown subcommand rejection", func() {
	It("makes every command group runnable and rejects unknown subcommands with suggestions", func() {
		root := NewRootCmd("test", mocks.NewMockRepository(), config.CrossPlatformSettings{})
		var walk func(cmd *cobra.Command)
		walk = func(cmd *cobra.Command) {
			for _, sub := range cmd.Commands() {
				if sub.HasSubCommands() && sub.Name() != "detect" {
					Expect(sub.Runnable()).To(BeTrue(), "command group %q must be runnable so Cobra validates arguments", sub.CommandPath())
					err := sub.ValidateArgs([]string{"bogus"})
					Expect(err).To(MatchError(ContainSubstring(`unknown command "bogus" for "`+sub.CommandPath()+`"`)), "command group %q", sub.CommandPath())
				}
				walk(sub)
			}
		}
		walk(root)

		configCmd, _, err := root.Find([]string{"config"})
		Expect(err).NotTo(HaveOccurred())
		err = configCmd.ValidateArgs([]string{"shwo"})
		Expect(err).To(MatchError(And(
			ContainSubstring(`unknown command "shwo" for "devex config"`),
			ContainSubstring("Did you mean this?"),
			ContainSubstring("show"),
		)))
	})
})

var _ = Describe("Standard config.yaml self-referencing config key", func() {
	var cfgPath string
	var settings config.CrossPlatformSettings

	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		for _, key := range []string{"DEVEX_CONFIG", "DEVEX_CONFIG_DIR", "XDG_CONFIG_HOME"} {
			GinkgoT().Setenv(key, "")
		}
		cfgDir := devexpaths.ForHome(home).Config
		Expect(os.MkdirAll(cfgDir, 0o755)).To(Succeed())
		cfgPath = filepath.Join(cfgDir, "config.yaml")
		Expect(os.WriteFile(cfgPath, []byte(fmt.Sprintf("config: %q\n", cfgPath)), 0o600)).To(Succeed())
		settings = config.CrossPlatformSettings{
			Terminal: config.TerminalApplicationsConfig{
				Utilities: []types.CrossPlatformApp{{Name: "git", Default: true, Category: "Utilities"}},
			},
		}
	})

	It("ignores a self-referencing config key when loaded from the standard location", func() {
		cmd := NewRootCmd("test", mocks.NewMockRepository(), settings)
		Expect(cmd.ParseFlags(nil)).To(Succeed())
		Expect(initializeConfig(cmd)).To(Succeed())
		Expect(viper.ConfigFileUsed()).To(Equal(cfgPath))

		apps, _, err := agentapi.SelectRequestedApplications(context.Background(), settings, agentapi.PlanRequest{SkipChannels: true})
		Expect(err).NotTo(HaveOccurred())
		Expect(apps).To(HaveLen(1))
		Expect(apps[0].Name).To(Equal("git"))
	})

	DescribeTable("still rejects the same file when explicitly chosen", func(useEnv bool) {
		var args []string
		if useEnv {
			GinkgoT().Setenv("DEVEX_CONFIG", cfgPath)
		} else {
			args = []string{"--config", cfgPath}
		}
		cmd := NewRootCmd("test", mocks.NewMockRepository(), settings)
		Expect(cmd.ParseFlags(args)).To(Succeed())
		Expect(initializeConfig(cmd)).To(Succeed())

		_, _, err := agentapi.SelectRequestedApplications(context.Background(), settings, agentapi.PlanRequest{SkipChannels: true})
		Expect(err).To(MatchError(ContainSubstring("no applications list")))
	},
		Entry("via --config flag", false),
		Entry("via DEVEX_CONFIG env", true),
	)

	It("preserves a config key naming a different file", func() {
		otherPath := filepath.Join(GinkgoT().TempDir(), "setup.yaml")
		Expect(os.WriteFile(cfgPath, []byte(fmt.Sprintf("config: %q\n", otherPath)), 0o600)).To(Succeed())

		cmd := NewRootCmd("test", mocks.NewMockRepository(), settings)
		Expect(cmd.ParseFlags(nil)).To(Succeed())
		Expect(initializeConfig(cmd)).To(Succeed())
		Expect(viper.ConfigFileUsed()).To(Equal(cfgPath))
		Expect(viper.GetString("config")).To(Equal(otherPath))
	})
})

var _ = Describe("Working directory config isolation (#1298)", func() {
	var workDir string
	var home string

	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		home = GinkgoT().TempDir()
		workDir = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		for _, key := range []string{"DEVEX_CONFIG", "DEVEX_LOG_LEVEL", "DEVEX_VERBOSE", "DEVEX_DEBUG", "DEBUG"} {
			GinkgoT().Setenv(key, "")
		}
		GinkgoT().Chdir(workDir)
	})

	DescribeTable("ignores unrelated config files in the working directory",
		func(fileName, content string) {
			Expect(os.WriteFile(filepath.Join(workDir, fileName), []byte(content), 0o600)).To(Succeed())

			cmd := NewRootCmd("test", mocks.NewMockRepository(), config.CrossPlatformSettings{HomeDir: home})
			Expect(cmd.ParseFlags(nil)).To(Succeed())
			Expect(initializeConfig(cmd)).To(Succeed())
			Expect(viper.ConfigFileUsed()).To(BeEmpty())
			Expect(viper.GetString("log-level")).To(Equal("info"))
		},
		Entry("valid config.json with invalid log-level", "config.json", `{"log-level":"loud"}`),
		Entry("malformed config.json", "config.json", "not: [valid"),
		Entry("config.yaml in working directory", "config.yaml", "log-level: debug\n"),
		Entry("malformed config.yaml in working directory", "config.yaml", "not: [valid"),
	)

	It("loads config.yaml from the working directory when passed via --config", func() {
		Expect(os.WriteFile(filepath.Join(workDir, "config.yaml"), []byte("log-level: warn\n"), 0o600)).To(Succeed())

		cmd := NewRootCmd("test", mocks.NewMockRepository(), config.CrossPlatformSettings{HomeDir: home})
		Expect(cmd.ParseFlags([]string{"--config", "./config.yaml"})).To(Succeed())
		Expect(initializeConfig(cmd)).To(Succeed())
		Expect(viper.GetString("log-level")).To(Equal("warn"))
	})

	It("loads config.yaml from the working directory when set via DEVEX_CONFIG", func() {
		Expect(os.WriteFile(filepath.Join(workDir, "config.yaml"), []byte("log-level: debug\n"), 0o600)).To(Succeed())
		GinkgoT().Setenv("DEVEX_CONFIG", "config.yaml")

		cmd := NewRootCmd("test", mocks.NewMockRepository(), config.CrossPlatformSettings{HomeDir: home})
		Expect(cmd.ParseFlags(nil)).To(Succeed())
		Expect(initializeConfig(cmd)).To(Succeed())
		Expect(viper.GetString("log-level")).To(Equal("debug"))
	})
})
