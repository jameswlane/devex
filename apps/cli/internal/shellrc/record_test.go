package shellrc_test

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"runtime"

	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	rc "github.com/jameswlane/devex/apps/cli/internal/shellrc"
	"github.com/jameswlane/devex/apps/cli/internal/state/records"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	managed "github.com/jameswlane/devex/packages/plugin-sdk/shellrc"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("The record of an application's startup lines (#1566)", func() {
	var home, bashrc string
	line := func(line string) map[string]string { return map[string]string{"bash": line} }
	startup := func(home string) ([]byte, error) { return fs.ReadFile(os.DirFS(home), ".bashrc") }
	recorded := func(app string) rc.Actions {
		GinkgoHelper()
		actions, err := rc.Recorded(app)
		Expect(err).NotTo(HaveOccurred())
		return actions
	}
	recordsIn := func(state string) []string {
		GinkgoHelper()
		files, err := filepath.Glob(filepath.Join(state, "shell-lines", "*.json"))
		Expect(err).NotTo(HaveOccurred())
		return files
	}

	BeforeEach(func() {
		original := sdk.NewPrivilegeResolver
		DeferCleanup(func() { sdk.NewPrivilegeResolver = original })
		sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver { return sdk.PrivilegeResolver{} }
		home = GinkgoT().TempDir()
		bashrc = filepath.Join(home, ".bashrc")
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv("SHELL", "/bin/bash")
	})

	DescribeTable("updates quoted spacing and uninstalls a re-spaced line", func(shell, prefix, quote string) {
		ctx := rc.WithShell(context.Background(), shell)
		assignment := "SEP="
		if shell == "fish" {
			assignment = ""
		}
		hook := func(space, value string) types.InstallCommand {
			return types.InstallCommand{ShellInit: map[string]string{shell: prefix + space + assignment + quote + value + quote}}
		}
		first := hook(" ", "a  b")
		Expect(rc.InstallHook(ctx, "demo", first)).To(Succeed())
		old := recorded("demo")
		Expect(old.Init[shell]).To(Equal([]string{first.ShellInit[shell]}))
		Expect(rc.ApplyHook(ctx, hook("   ", "a  b"))).To(BeFalse())

		next := hook(" ", "a b")
		keep := rc.Declared([]types.InstallCommand{next})
		Expect(old.DropsEntries(keep)).To(BeTrue())
		add, err := rc.NewHook(next, old)
		Expect(err).NotTo(HaveOccurred())
		Expect(add.ShellInit).To(Equal(next.ShellInit))
		Expect(rc.ApplyHook(ctx, add)).To(BeTrue())
		removed, err := rc.RemoveActions(ctx, old, keep, false)
		Expect(err).NotTo(HaveOccurred())
		Expect(removed).To(HaveLen(1))
		Expect(removed[0].Entries).To(Equal(old.Init[shell]))

		path := removed[0].Path
		_, entries, err := managed.Read(path)
		Expect(err).NotTo(HaveOccurred())
		Expect(entries).To(Equal(keep.Init[shell]))
		edited := hook("    ", "a b").ShellInit[shell]
		Expect(managed.Apply(path, []string{edited})).To(BeTrue())
		removed, err = rc.RemoveActions(ctx, keep, rc.Actions{}, false)
		Expect(err).NotTo(HaveOccurred())
		Expect(removed).To(HaveLen(1))
		Expect(removed[0].Entries).To(Equal([]string{edited}))
	},
		Entry("bash single", "bash", "export", "'"),
		Entry("bash double", "bash", "export", `"`),
		Entry("zsh single", "zsh", "export", "'"),
		Entry("zsh double", "zsh", "export", `"`),
		Entry("fish single", "fish", "set -gx SEP", "'"),
		Entry("fish double", "fish", "set -gx SEP", `"`),
	)

	It("collects what every install adds, until the application is forgotten", func(ctx SpecContext) {
		Expect(rc.InstallHook(ctx, "demo", types.InstallCommand{ShellInit: line("export DEMO=1"), Path: []string{"~/.demo/1"}})).To(Succeed())
		Expect(rc.InstallHook(ctx, "demo", types.InstallCommand{ShellInit: line("export DEMO=2"), Path: []string{"~/.demo/1", "~/.demo/2"}})).To(Succeed())
		Expect(recorded("demo")).To(Equal(rc.Actions{
			Init: map[string][]string{"bash": {"export DEMO=1", "export DEMO=2"}},
			Dirs: []string{"~/.demo/1", "~/.demo/2"},
		}))
		Expect(recorded("other").Empty()).To(BeTrue())
		Expect(rc.Forget("demo")).To(Succeed())
		Expect(recorded("demo").Empty()).To(BeTrue())
		Expect(startup(home)).To(ContainSubstring("export DEMO=1"), "only the record goes")
	})

	It("is in the state folder", func(ctx SpecContext) {
		state := filepath.Join(home, "custom-state")
		GinkgoT().Setenv("DEVEX_STATE_DIR", state)
		Expect(rc.InstallHook(ctx, "demo", types.InstallCommand{ShellInit: line("export DEMO=1")})).To(Succeed())
		Expect(recordsIn(state)).To(HaveLen(1))
	})

	It("leaves out lines that were in the block already", func(ctx SpecContext) {
		_, err := managed.Merge(bashrc, []string{"export DEMO=1"})
		Expect(err).NotTo(HaveOccurred())
		Expect(rc.InstallHook(ctx, "demo", types.InstallCommand{ShellInit: line("export DEMO=1"), Path: []string{"~/.demo/bin"}})).To(Succeed())
		Expect(recorded("demo")).To(Equal(rc.Actions{Dirs: []string{"~/.demo/bin"}}))
	})

	It("counts an earlier definition's lines only when that install has no record", func(ctx SpecContext) {
		earlier := rc.Actions{Init: map[string][]string{"bash": {"export DEMO=1"}}}
		Expect(rc.InstallHook(ctx, "demo", types.InstallCommand{ShellInit: line("export DEMO=2")})).To(Succeed())
		Expect(rc.Register("demo", earlier)).To(Succeed())
		Expect(recorded("demo").Init["bash"]).To(ConsistOf("export DEMO=1", "export DEMO=2"))

		Expect(rc.Register("demo", rc.Actions{Dirs: []string{"/later"}})).To(Succeed())
		Expect(recorded("demo").Dirs).To(BeEmpty())
	})

	It("writes no record for an application without startup lines", func() {
		Expect(rc.Register("demo", rc.Actions{})).To(Succeed())
		Expect(records.Dir(home, "shell-lines")).NotTo(BeADirectory())
	})

	It("hands over the lines another application declares too, also in another spelling", func(ctx SpecContext) {
		Expect(rc.InstallHook(ctx, "demo", types.InstallCommand{ShellInit: line("export DEMO=1"), Path: []string{"~/.shared/bin", "~/.demo/bin"}})).To(Succeed())
		shared := filepath.Join(home, ".shared", "bin")
		repo := mocks.NewMockRepository()
		declared := map[string]rc.Actions{
			"other": {Init: map[string][]string{"bash": {"export DEMO=1", "export OTHER=1"}}, Dirs: []string{shared}},
			"third": {Dirs: []string{"/opt/third"}},
		}
		for app := range declared {
			Expect(repo.AddApp(app)).To(Succeed())
		}
		_, err := rc.Take(ctx, repo, rc.TakeOptions{
			Name: "demo", Remove: recorded("demo"),
			Resolve: func(name string) (rc.Actions, error) { return declared[name], nil },
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(recorded("other")).To(Equal(rc.Actions{Init: map[string][]string{"bash": {"export DEMO=1"}}, Dirs: []string{shared}}))
		Expect(recorded("third").Empty()).To(BeTrue())
		Expect(rc.Current("demo")).To(Equal(rc.Actions{}))
	})

	It("has the lines of an install that was interrupted before it wrote them", func(ctx SpecContext) {
		block := "# >>> devex >>>\n# <<< devex <<<\n"
		Expect(os.WriteFile(bashrc, []byte(block), 0o600)).To(Succeed())
		if os.Geteuid() == 0 || runtime.GOOS == "windows" {
			Skip("needs a folder this account can't write to")
		}
		GinkgoT().Setenv("DEVEX_STATE_DIR", GinkgoT().TempDir())
		Expect(os.Chmod(home, 0o500)).To(Succeed())
		DeferCleanup(os.Chmod, home, os.FileMode(0o700))
		Expect(rc.InstallHook(ctx, "demo", types.InstallCommand{ShellInit: line("export DEMO=1")})).NotTo(Succeed())
		Expect(startup(home)).To(BeEquivalentTo(block))
		Expect(recorded("demo").Init["bash"]).To(Equal([]string{"export DEMO=1"}))
	})

	It("reports a damaged record and leaves the startup file", func(ctx SpecContext) {
		state := filepath.Join(home, "custom-state")
		GinkgoT().Setenv("DEVEX_STATE_DIR", state)
		Expect(rc.InstallHook(ctx, "demo", types.InstallCommand{ShellInit: line("export DEMO=1")})).To(Succeed())
		Expect(os.WriteFile(recordsIn(state)[0], []byte("{"), 0o600)).To(Succeed())
		_, err := rc.Recorded("demo")
		Expect(err).To(MatchError(ContainSubstring("startup lines of demo")))
		Expect(rc.InstallHook(ctx, "demo", types.InstallCommand{ShellInit: line("export DEMO=2")})).NotTo(Succeed())
		Expect(startup(home)).NotTo(ContainSubstring("DEMO=2"))
	})

	It("belongs to the user behind sudo, as their startup file does", func(ctx SpecContext) {
		if runtime.GOOS == "windows" {
			Skip("elevated sudo user switching is unix-only")
		}
		aliceHome := GinkgoT().TempDir()
		me, err := user.Current()
		Expect(err).NotTo(HaveOccurred())
		resolver := sdk.PrivilegeResolver{
			Elevated: true,
			CurrentUser: func() (*user.User, error) {
				return &user.User{Username: "root", Uid: "0", Gid: "0", HomeDir: home}, nil
			},
			LookupUser: func(string) (*user.User, error) {
				return &user.User{Username: "alice", Uid: me.Uid, Gid: me.Gid, HomeDir: aliceHome}, nil
			},
			Getenv: func(key string) string { return map[string]string{"SUDO_USER": "alice"}[key] },
		}
		sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver { return resolver }
		adapter := sdk.DefaultPrivilegeAdapter
		DeferCleanup(func() { sdk.DefaultPrivilegeAdapter = adapter })
		sdk.DefaultPrivilegeAdapter = fakePrivilegeAdapter{run: func(ctx context.Context, plan sdk.ExecutionPlan, streams sdk.OperationIO) error {
			Expect(os.Setenv("HOME", aliceHome)).To(Succeed())
			defer func() { _ = os.Setenv("HOME", home) }()
			_, err := rc.RunActionsHelper(ctx, plan.Args, streams.Stdin, streams.Stdout, &bytes.Buffer{})
			return err
		}}

		Expect(rc.InstallHook(ctx, "demo", types.InstallCommand{ShellInit: line("export DEMO=1")})).To(Succeed())
		Expect(rc.InstallHook(ctx, "demo", types.InstallCommand{ShellInit: line("export DEMO=2")})).To(Succeed())
		Expect(recorded("demo").Init["bash"]).To(Equal([]string{"export DEMO=1", "export DEMO=2"}))
		Expect(startup(aliceHome)).To(ContainSubstring("DEMO=2"))
		Expect(recordsIn(filepath.Join(aliceHome, ".local", "state", "devex"))).To(HaveLen(1))
		Expect(recordsIn(filepath.Join(home, ".local", "state", "devex"))).To(BeEmpty())
		Expect(rc.Forget("demo")).To(Succeed())
		Expect(recordsIn(filepath.Join(aliceHome, ".local", "state", "devex"))).To(BeEmpty())
	})
})
