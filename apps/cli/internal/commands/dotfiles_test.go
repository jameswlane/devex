package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/dotfiles"
	"github.com/jameswlane/devex/apps/cli/internal/homeowner"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
)

func removeGitRepoDir(dir string) {
	// GinkgoT().TempDir() registers os.RemoveAll directly, which can fail on
	// Windows when git leaves read-only objects or brief sharing locks. Make
	// everything writable and retry removal before TempDir's cleanup runs.
	for attempt := 0; attempt < 10; attempt++ {
		_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				_ = os.Chmod(path, 0o700)
			} else {
				_ = os.Chmod(path, 0o600)
			}
			return nil
		})
		if err := os.RemoveAll(dir); err == nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}

var _ = Describe("Dotfiles commands", func() {
	var (
		home, repo          string
		output, diagnostics bytes.Buffer
	)
	git := func(args ...string) string {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		command := exec.CommandContext(ctx, "git", append([]string{"-C", repo, "-c", "core.autocrlf=false", "-c", "core.fsmonitor=false", "-c", "gc.auto=0", "-c", "user.email=t@example.com", "-c", "user.name=t"}, args...)...)
		out, err := command.CombinedOutput()
		Expect(err).NotTo(HaveOccurred(), string(out))
		return strings.TrimSpace(string(out))
	}
	write := func(path, content string) {
		Expect(os.MkdirAll(filepath.Dir(path), 0o700)).To(Succeed())
		Expect(os.WriteFile(path, []byte(content), 0o600)).To(Succeed())
	}
	read := func(path string) string {
		data, err := os.ReadFile(path)
		Expect(err).NotTo(HaveOccurred())
		return string(data)
	}
	backups := func(pattern string) []string {
		matches, err := filepath.Glob(filepath.Join(home, pattern))
		Expect(err).NotTo(HaveOccurred())
		return matches
	}
	execute := func(args ...string) error {
		viper.Reset()
		output.Reset()
		diagnostics.Reset()
		cmd := NewDotfilesCmd(mocks.NewMockRepository(), config.CrossPlatformSettings{HomeDir: home})
		cmd.SetOut(&output)
		cmd.SetErr(&diagnostics)
		cmd.SetIn(strings.NewReader("n\n"))
		cmd.SetArgs(args)
		return cmd.ExecuteContext(context.Background())
	}

	BeforeEach(func() {
		if _, err := exec.LookPath("git"); err != nil {
			Skip("git is required")
		}
		DeferCleanup(viper.Reset)
		home = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv("GIT_CONFIG_NOSYSTEM", "1")
		GinkgoT().Setenv("GIT_CONFIG_GLOBAL", filepath.Join(GinkgoT().TempDir(), "gitconfig"))
		GinkgoT().Setenv("CI", "true")
		for _, key := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME", "DEVEX_CONFIG_DIR", "DEVEX_DATA_DIR", "DEVEX_STATE_DIR", "DEVEX_CACHE_DIR", "DEVEX_DOTFILES_REPOSITORY", "DEVEX_DOTFILES_REF"} {
			GinkgoT().Setenv(key, "")
		}
		repo = GinkgoT().TempDir()
		DeferCleanup(func() { removeGitRepoDir(repo) })
		git("init", "--quiet", "--initial-branch", "main")
		write(filepath.Join(repo, "zsh", ".zshrc"), "export EDITOR=vim\n")
		write(filepath.Join(repo, "gitconfig"), "[user]\n\tname = Me\n")
		write(filepath.Join(repo, "devex-dotfiles.yaml"), "files:\n  - source: zsh/.zshrc\n    destination: ~/.zshrc\n  - source: gitconfig\n    destination: ~/.config/git/config\n")
		git("add", ".")
		git("commit", "--quiet", "-m", "v1")
		write(filepath.Join(home, ".zshrc"), "my own zshrc\n")
	})

	It("previews with --dry-run without changing anything", func() {
		Expect(execute("sync", "--repo", repo, "--dry-run")).To(Succeed())
		Expect(diagnostics.String()).To(ContainSubstring("Back up " + filepath.Join(home, ".zshrc")))
		Expect(read(filepath.Join(home, ".zshrc"))).To(Equal("my own zshrc\n"))
		Expect(filepath.Join(home, ".config")).NotTo(BeADirectory())
		Expect(filepath.Join(home, ".local")).NotTo(BeADirectory())
	})

	It("requires --yes without a terminal", func() {
		Expect(execute("sync", "--repo", repo)).To(MatchError(ContainSubstring("--yes")))
		Expect(read(filepath.Join(home, ".zshrc"))).To(Equal("my own zshrc\n"))
	})

	It("deploys, backs up the differing file, and changes nothing on a second run", func() {
		Expect(execute("sync", "--repo", repo, "--yes")).To(Succeed())
		Expect(output.String()).To(ContainSubstring("Deployed 2 file(s)"))
		Expect(read(filepath.Join(home, ".zshrc"))).To(Equal("export EDITOR=vim\n"))
		Expect(read(filepath.Join(home, ".config", "git", "config"))).To(ContainSubstring("name = Me"))
		Expect(backups(".zshrc.*.devex-bak")).To(HaveLen(1))

		Expect(execute("sync", "--repo", repo, "--yes")).To(Succeed())
		Expect(output.String()).To(ContainSubstring("up to date"))
		Expect(backups(".zshrc.*.devex-bak")).To(HaveLen(1))
	})

	It("updates its own earlier copy without a new backup and keeps the original backup for rollback", func() {
		Expect(execute("sync", "--repo", repo, "--yes")).To(Succeed())
		write(filepath.Join(repo, "zsh", ".zshrc"), "export EDITOR=nvim\n")
		git("commit", "--quiet", "-am", "v2")

		Expect(execute("sync", "--repo", repo, "--yes")).To(Succeed())
		Expect(diagnostics.String()).To(ContainSubstring("replacing DevEx's earlier copy"))
		Expect(read(filepath.Join(home, ".zshrc"))).To(Equal("export EDITOR=nvim\n"))
		Expect(backups(".zshrc.*.devex-bak")).To(HaveLen(1))

		Expect(execute("rollback", "--yes")).To(Succeed())
		Expect(read(filepath.Join(home, ".zshrc"))).To(Equal("my own zshrc\n"))
		Expect(filepath.Join(home, ".config", "git", "config")).NotTo(BeAnExistingFile())
		Expect(backups(".zshrc.*.devex-bak")).To(BeEmpty())
	})

	It("backs up a deployed file the user changed before replacing it", func() {
		Expect(execute("sync", "--repo", repo, "--yes")).To(Succeed())
		write(filepath.Join(home, ".zshrc"), "edited locally\n")
		write(filepath.Join(repo, "zsh", ".zshrc"), "export EDITOR=nvim\n")
		git("commit", "--quiet", "-am", "v2")

		Expect(execute("sync", "--repo", repo, "--yes")).To(Succeed())
		Expect(backups(".zshrc.*.devex-bak")).To(HaveLen(2))
	})

	It("keeps files changed since deployment when rolling back", func() {
		Expect(execute("sync", "--repo", repo, "--yes")).To(Succeed())
		write(filepath.Join(home, ".config", "git", "config"), "edited\n")

		Expect(execute("rollback", "--dry-run")).To(Succeed())
		Expect(diagnostics.String()).To(ContainSubstring("Keep " + filepath.Join(home, ".config", "git", "config")))
		Expect(read(filepath.Join(home, ".zshrc"))).To(Equal("export EDITOR=vim\n"))

		Expect(execute("rollback", "--yes")).To(Succeed())
		Expect(read(filepath.Join(home, ".zshrc"))).To(Equal("my own zshrc\n"))
		Expect(read(filepath.Join(home, ".config", "git", "config"))).To(Equal("edited\n"))

		Expect(execute("status", "--format", "json")).To(Succeed())
		var status struct {
			Files []DotfileStatus `json:"files"`
		}
		Expect(json.Unmarshal(output.Bytes(), &status)).To(Succeed())
		Expect(status.Files).To(ConsistOf(SatisfyAll(HaveField("Destination", filepath.Join(home, ".config", "git", "config")), HaveField("State", "modified"))))
	})

	It("deploys a specific tag", func() {
		git("tag", "v1")
		write(filepath.Join(repo, "zsh", ".zshrc"), "export EDITOR=nano\n")
		git("commit", "--quiet", "-am", "v2")

		Expect(execute("sync", "--repo", repo, "--ref", "v1", "--yes")).To(Succeed())
		Expect(read(filepath.Join(home, ".zshrc"))).To(Equal("export EDITOR=vim\n"))
		Expect(execute("status")).To(Succeed())
		Expect(output.String()).To(ContainSubstring("Ref: v1"))
	})

	It("reads the repository from the environment", func() {
		GinkgoT().Setenv("DEVEX_DOTFILES_REPOSITORY", repo)
		Expect(execute("sync", "--dry-run")).To(Succeed())
		Expect(diagnostics.String()).To(ContainSubstring("Plan for commit"))
	})

	It("reports a missing ref without changing anything", func() {
		Expect(execute("sync", "--repo", repo, "--ref", "no-such-branch", "--yes")).To(MatchError(ContainSubstring("no-such-branch")))
		Expect(read(filepath.Join(home, ".zshrc"))).To(Equal("my own zshrc\n"))
	})

	It("refuses repository URLs with credentials before fetching", func() {
		Expect(execute("sync", "--repo", "https://me:token@example.invalid/d.git", "--yes")).To(MatchError(ContainSubstring("must not contain credentials")))
		Expect(diagnostics.String()).NotTo(ContainSubstring("token"))
	})

	It("rolls back only files it deployed when a destination already matched", func() {
		write(filepath.Join(home, ".zshrc"), "export EDITOR=vim\n")

		Expect(execute("sync", "--repo", repo, "--yes")).To(Succeed())
		Expect(output.String()).To(ContainSubstring("Deployed 1 file(s)"))
		Expect(execute("status", "--format", "json")).To(Succeed())
		var status struct {
			Files []DotfileStatus `json:"files"`
		}
		Expect(json.Unmarshal(output.Bytes(), &status)).To(Succeed())
		Expect(status.Files).To(ConsistOf(HaveField("Destination", filepath.Join(home, ".config", "git", "config"))))

		Expect(execute("rollback", "--yes")).To(Succeed())
		Expect(read(filepath.Join(home, ".zshrc"))).To(Equal("export EDITOR=vim\n"))
		Expect(filepath.Join(home, ".config", "git", "config")).NotTo(BeAnExistingFile())
	})

	DescribeTable("refuses destinations that reach DevEx's own directories through a symlinked parent",
		func(kind string) {
			dirs := devexpaths.ForHome(home)
			var protected string
			switch kind {
			case "config":
				protected = dirs.Config
			case "data":
				protected = dirs.Data
			case "state":
				protected = dirs.State
			case "cache":
				protected = dirs.Cache
			}
			dir, err := filepath.Rel(home, protected)
			Expect(err).NotTo(HaveOccurred())
			write(filepath.Join(protected, "config.yaml"), "mine\n")
			Expect(testhelper.Symlink(dir, filepath.Join(home, "alias"))).To(Succeed())
			write(filepath.Join(repo, "devex-dotfiles.yaml"), "files:\n  - source: gitconfig\n    destination: ~/alias/config.yaml\n")
			git("commit", "--quiet", "-am", "alias")

			Expect(execute("sync", "--repo", repo, "--yes")).To(MatchError(ContainSubstring("nothing changed")))
			Expect(diagnostics.String()).To(ContainSubstring("inside DevEx's own directory"))
			Expect(read(filepath.Join(protected, "config.yaml"))).To(Equal("mine\n"))
			Expect(backups(filepath.Join(dir, "*.devex-bak"))).To(BeEmpty())
			Expect(filepath.Join(dirs.State, "dotfiles.json")).NotTo(BeAnExistingFile())
			Expect(filepath.Join(dirs.State, "config-files")).NotTo(BeADirectory())
		},
		Entry("configuration", "config"),
		Entry("data", "data"),
		Entry("state", "state"),
		Entry("cache", "cache"),
	)

	It("reports when nothing has been synced", func() {
		Expect(execute("status")).To(Succeed())
		Expect(output.String()).To(ContainSubstring("No dotfiles have been synced"))
		Expect(execute("rollback", "--yes")).To(Succeed())
		Expect(output.String()).To(ContainSubstring("No deployed dotfiles"))
	})

	It("syncs, reports status, and rolls back ~/ destinations in the invoking user's home under sudo (#1355)", func() {
		if runtime.GOOS == "windows" {
			Skip("Unix sudo elevation does not apply on Windows")
		}
		rootHome := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), rootHome)

		targetUID := os.Geteuid() + 100
		targetGID := os.Getegid() + 100
		unelevated := sdk.NewPrivilegeResolver
		DeferCleanup(testhelper.FakeSudo(rootHome, home, "alice", targetUID, targetGID))
		elevated := sdk.NewPrivilegeResolver

		// Stand in for the child process that fetches as alice.
		DeferCleanup(testhelper.FakePrivilegeAdapterInstall(func(ctx context.Context, plan sdk.ExecutionPlan, streams sdk.OperationIO) error {
			Expect(plan.SwitchUser).To(BeTrue())
			sdk.NewPrivilegeResolver = unelevated
			defer func() { sdk.NewPrivilegeResolver = elevated }()
			handled, err := dotfiles.RunFetchHelper(ctx, plan.Args, streams.Stdin, streams.Stdout, streams.Stderr)
			Expect(handled).To(BeTrue())
			return err
		}))

		var chowned []string
		DeferCleanup(homeowner.SetChownForTest(func(file *os.File, path string, uid, gid int) error {
			Expect(file).NotTo(BeNil())
			Expect(uid).To(Equal(targetUID))
			Expect(gid).To(Equal(targetGID))
			chowned = append(chowned, path)
			return nil
		}))

		Expect(execute("sync", "--repo", repo, "--yes")).To(Succeed())
		Expect(output.String()).To(ContainSubstring("Deployed 2 file(s)"))
		Expect(read(filepath.Join(home, ".zshrc"))).To(Equal("export EDITOR=vim\n"))
		Expect(read(filepath.Join(home, ".config", "git", "config"))).To(Equal("[user]\n\tname = Me\n"))
		Expect(os.ReadDir(rootHome)).To(BeEmpty())

		Expect(chowned).To(ContainElements(
			filepath.Join(home, ".config"),
			filepath.Join(home, ".config", "git"),
		))
		Expect(chowned).To(ContainElement(HavePrefix(filepath.Join(home, ".zshrc."))))
		Expect(chowned).To(ContainElement(HavePrefix(filepath.Join(home, ".config", "git", "config."))))

		Expect(execute("status", "--format", "json")).To(Succeed())
		var status struct {
			Files []DotfileStatus `json:"files"`
		}
		Expect(json.Unmarshal(output.Bytes(), &status)).To(Succeed())
		Expect(status.Files).To(HaveLen(2))

		Expect(execute("rollback", "--yes")).To(Succeed())
		Expect(read(filepath.Join(home, ".zshrc"))).To(Equal("my own zshrc\n"))
		Expect(filepath.Join(home, ".config", "git", "config")).NotTo(BeAnExistingFile())
		Expect(os.ReadDir(rootHome)).To(BeEmpty())
	})
})
