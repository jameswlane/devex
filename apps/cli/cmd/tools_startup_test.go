package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/utils"
	"github.com/jameswlane/devex/apps/cli/internal/winprereq"
)

var _ = Describe("Tools a command needs before it starts", func() {
	const (
		none    = "none"
		git     = "git"
		all     = "all"
		preview = "git, also for a preview"
	)
	DescribeTable("lists them per command", func(want string, args ...string) {
		use := resolveStartupRoute(args).toolUse()
		switch want {
		case none:
			Expect(use.tools).To(BeEmpty())
		case all:
			Expect(use.tools).To(Equal(utils.RequiredDependencies))
		default:
			Expect(use.tools).To(Equal(utils.GitDependency))
		}
		Expect(use.inPreview).To(Equal(want == preview))
	},
		Entry(nil, all, "setup"),
		Entry(nil, all, "install", "ripgrep"),
		Entry(nil, all, "upgrade"),
		Entry(nil, all, "maintain", "--template", "databases"),
		Entry(nil, all, "runs", "resume", "1"),
		Entry(nil, all, "rollback", "--app", "redis"),
		Entry(nil, all, "mcp", "serve", "--allow-mutations"),
		Entry(nil, git, "update"),
		Entry(nil, git, "template", "custom", "install", "t", "--git", "https://example.com/t"),
		Entry(nil, git, "plugin", "run", "tool-git", "setup"),
		Entry(nil, preview, "dotfiles", "sync"),
		Entry(nil, preview, "config", "team", "sync"),
		Entry(nil, preview, "agent", "skills", "add", "tstack"),
		Entry(nil, preview, "agent", "skills", "update"),
		Entry(nil, none),
		Entry(nil, none, "--version"),
		Entry(nil, none, "help", "install"),
		Entry(nil, none, "install", "--help"),
		Entry(nil, none, "completion", "bash"),
		Entry(nil, none, "__complete", "install", ""),
		Entry(nil, none, "install", "--bogus"),
		Entry(nil, none, "status"),
		Entry(nil, none, "status", "--format", "json"),
		Entry(nil, none, "list", "available"),
		Entry(nil, none, "init", "--profile", "minimal"),
		Entry(nil, none, "add", "git"),
		Entry(nil, none, "remove", "git"),
		Entry(nil, none, "uninstall", "git"),
		Entry(nil, none, "undo"),
		Entry(nil, none, "config", "show"),
		Entry(nil, none, "config", "team", "status"),
		Entry(nil, none, "rollback", "--list"),
		Entry(nil, none, "self-update"),
		Entry(nil, none, "template", "custom", "install", "--local", "dir"),
		Entry(nil, none, "dotfiles", "status"),
		Entry(nil, none, "agent", "skills", "list"),
		Entry(nil, none, "mcp", "serve"),
		Entry(nil, none, "plugin", "list"),
		Entry(nil, none, "plugin", "run", "package-manager-apt", "install", "tool-git"),
		Entry(nil, none, "plugin", "run", "tool-git", "setup", "--dry-run"),
	)
})

var _ = It("installs Git with the tool of this platform, and names it to the organization policy", func() {
	switch runtime.GOOS {
	case "darwin":
		Expect(gitProvider()).To(BeAssignableToTypeOf(&utils.MacGit{}))
		Expect(gitApplication().Install[0].Provider).To(Equal("xcode-select"))
	case "windows":
		Expect(gitProvider()).To(BeAssignableToTypeOf(&winprereq.Git{}))
		Expect(gitApplication().Install[0].Provider).To(Equal("winget"))
	default:
		Expect(gitProvider()).To(BeNil())
	}
})

var _ = Describe("Startup without Git", func() {
	run := func(ctx context.Context, args ...string) (stdout, stderr string, home string, err error) {
		GinkgoHelper()
		home = GinkgoT().TempDir()
		cmd := exec.CommandContext(ctx, CLIBinary(), args...)
		cmd.Env = append(append(os.Environ(), testhelper.ProfileEnv(home)...),
			"PATH="+GinkgoT().TempDir(), "CI=true", "DEVEX_OFFLINE=true", "DEVEX_NO_UPDATE_CHECK=1")
		var errOut []byte
		out, err := cmd.Output()
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			errOut = exit.Stderr
		}
		return string(out), string(errOut), home, err
	}

	DescribeTable("runs commands that don't need it", func(ctx SpecContext, args ...string) {
		stdout, stderr, _, err := run(ctx, args...)
		Expect(err).NotTo(HaveOccurred(), "%s%s", stdout, stderr)
	},
		Entry("status", "status"),
		Entry("list", "list", "installed"),
		Entry("init", "init", "--profile", "minimal"),
		Entry("config show", "config", "show"),
		Entry("profile list", "profile", "list"),
		Entry("the next steps", "--log-level", "error"),
	)

	It("says in a dry run that a real one would stop, and writes no state", func(ctx SpecContext) {
		if runtime.GOOS != "linux" {
			Skip("macOS and Windows find Git outside PATH too; the specs of their providers cover it")
		}
		stdout, stderr, home, err := run(ctx, "install", "ripgrep", "--dry-run")
		Expect(err).NotTo(HaveOccurred(), "%s%s", stdout, stderr)
		Expect(stdout).To(ContainSubstring("A real run would stop here: missing dependency: git"))
		Expect(filepath.Join(home, ".local", "state", "devex", "datastore.db")).NotTo(BeAnExistingFile())
	})

	It("stops a real install before it writes state, and names the command in JSON output too", func(ctx SpecContext) {
		if runtime.GOOS != "linux" {
			Skip("macOS and Windows find Git outside PATH too; the specs of their providers cover it")
		}
		_, stderr, home, err := run(ctx, "install", "git")
		Expect(err).To(HaveOccurred())
		Expect(stderr).To(ContainSubstring("missing dependency: git (command: git); install git"))
		Expect(filepath.Join(home, ".local", "state", "devex", "datastore.db")).NotTo(BeAnExistingFile())

		stdout, _, _, err := run(ctx, "rollback", "--run", "1", "--format", "json")
		Expect(err).To(HaveOccurred())
		var reply struct {
			Error struct{ Category, Message string }
		}
		Expect(json.Unmarshal([]byte(stdout), &reply)).To(Succeed(), stdout)
		Expect(reply.Error.Category).To(Equal("unavailable"))
		Expect(reply.Error.Message).To(ContainSubstring("install git"))
	})
})

// fakeGitProvider records what startup asks of it.
type fakeGitProvider struct {
	ready    bool
	installs int
	attended bool
}

func (f *fakeGitProvider) Check(context.Context) utils.GitStatus {
	if f.ready {
		return utils.GitStatus{Path: "/fake/git"}
	}
	return utils.GitStatus{Reason: "git is missing", Install: "install it", Fix: "run 'install-it'"}
}

func (f *fakeGitProvider) Install(_ context.Context, _ io.Writer, attended bool) error {
	f.installs++
	f.attended, f.ready = attended, true
	return nil
}

var _ = Describe("Installing Git at startup", func() {
	var (
		provider *fakeGitProvider
		home     string
		terminal bool
	)
	use := toolUse{tools: utils.GitDependency}

	BeforeEach(func() {
		provider, terminal = &fakeGitProvider{}, false
		home = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		for _, name := range []string{"CI", "GITHUB_ACTIONS", "GITLAB_CI", "DEVEX_INSTALL_GIT", "DEVEX_NONINTERACTIVE", "DEVEX_NON_INTERACTIVE", "DEVEX_DRY_RUN", "DEVEX_OFFLINE", "DEVEX_CONFIG"} {
			GinkgoT().Setenv(name, "")
		}
		GinkgoT().Setenv("TERM", "xterm-256color")
		originalProvider, originalTerminal, originalOut, originalErr := gitProvider, hasTerminal, os.Stdout, os.Stderr
		gitProvider = func() utils.GitProvider { return provider }
		hasTerminal = func() bool { return terminal }
		DeferCleanup(func() {
			gitProvider, hasTerminal, os.Stdout, os.Stderr = originalProvider, originalTerminal, originalOut, originalErr
			log.InitTestLogger()
		})
	})

	// check runs the startup check with answer on stdin and returns its output.
	check := func(answer string, args ...string) (string, error) {
		GinkgoHelper()
		output, err := os.Create(filepath.Join(GinkgoT().TempDir(), "output"))
		Expect(err).NotTo(HaveOccurred())
		input, writer, err := os.Pipe()
		Expect(err).NotTo(HaveOccurred())
		_, err = writer.WriteString(answer)
		Expect(err).NotTo(HaveOccurred())
		Expect(writer.Close()).To(Succeed())
		originalIn, originalOut, originalErr := os.Stdin, os.Stdout, os.Stderr
		os.Stdin, os.Stdout, os.Stderr = input, output, output
		checkErr := newToolCheck(args, use).run(context.Background())
		os.Stdin, os.Stdout, os.Stderr = originalIn, originalOut, originalErr
		Expect(input.Close()).To(Succeed())
		Expect(output.Close()).To(Succeed())
		text, err := os.ReadFile(output.Name())
		Expect(err).NotTo(HaveOccurred())
		return string(text), checkErr
	}

	It("asks on a terminal and installs after yes", func() {
		terminal = true
		output, err := check("y\n", "install", "x")
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(SatisfyAll(ContainSubstring("Continue? [y/N]: "), ContainSubstring("Git is ready: /fake/git")))
		Expect(provider.attended).To(BeTrue())
	})

	DescribeTable("never installs without consent", func(answer string, onTerminal bool, env string, args ...string) {
		terminal = onTerminal
		if env != "" {
			GinkgoT().Setenv(env, "1")
		}
		output, err := check(answer, args...)
		Expect(err).To(MatchError(ContainSubstring("run 'install-it'")))
		Expect(provider.installs).To(BeZero())
		if answer == "y\n" {
			Expect(output).To(BeEmpty(), "it may not ask")
		}
	},
		Entry("no answer", "", true, "", "install", "x"),
		Entry("the default answer", "\n", true, "", "install", "x"),
		Entry("piped input", "y\n", false, "", "install", "x"),
		Entry("--non-interactive", "y\n", true, "", "install", "x", "--non-interactive"),
		Entry("DEVEX_NONINTERACTIVE", "y\n", true, "DEVEX_NONINTERACTIVE", "install", "x"),
		Entry("CI", "y\n", true, "CI", "install", "x"),
		Entry("the MCP server", "y\n", true, "", "mcp", "serve", "--allow-mutations"),
		Entry("JSON output", "y\n", true, "", "rollback", "--run", "1", "--format", "json"),
		Entry("--install-git=false over the environment", "", false, "DEVEX_INSTALL_GIT", "install", "x", "--install-git=false"),
	)

	It("reads consent and no prompts from the config file", func() {
		terminal = true
		file := filepath.Join(home, "config.yaml")
		Expect(os.WriteFile(file, []byte("non-interactive: true\n"), 0o600)).To(Succeed())
		_, err := check("y\n", "--config", file, "install", "x")
		Expect(err).To(HaveOccurred())
		Expect(os.WriteFile(file, []byte("non-interactive: true\ninstall-git: true\n"), 0o600)).To(Succeed())
		_, err = check("", "--config", file, "install", "x")
		Expect(err).NotTo(HaveOccurred())
		Expect(provider.installs).To(Equal(1))
		Expect(provider.attended).To(BeFalse())
	})

	It("installs unattended with --install-git, but not in a dry run", func() {
		output, err := check("", "install", "x", "--install-git", "--dry-run")
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(ContainSubstring("Would install it, allowed by --install-git."))
		Expect(provider.installs).To(BeZero())
		_, err = check("", "install", "x", "--install-git")
		Expect(err).NotTo(HaveOccurred())
		Expect(provider.installs).To(Equal(1))
	})

	DescribeTable("downloads nothing with --offline", func(env string, args ...string) {
		GinkgoT().Setenv("DEVEX_OFFLINE", env)
		_, err := check("", append([]string{"install", "x", "--install-git"}, args...)...)
		Expect(err).To(MatchError(SatisfyAll(ContainSubstring("--offline"), ContainSubstring("run 'install-it'"))))
		Expect(provider.installs).To(BeZero())
	},
		Entry("from the flag", "", "--offline"),
		Entry("from the environment", "1"),
	)

	DescribeTable("follows the organization policy", func(policy, want string) {
		dir := filepath.Join(home, "team")
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", dir)
		Expect(os.MkdirAll(dir, 0o750)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(dir, "policy.yaml"), []byte(policy), 0o600)).To(Succeed())
		_, err := check("", "install", "x", "--install-git")
		Expect(err).To(MatchError(ContainSubstring(want)))
		Expect(provider.installs).To(BeZero())
	},
		Entry("that denies git", "version: \"1\"\napplications:\n  deny: [git]\n", "applications.deny"),
		Entry("that can't be read", "version: [\n", "policy"),
	)

	It("is needed by bare devex only when it starts the first setup", func() {
		repo := &trackedApps{}
		Expect(startsFirstSetup(nil, repo)).To(BeFalse(), "no terminal")
		terminal = true
		Expect(startsFirstSetup(nil, repo)).To(BeTrue())
		Expect(startsFirstSetup([]string{"--non-interactive"}, repo)).To(BeFalse())
		Expect(startsFirstSetup([]string{"--version"}, repo)).To(BeFalse())
		Expect(startsFirstSetup([]string{"status"}, repo)).To(BeFalse())
		repo.apps = []types.AppConfig{{}}
		Expect(startsFirstSetup(nil, repo)).To(BeFalse(), "an environment DevEx already manages")
	})
})

// trackedApps is a repository that only lists applications.
type trackedApps struct {
	types.Repository
	apps []types.AppConfig
}

func (t *trackedApps) ListApps() ([]types.AppConfig, error) { return slices.Clone(t.apps), nil }
