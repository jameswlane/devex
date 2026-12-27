package main_test

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	devex "github.com/jameswlane/devex/apps/cli/cmd"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Agent commands with a broken config.yaml", func() {
	var (
		home, configFile string
		env              []string
	)

	BeforeEach(func() {
		home = GinkgoT().TempDir()
		_, env = isolatedGoRunEnv(home)
		configDir := filepath.Join(home, "config")
		configFile = filepath.Join(configDir, "config.yaml")
		Expect(os.MkdirAll(configDir, 0o750)).To(Succeed())
		env = append(env, "DEVEX_CONFIG_DIR="+configDir, "DEVEX_STATE_DIR="+filepath.Join(home, "state"), "DEVEX_CACHE_DIR="+filepath.Join(home, "cache"), "DEVEX_DATA_DIR="+filepath.Join(home, "data"))
	})

	// run returns the real stdout and stderr: SetOut hides which one Cobra uses.
	run := func(ctx context.Context, config string, args ...string) (stdout, stderr string, err error) {
		Expect(os.WriteFile(configFile, []byte(config), 0o600)).To(Succeed())
		bounded, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(bounded, devex.CLIBinary(), args...)
		cmd.Env = env
		var out, errOut bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errOut
		err = cmd.Run()
		return out.String(), errOut.String(), err
	}

	DescribeTable("run on stdout and warn on stderr (#673, #674)",
		func(ctx SpecContext, want string, args ...string) {
			for _, broken := range []string{"foo: [unclosed\n", "log-level: bogus\n", "install-concurrency: 0\n"} {
				stdout, stderr, err := run(ctx, broken, args...)
				Expect(err).NotTo(HaveOccurred(), stderr)
				Expect(stdout).To(ContainSubstring(want))
				Expect(stderr).To(ContainSubstring("Warning: ignoring the broken DevEx configuration"))
			}
			_, stderr, _ := run(ctx, "foo: [unclosed\n", args...)
			Expect(stderr).To(ContainSubstring("config.yaml"))
		},
		Entry("sandbox", "Agent sandbox status", "agent", "sandbox"),
		Entry("doctor", "Agent Doctor", "agent", "doctor"),
		Entry("install-skill", "Would install", "agent", "install-skill", "--agent", "claude", "--scope", "user", "--dry-run"),
		Entry("skills list", "No agent skill packs installed", "agent", "skills", "list"),
	)

	It("reaches the login command", func(ctx SpecContext) {
		_, stderr, err := run(ctx, "foo: [unclosed\n", "agent", "login", "nope")
		Expect(err).To(HaveOccurred())
		Expect(stderr).To(ContainSubstring("unknown agent"))
	})

	It("still honors a readable dry-run and rejects an invalid flag", func(ctx SpecContext) {
		stdout, stderr, err := run(ctx, "dry-run: true\nlog-level: bogus\n", "agent", "install-skill", "--agent", "claude", "--scope", "user")
		Expect(err).NotTo(HaveOccurred(), stderr)
		Expect(stdout).To(ContainSubstring("Would install"))
		Expect(filepath.Join(home, ".claude")).NotTo(BeADirectory())

		_, stderr, err = run(ctx, "foo: [unclosed\n", "agent", "sandbox", "--log-level", "bogus")
		Expect(err).To(HaveOccurred())
		Expect(stderr).To(ContainSubstring("invalid log-level"))
	})

	It("stops agent commands that would write despite dry-run in the file", func(ctx SpecContext) {
		project := GinkgoT().TempDir()
		for _, broken := range []string{"dry-run: true\nfoo: [unclosed\n", "dry-run: true\nlog-level: bogus\n"} {
			for _, args := range [][]string{
				{"agent", "init", "--project-dir", project},
				{"agent", "skills", "remove", "tstack", "--agent", "claude", "--scope", "user"},
			} {
				_, stderr, err := run(ctx, broken, args...)
				Expect(err).To(HaveOccurred())
				Expect(stderr).To(Or(ContainSubstring("While parsing config"), ContainSubstring("invalid log-level")))
			}
		}
		Expect(os.ReadDir(project)).To(BeEmpty())
	})

	It("stops commands that read the configuration, with the full path", func(ctx SpecContext) {
		_, stderr, err := run(ctx, "foo: [unclosed\n", "agent", "diff")
		Expect(err).To(HaveOccurred())
		Expect(stderr).To(And(ContainSubstring("line 1"), ContainSubstring(filepath.Base(home)), ContainSubstring("config.yaml")))

		stdout, _, err := run(ctx, "foo: [unclosed\n", "platform", "--format", "json")
		Expect(err).To(HaveOccurred())
		Expect(stdout).To(And(ContainSubstring(`"category":"invalid_config"`), ContainSubstring("line 1")))

		// The MCP server shortens this path; the CLI doesn't (#1219).
		_, stderr, err = run(ctx, "applications:\n", "install", "--dry-run")
		Expect(err).To(HaveOccurred())
		Expect(stderr).To(And(ContainSubstring("key with no value"), ContainSubstring(filepath.Base(home))))
	})
})
