package shellrc_test

import (
	"context"
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	rc "github.com/jameswlane/devex/apps/cli/internal/shellrc"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	managed "github.com/jameswlane/devex/packages/plugin-sdk/shellrc"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

type fakePrivilegeAdapter struct {
	run func(context.Context, sdk.ExecutionPlan, sdk.OperationIO) error
}

func (f fakePrivilegeAdapter) Run(ctx context.Context, plan sdk.ExecutionPlan, streams sdk.OperationIO) error {
	return f.run(ctx, plan, streams)
}

func TestShellActions(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Declarative shell actions")
}

var _ = Describe("Declarative shell actions", func() {
	var home string
	BeforeEach(func() {
		originalResolver := sdk.NewPrivilegeResolver
		DeferCleanup(func() {
			sdk.NewPrivilegeResolver = originalResolver
		})
		sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
			return sdk.PrivilegeResolver{Elevated: false}
		}
		home = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv("SHELL", "/bin/bash")
	})

	It("names the current shell when Git Bash sets a Windows path", func() {
		GinkgoT().Setenv("SHELL", "C:/Program Files/Git/bin/bash.exe")
		Expect(rc.SelectedShell(context.Background())).To(Equal("bash"))
	})
	It("honors setup's selection and never creates another shell's rc", func() {
		init := map[string]string{"bash": `eval "$(zoxide init bash)"`, "zsh": `eval "$(zoxide init zsh)"`, "fish": "zoxide init fish | source"}
		ctx := rc.WithShell(context.Background(), "zsh")
		changed, err := rc.ApplyHook(ctx, types.InstallCommand{ShellInit: init, Path: []string{"/opt/nvim/bin"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(changed).To(BeTrue())
		path := filepath.Join(home, ".zshrc")
		first, err := os.ReadFile(path)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(first)).To(ContainSubstring("zoxide init zsh"))
		Expect(string(first)).To(ContainSubstring(`case ":$PATH:"`))
		changed, err = rc.ApplyHook(ctx, types.InstallCommand{ShellInit: init, Path: []string{"/opt/nvim/bin"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(changed).To(BeFalse())
		second, err := os.ReadFile(path)
		Expect(err).NotTo(HaveOccurred())
		Expect(second).To(Equal(first))
		Expect(filepath.Join(home, ".bashrc")).NotTo(BeAnExistingFile())
		Expect(filepath.Join(home, ".config/fish/config.fish")).NotTo(BeAnExistingFile())
	})
	It("derives the current shell and retains entries across different apps", func() {
		_, err := rc.ApplyHook(context.Background(), types.InstallCommand{ShellInit: map[string]string{"bash": "source ~/.tools/init"}})
		Expect(err).NotTo(HaveOccurred())
		_, err = rc.ApplyHook(context.Background(), types.InstallCommand{Path: []string{"/opt/nvim/bin", "/opt/nvim/bin"}})
		Expect(err).NotTo(HaveOccurred())
		data, err := os.ReadFile(filepath.Join(home, ".bashrc"))
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).To(ContainSubstring("source ~/.tools/init"))
		Expect(strings.Count(string(data), "export PATH=")).To(Equal(1))
	})
	It("skips existing PATH additions using equivalent home syntax", func() {
		original := []byte("export PATH=\"$HOME/.local/bin:$PATH\"\n")
		path := filepath.Join(home, ".bashrc")
		Expect(os.WriteFile(path, original, 0600)).To(Succeed())
		changed, err := rc.ApplyHook(context.Background(), types.InstallCommand{Path: []string{"~/.local/bin"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(changed).To(BeFalse())
		data, err := os.ReadFile(path)
		Expect(err).NotTo(HaveOccurred())
		Expect(data).To(Equal(original))
	})
	It("does not create an rc file for a directory already on PATH", func() {
		GinkgoT().Setenv("PATH", strings.Join([]string{"/usr/bin", "/opt/nvim/bin"}, string(os.PathListSeparator)))
		changed, err := rc.ApplyHook(context.Background(), types.InstallCommand{Path: []string{"/opt/nvim/bin"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(changed).To(BeFalse())
		Expect(filepath.Join(home, ".bashrc")).NotTo(BeAnExistingFile())
	})
	It("emits fish syntax for fish only", func() {
		_, err := rc.ApplyHook(rc.WithShell(context.Background(), "fish"), types.InstallCommand{Path: []string{"/opt/nvim/bin"}})
		Expect(err).NotTo(HaveOccurred())
		data, err := os.ReadFile(filepath.Join(home, ".config/fish/config.fish"))
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).To(ContainSubstring("if not contains --"))
		Expect(string(data)).NotTo(ContainSubstring("export PATH="))
		Expect(filepath.Join(home, ".bashrc")).NotTo(BeAnExistingFile())
	})

	Describe("previews (#1409)", func() {
		It("lists the lines a real run writes, with their file, and changes nothing", func() {
			path := filepath.Join(home, ".bashrc")
			original := []byte("export EDITOR=vi\nexport PATH=\"$HOME/.local/bin:$PATH\"\n")
			Expect(os.WriteFile(path, original, 0o600)).To(Succeed())
			init := map[string]string{"bash": "export DEMO=1", "zsh": "export DEMO=zsh"}
			dirs := []string{"~/.demo/bin", "~/.local/bin"}

			preview, err := rc.PreviewHook(context.Background(), types.InstallCommand{ShellInit: init, Path: dirs})
			Expect(err).NotTo(HaveOccurred())
			Expect(preview.Actions[0].File).To(Equal(path))
			Expect(preview.Actions).To(HaveLen(3))
			Expect(preview.Actions[0]).To(Equal(rc.Action{File: path, Entry: "export DEMO=1"}))
			Expect(preview.Actions[1]).To(And(HaveField("Dir", "~/.demo/bin"), HaveField("Present", false)))
			Expect(preview.Actions[2]).To(And(HaveField("Dir", "~/.local/bin"), HaveField("Present", true)))
			Expect(os.ReadFile(path)).To(Equal(original))
			Expect(os.ReadDir(home)).To(HaveLen(1))

			_, err = rc.ApplyHook(context.Background(), types.InstallCommand{ShellInit: init, Path: dirs})
			Expect(err).NotTo(HaveOccurred())
			_, entries, err := managed.Read(path)
			Expect(err).NotTo(HaveOccurred())
			Expect(entries).To(Equal([]string{preview.Actions[0].Entry, preview.Actions[1].Entry}))

			preview, err = rc.PreviewHook(context.Background(), types.InstallCommand{ShellInit: init, Path: dirs})
			Expect(err).NotTo(HaveOccurred())
			Expect(preview.Actions).To(HaveEach(HaveField("Present", true)))
		})

		It("marks a line the user's own setting overrides", func() {
			Expect(os.WriteFile(filepath.Join(home, ".bashrc"), []byte("export DEMO=mine\n"), 0o600)).To(Succeed())
			preview, err := rc.PreviewHook(context.Background(), types.InstallCommand{ShellInit: map[string]string{"bash": "export DEMO=1"}})
			Expect(err).NotTo(HaveOccurred())
			Expect(preview.Actions).To(Equal([]rc.Action{{File: filepath.Join(home, ".bashrc"), Entry: "export DEMO=1", Present: true}}))
		})

		It("reports the errors a real run stops at", func() {
			_, err := rc.PreviewHook(rc.WithShell(context.Background(), "tcsh"), types.InstallCommand{ShellInit: map[string]string{"bash": "x"}})
			Expect(err).To(MatchError(ContainSubstring(`unsupported or unset shell "tcsh"`)))
			_, err = rc.PreviewHook(context.Background(), types.InstallCommand{ShellInit: map[string]string{"bash": "one\ntwo"}})
			Expect(err).To(MatchError(ContainSubstring("must be single lines")))
		})
	})

	Describe("removing an application's actions", func() {
		zoxide := rc.Actions{Init: map[string][]string{"bash": {`eval "$(zoxide init bash)"`}, "fish": {"zoxide init fish | source"}}, Dirs: []string{"~/.zoxide/bin", "/opt/shared/bin"}}
		read := func(name string) string {
			data, err := os.ReadFile(filepath.Join(home, name))
			Expect(err).NotTo(HaveOccurred())
			return string(data)
		}

		It("clears every shell's file, whatever the current shell is, and restores the user's content", func(ctx SpecContext) {
			fish := filepath.Join(".config", "fish", "config.fish")
			Expect(os.MkdirAll(filepath.Join(home, ".config", "fish"), 0700)).To(Succeed())
			for file, shell := range map[string]string{".bashrc": "bash", fish: "fish"} {
				Expect(os.WriteFile(filepath.Join(home, file), []byte("# mine\n"), 0600)).To(Succeed())
				_, err := rc.ApplyHook(rc.WithShell(ctx, shell), types.InstallCommand{ShellInit: map[string]string{shell: zoxide.Init[shell][0]}, Path: zoxide.Dirs})
				Expect(err).NotTo(HaveOccurred())
			}
			GinkgoT().Setenv("SHELL", "/bin/zsh")

			removed, err := rc.RemoveActions(ctx, zoxide, rc.Actions{}, false)
			Expect(err).NotTo(HaveOccurred())
			Expect(removed).To(HaveLen(2))
			Expect(removed[0].Entries).To(HaveLen(3))
			Expect(read(".bashrc")).To(Equal("# mine\n"))
			Expect(read(fish)).To(Equal("# mine\n"))
			Expect(filepath.Join(home, ".zshrc")).NotTo(BeAnExistingFile())
		})

		It("keeps a directory another application spells differently", func(ctx SpecContext) {
			_, err := rc.ApplyHook(ctx, types.InstallCommand{Path: zoxide.Dirs})
			Expect(err).NotTo(HaveOccurred())
			keep := rc.Actions{Dirs: []string{filepath.Join(home, ".zoxide", "bin") + "/"}}
			_, err = rc.RemoveActions(ctx, zoxide, keep, false)
			Expect(err).NotTo(HaveOccurred())
			Expect(read(".bashrc")).To(ContainSubstring("$HOME/.zoxide/bin"))
			Expect(read(".bashrc")).NotTo(ContainSubstring("/opt/shared/bin"))

			// The other application's own removal finds the first one's spelling.
			_, err = rc.RemoveActions(ctx, keep, rc.Actions{}, false)
			Expect(err).NotTo(HaveOccurred())
			Expect(read(".bashrc")).To(BeEmpty())
		})
	})

	Context("when elevated", func() {
		var (
			aliceHome string
			adapter   *fakePrivilegeAdapter
			called    bool
		)

		BeforeEach(func() {
			if runtime.GOOS == "windows" {
				Skip("elevated sudo user switching is unix-only")
			}
			aliceHome = GinkgoT().TempDir()
			called = false
			originalResolver, originalAdapter := sdk.NewPrivilegeResolver, sdk.DefaultPrivilegeAdapter
			DeferCleanup(func() {
				sdk.NewPrivilegeResolver, sdk.DefaultPrivilegeAdapter = originalResolver, originalAdapter
			})
			sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
				return sdk.PrivilegeResolver{
					Elevated: true,
					CurrentUser: func() (*user.User, error) {
						return &user.User{Username: "root", Uid: "0", Gid: "0", HomeDir: home}, nil
					},
					LookupUser: func(name string) (*user.User, error) {
						Expect(name).To(Equal("alice"))
						return &user.User{Username: "alice", Uid: "1000", Gid: "1000", HomeDir: aliceHome}, nil
					},
					Getenv: func(key string) string {
						if key == "SUDO_USER" {
							return "alice"
						}
						return ""
					},
				}
			}
			adapter = &fakePrivilegeAdapter{
				run: func(ctx context.Context, plan sdk.ExecutionPlan, streams sdk.OperationIO) error {
					called = true
					Expect(plan.SwitchUser).To(BeTrue())
					Expect(plan.IntendedUser).NotTo(BeNil())
					Expect(plan.IntendedUser.Username).To(Equal("alice"))

					prevHome := os.Getenv("HOME")
					prevShell := os.Getenv("SHELL")
					defer func() {
						_ = os.Setenv("HOME", prevHome)
						_ = os.Setenv("SHELL", prevShell)
					}()
					Expect(os.Setenv("HOME", aliceHome)).To(Succeed())
					Expect(os.Setenv("SHELL", "/bin/zsh")).To(Succeed())

					handled, err := rc.RunActionsHelper(ctx, plan.Args, streams.Stdin, streams.Stdout, streams.Stderr)
					Expect(handled).To(BeTrue())
					return err
				},
			}
			sdk.DefaultPrivilegeAdapter = adapter
		})

		It("applies shell_init and path to the invoking user's login shell rc and leaves root's home untouched", func() {
			init := map[string]string{
				"bash": `eval "$(zoxide init bash)"`,
				"zsh":  `eval "$(zoxide init zsh)"`,
			}
			changed, err := rc.ApplyHook(context.Background(), types.InstallCommand{ShellInit: init, Path: []string{"/opt/nvim/bin"}})
			Expect(err).NotTo(HaveOccurred())
			Expect(changed).To(BeTrue())
			Expect(called).To(BeTrue())

			data, err := os.ReadFile(filepath.Join(aliceHome, ".zshrc"))
			Expect(err).NotTo(HaveOccurred())
			Expect(string(data)).To(ContainSubstring("zoxide init zsh"))
			Expect(string(data)).To(ContainSubstring("/opt/nvim/bin"))
			Expect(filepath.Join(aliceHome, ".bashrc")).NotTo(BeAnExistingFile())
			Expect(filepath.Join(home, ".bashrc")).NotTo(BeAnExistingFile())
			Expect(filepath.Join(home, ".zshrc")).NotTo(BeAnExistingFile())
		})

		It("previews the invoking user's startup file without creating it (#1409)", func() {
			preview, err := rc.PreviewHook(context.Background(), types.InstallCommand{ShellInit: map[string]string{"bash": "export B=1", "zsh": "export Z=1"}})
			Expect(err).NotTo(HaveOccurred())
			Expect(called).To(BeTrue())
			Expect(preview).To(Equal(rc.Preview{Shell: "zsh", Actions: []rc.Action{{File: filepath.Join(aliceHome, ".zshrc"), Entry: "export Z=1"}}}))
			Expect(preview.Actions[0].File).NotTo(BeAnExistingFile())
		})

		It("removes actions from the invoking user's files as that user", func(ctx SpecContext) {
			init := map[string]string{"zsh": `eval "$(zoxide init zsh)"`}
			_, err := rc.ApplyHook(ctx, types.InstallCommand{ShellInit: init, Path: []string{"/opt/nvim/bin"}})
			Expect(err).NotTo(HaveOccurred())
			called = false
			removed, err := rc.RemoveActions(ctx, rc.Actions{Init: map[string][]string{"zsh": {init["zsh"]}}, Dirs: []string{"/opt/nvim/bin"}}, rc.Actions{Dirs: []string{"/opt/nvim/bin"}}, false)
			Expect(err).NotTo(HaveOccurred())
			Expect(called).To(BeTrue())
			Expect(removed).To(Equal([]rc.Removed{{Shell: "zsh", Path: filepath.Join(aliceHome, ".zshrc"), Entries: []string{init["zsh"]}}}))
			data, err := os.ReadFile(filepath.Join(aliceHome, ".zshrc"))
			Expect(err).NotTo(HaveOccurred())
			Expect(string(data)).To(And(ContainSubstring("/opt/nvim/bin"), Not(ContainSubstring("zoxide"))))
		})

		It("honors an explicit WithShell choice over the invoking user's login shell", func() {
			init := map[string]string{
				"bash": `eval "$(zoxide init bash)"`,
				"zsh":  `eval "$(zoxide init zsh)"`,
				"fish": "zoxide init fish | source",
			}
			changed, err := rc.ApplyHook(rc.WithShell(context.Background(), "fish"), types.InstallCommand{ShellInit: init, Path: []string{"/opt/nvim/bin"}})
			Expect(err).NotTo(HaveOccurred())
			Expect(changed).To(BeTrue())
			Expect(called).To(BeTrue())

			data, err := os.ReadFile(filepath.Join(aliceHome, ".config", "fish", "config.fish"))
			Expect(err).NotTo(HaveOccurred())
			Expect(string(data)).To(ContainSubstring("zoxide init fish | source"))
			Expect(string(data)).To(ContainSubstring("if not contains --"))
			Expect(filepath.Join(aliceHome, ".zshrc")).NotTo(BeAnExistingFile())
			Expect(filepath.Join(home, ".bashrc")).NotTo(BeAnExistingFile())
			Expect(filepath.Join(home, ".config", "fish", "config.fish")).NotTo(BeAnExistingFile())
		})

		It("returns child failures with the child's stderr message", func() {
			childErr := errors.New("exit status 1")
			adapter.run = func(_ context.Context, plan sdk.ExecutionPlan, streams sdk.OperationIO) error {
				Expect(plan.SwitchUser).To(BeTrue())
				_, _ = streams.Stderr.Write([]byte("cannot write rc file: permission denied\n"))
				return childErr
			}

			changed, err := rc.ApplyHook(context.Background(), types.InstallCommand{ShellInit: map[string]string{"zsh": "eval init"}})
			Expect(changed).To(BeFalse())
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("cannot write rc file: permission denied"))
			Expect(errors.Is(err, childErr)).To(BeTrue())
		})

		It("edits root's own home in process when plain root has no SUDO_USER", func() {
			resolver := sdk.NewPrivilegeResolver()
			resolver.Getenv = func(string) string { return "" }
			sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver { return resolver }

			changed, err := rc.ApplyHook(context.Background(), types.InstallCommand{ShellInit: map[string]string{"bash": `eval "$(zoxide init bash)"`}, Path: []string{"/opt/nvim/bin"}})
			Expect(err).NotTo(HaveOccurred())
			Expect(changed).To(BeTrue())
			Expect(called).To(BeFalse())

			data, err := os.ReadFile(filepath.Join(home, ".bashrc"))
			Expect(err).NotTo(HaveOccurred())
			Expect(string(data)).To(ContainSubstring("zoxide init bash"))
			Expect(string(data)).To(ContainSubstring("/opt/nvim/bin"))
			Expect(filepath.Join(aliceHome, ".zshrc")).NotTo(BeAnExistingFile())
		})
	})
})
