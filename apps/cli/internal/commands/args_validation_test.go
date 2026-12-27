package commands_test

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/commands"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
)

var _ = Describe("Command argument validation", func() {
	It("sets an explicit Args validator on every runnable command", func() {
		root := commands.NewRootCmd("test", mocks.NewMockRepository(), config.CrossPlatformSettings{})
		root.InitDefaultHelpCmd()

		// devex uninstall and devex rollback get their Args rules in separate
		// changes; drop this skip list once those land.
		skipped := map[string]bool{
			"devex uninstall": true,
			"devex rollback":  true,
		}

		var missing []string
		var walk func(cmd *cobra.Command)
		walk = func(cmd *cobra.Command) {
			if cmd.Runnable() && cmd.Args == nil && !skipped[cmd.CommandPath()] {
				missing = append(missing, cmd.CommandPath())
			}
			for _, sub := range cmd.Commands() {
				walk(sub)
			}
		}
		walk(root)
		slices.Sort(missing)

		Expect(missing).To(BeEmpty(), "runnable commands with nil Args:\n%s", strings.Join(missing, "\n"))
	})

	Describe("rejecting extra arguments without side effects", func() {
		var home string
		var settings config.CrossPlatformSettings

		BeforeEach(func() {
			viper.Reset()
			DeferCleanup(viper.Reset)
			home = GinkgoT().TempDir()
			testhelper.SetProfileEnv(GinkgoT(), home)
			for _, key := range []string{"DEVEX_CONFIG", "DEVEX_TEAM_CONFIG_DIR"} {
				GinkgoT().Setenv(key, "")
			}
			GinkgoT().Setenv("DEVEX_SKIP_PLUGIN_DOWNLOAD", "true")
			GinkgoT().Setenv("DEVEX_OFFLINE", "true")
			settings = config.CrossPlatformSettings{HomeDir: home}
		})

		DescribeTable("rejects stray positional arguments",
			func(args []string, wantErr, absentRelPath string) {
				var out bytes.Buffer
				cmd := commands.NewRootCmd("test", mocks.NewMockRepository(), settings)
				cmd.SetOut(&out)
				cmd.SetErr(&out)
				cmd.SetArgs(args)

				err := cmd.Execute()
				Expect(err).To(MatchError(ContainSubstring(wantErr)))

				if absentRelPath != "" {
					_, statErr := os.Stat(filepath.Join(home, filepath.FromSlash(absentRelPath)))
					Expect(os.IsNotExist(statErr)).To(BeTrue(), "expected %s not to be created", absentRelPath)
				}
			},
			Entry("config team init with extra arg creates no team dir",
				[]string{"config", "team", "init", "extra"}, `unknown command "extra" for "devex config team init"`, ".config/devex/team"),
			Entry("config backup create with extra arg creates no backups dir",
				[]string{"config", "backup", "create", "--no-tui", "Before reinit"}, `unknown command "Before reinit" for "devex config backup create"`, ".config/devex/backups"),
			Entry("status with extra arg",
				[]string{"status", "git"}, `unknown command "git" for "devex status"`, ""),
			Entry("setup with extra arg",
				[]string{"setup", "--dry-run", "full-stack"}, `unknown command "full-stack" for "devex setup"`, ""),
			Entry("list with two args",
				[]string{"list", "installed", "extra"}, "accepts at most 1 arg(s)", ""),
			Entry("config backup compare with three args",
				[]string{"config", "backup", "compare", "b1", "b2", "b3"}, "accepts at most 2 arg(s)", ""),
			Entry("cache stats with extra arg",
				[]string{"cache", "stats", "extra"}, `unknown command "extra" for "devex cache stats"`, ""),
		)
	})
})
