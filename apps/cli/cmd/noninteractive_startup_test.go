package main_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	devex "github.com/jameswlane/devex/apps/cli/cmd"
)

// promptingEnv is an isolated environment in which DevEx asks questions, also
// when the suite itself runs in CI. Its configuration tree is dataConfig(home).
func promptingEnv(home string, extra ...string) []string {
	_, env := isolatedGoRunEnv(home)
	kept := make([]string, 0, len(env)+len(extra)+3)
	for _, kv := range env {
		key, _, _ := strings.Cut(kv, "=")
		switch key {
		case "CI", "GITHUB_ACTIONS", "GITLAB_CI", "DEVEX_NONINTERACTIVE", "DEVEX_NON_INTERACTIVE", "TERM":
			continue
		}
		kept = append(kept, kv)
	}
	return append(append(kept, "TERM=xterm-256color", "DEVEX_SKIP_PLUGIN_DOWNLOAD=true", "DEVEX_DATA_DIR="+filepath.Join(home, "data")), extra...)
}

func dataConfig(home string) string { return filepath.Join(home, "data", "config") }

var _ = Describe("Non-interactive commands with stdin left open (#1404)", func() {
	var home, configTree string

	BeforeEach(func() {
		home = GinkgoT().TempDir()
		configTree = dataConfig(home)
	})

	// run fails the spec when the command waits for the input that never comes.
	run := func(ctx context.Context, env []string, args ...string) (string, error) {
		GinkgoHelper()
		reader, writer, err := os.Pipe()
		Expect(err).NotTo(HaveOccurred())
		defer func() { _ = reader.Close(); _ = writer.Close() }()
		boundedCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(boundedCtx, devex.CLIBinary(), args...)
		cmd.Env = env
		cmd.Stdin = reader
		output, err := cmd.CombinedOutput()
		Expect(boundedCtx.Err()).NotTo(HaveOccurred(), "devex waited for input:\n%s", output)
		return string(output), err
	}

	DescribeTable("init fails before writing a configuration and names the flag to pass",
		func(ctx SpecContext, extraEnv []string, args ...string) {
			output, err := run(ctx, promptingEnv(home, extraEnv...), args...)
			Expect(err).To(HaveOccurred())
			Expect(output).To(ContainSubstring("--profile minimal"))
			Expect(output).NotTo(ContainSubstring("Configuration Wizard"))
			Expect(configTree).NotTo(BeADirectory())
		},
		Entry("--non-interactive", nil, "init", "--non-interactive"),
		Entry("DEVEX_NONINTERACTIVE=1", []string{"DEVEX_NONINTERACTIVE=1"}, "init"),
		Entry("--interactive=false", nil, "init", "--interactive=false"),
		Entry("--templates --non-interactive", nil, "init", "--templates", "--non-interactive"),
		Entry("--templates with DEVEX_NONINTERACTIVE=1", []string{"DEVEX_NONINTERACTIVE=1"}, "init", "--templates"),
		Entry("--templates --interactive=false", nil, "init", "--templates", "--interactive=false"),
		Entry("the custom profile", nil, "init", "--profile", "custom", "--non-interactive"),
	)

	It("still initializes from a profile, then refuses confirmations instead of waiting", func(ctx SpecContext) {
		env := promptingEnv(home, "DEVEX_NONINTERACTIVE=1")
		output, err := run(ctx, env, "init", "--profile", "minimal")
		Expect(err).NotTo(HaveOccurred(), output)
		Expect(filepath.Join(configTree, "devex.yaml")).To(BeAnExistingFile())

		for _, args := range [][]string{
			{"undo"},
			{"config", "undo", "last"},
			{"cache", "clear"},
			{"config", "version", "rollback", "1.0.0"},
			{"config", "backup", "delete", "any"},
		} {
			output, err := run(ctx, env, args...)
			Expect(err).To(HaveOccurred(), "%v:\n%s", args, output)
			Expect(output).To(ContainSubstring("confirmation required; pass --force"), "%v", args)
		}
	})

	It("doesn't ask for a missing template input", func(ctx SpecContext) {
		output, err := run(ctx, promptingEnv(home, "DEVEX_NONINTERACTIVE=1"), "template", "plan", "databases", "--answer", "databases=mysql")
		Expect(err).To(HaveOccurred())
		Expect(output).To(ContainSubstring("required input 'mysql_password' is missing in non-interactive mode"))
	})

	It("writes nothing when input ends before every question is answered", func(ctx SpecContext) {
		cmd := exec.CommandContext(ctx, devex.CLIBinary(), "init")
		cmd.Env = promptingEnv(home)
		cmd.Stdin = strings.NewReader("4\n")
		output, err := cmd.CombinedOutput()
		Expect(err).To(HaveOccurred())
		Expect(string(output)).To(ContainSubstring("--profile minimal"))
		Expect(configTree).NotTo(BeADirectory())
	})
})
