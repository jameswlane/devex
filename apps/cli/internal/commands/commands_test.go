package commands_test

import (
	"bytes"
	"io"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/cobra"

	"github.com/jameswlane/devex/apps/cli/internal/commands"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
)

var _ = Describe("Commands", func() {
	var cmd *cobra.Command
	var repo *mocks.MockRepository
	var settings config.CrossPlatformSettings

	BeforeEach(func() {
		log.InitTestLogger()                      // Initialize test logger to suppress all output
		repo = &mocks.MockRepository{}            // Use centralized mock repository
		settings = config.CrossPlatformSettings{} // Mock settings
	})

	_ = Describe("Install Command", func() {
		It("creates the install command without errors", func() {
			cmd := commands.NewInstallCmdWithPluginProvider(repo, settings, nil)
			Expect(cmd).ToNot(BeNil())
			Expect(cmd.Use).To(Equal("install [apps...]"))
		})
	})

	Context("System Command", func() {
		BeforeEach(func() {
			cmd = commands.NewSystemCmd(settings)
			cmd.SetOut(io.Discard) // Suppress output
			cmd.SetErr(io.Discard) // Suppress error output
		})

		It("shows help when no subcommand is provided", func() {
			cmd.SetArgs([]string{})
			err := cmd.Execute()
			Expect(err).ToNot(HaveOccurred())
		})

		It("has no subcommands since functionality moved to plugins", func() {
			subCommands := cmd.Commands()
			Expect(subCommands).To(HaveLen(0))
		})
	})

	Context("Completion Command", func() {
		BeforeEach(func() {
			cmd = commands.NewCompletionCmd()
			cmd.SetOut(io.Discard) // Suppress output
			cmd.SetErr(io.Discard) // Suppress error output
		})

		It("supports valid shells", func() {
			shells := []string{"bash", "zsh", "fish", "powershell"}
			for _, shell := range shells {
				cmd.SetArgs([]string{shell})
				err := cmd.Execute()
				Expect(err).ToNot(HaveOccurred())
			}
		})

		It("errors on invalid shell", func() {
			cmd.SetArgs([]string{"invalid-shell"})
			err := cmd.Execute()
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("invalid argument"))
		})
	})

	Context("Root Command Error Handling", func() {
		It("prints the error to stderr once when an unknown command is provided", func() {
			rootCmd := commands.NewRootCmd("test", repo, settings)
			var errBuf bytes.Buffer
			rootCmd.SetErr(&errBuf)
			rootCmd.SetOut(&errBuf)
			rootCmd.SetArgs([]string{"notacommand"})

			err := rootCmd.Execute()
			Expect(err).To(HaveOccurred())
			Expect(strings.Count(errBuf.String(), "Error:")).To(Equal(1))
			Expect(errBuf.String()).To(ContainSubstring(`unknown command "notacommand" for "devex"`))
			Expect(errBuf.String()).To(ContainSubstring("Run 'devex --help' for usage."))
		})

		DescribeTable("reports an unknown flag before a nested command as an unknown flag",
			func(args ...string) {
				rootCmd := commands.NewRootCmd("test", repo, settings)
				var errBuf bytes.Buffer
				rootCmd.SetErr(&errBuf)
				rootCmd.SetOut(&errBuf)
				rootCmd.SetArgs(args)

				err := rootCmd.Execute()
				Expect(err).To(MatchError("unknown flag: --bogus"))
				Expect(errBuf.String()).NotTo(ContainSubstring("unknown command"))
			},
			Entry("plugin run", "--bogus", "plugin", "run", "tool-stackdetector", "detect"),
			Entry("plugin info", "--bogus", "plugin", "info", "tool-stackdetector"),
			Entry("plugin list", "--bogus", "plugin", "list"),
		)
	})
})
