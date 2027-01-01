package setupundo_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/setupundo"
	"github.com/jameswlane/devex/apps/cli/internal/state/records"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/powershell"
	managed "github.com/jameswlane/devex/packages/plugin-sdk/shellrc"
)

// exitStatusError is a fake process exit, like *exec.ExitError.
type exitStatusError int

func (e exitStatusError) Error() string { return fmt.Sprintf("exit status %d", int(e)) }
func (e exitStatusError) ExitCode() int { return int(e) }

// fakeRunner answers reads from a table and records every command.
type fakeRunner struct {
	outputs map[string]string
	errs    map[string]error
	calls   [][]string
}

func (f *fakeRunner) run(_ context.Context, argv []string) (string, error) {
	f.calls = append(f.calls, argv)
	key := strings.Join(argv, " ")
	return f.outputs[key], f.errs[key]
}

var _ = Describe("Setup undo", func() {
	var (
		home   string
		ctx    context.Context
		runner *fakeRunner
	)

	BeforeEach(func() {
		home = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		ctx = context.Background()
		runner = &fakeRunner{outputs: map[string]string{}, errs: map[string]error{}}
	})

	read := func(path string) string {
		data, err := os.ReadFile(path)
		Expect(err).NotTo(HaveOccurred())
		return string(data)
	}

	Context("shell rc files", func() {
		It("restores only profiles confirmed by the current PowerShell hosts", func() {
			const name = "Microsoft.PowerShell_profile.ps1"
			one, two := filepath.Join(home, "core", name), filepath.Join(home, "desktop", name)
			DeferCleanup(powershell.UseForTest(func(context.Context) ([]powershell.Edition, error) {
				return []powershell.Edition{{Profile: one, Core: true}, {Profile: two, Blocked: "Restricted"}}, nil
			}))
			paths, err := setupundo.ShellRCPaths(ctx, home, true)
			Expect(err).NotTo(HaveOccurred())
			snapshot := setupundo.SnapshotShellRC(paths)
			other := filepath.Join(home, "tampered", name)
			for _, path := range []string{one, two, other} {
				Expect(managed.Apply(path, []string{"$env:DEMO = 1"})).To(BeTrue())
			}
			changes := snapshot.Changes()
			Expect(changes).To(HaveLen(2))
			changes = append(changes, setupundo.Change{Kind: setupundo.KindShellRC, Path: other})
			Expect(restoreChanges(ctx, runner.run, home, changes)).To(MatchError(ContainSubstring("refusing to change")))
			Expect(one).NotTo(BeAnExistingFile())
			Expect(two).NotTo(BeAnExistingFile())
			Expect(other).To(BeAnExistingFile())
		})
		It("restores a profile that setup changed at its earlier path", func() {
			const name = "Microsoft.PowerShell_profile.ps1"
			old, moved := filepath.Join(home, "Documents", name), filepath.Join(home, "OneDrive", name)
			profile := old
			DeferCleanup(powershell.UseForTest(func(context.Context) ([]powershell.Edition, error) {
				return []powershell.Edition{{Profile: profile, Core: true}}, nil
			}))
			Expect(managed.Apply(old, []string{"$env:DEMO = 1"})).To(BeTrue())
			recorded := []string{old, filepath.Join(home, "deleted", name)}
			Expect(records.Save(home, records.Dir(home, "shell-profiles"), "powershell", recorded)).To(Succeed())
			profile = moved
			paths, err := setupundo.ShellRCPaths(ctx, home, true)
			Expect(err).NotTo(HaveOccurred())
			Expect(paths[len(paths)-2:]).To(Equal([]string{moved, old}))
			snapshot := setupundo.SnapshotShellRC(paths)
			Expect(managed.Apply(old, nil)).To(BeTrue())
			Expect(restoreChanges(ctx, runner.run, home, snapshot.Changes())).To(Succeed())
			Expect(read(old)).To(ContainSubstring("$env:DEMO = 1"))
			Expect(moved).NotTo(BeAnExistingFile())
		})
		It("still snapshots the current profiles when a recorded one is invalid", func() {
			current := filepath.Join(home, "Microsoft.PowerShell_profile.ps1")
			DeferCleanup(powershell.UseForTest(func(context.Context) ([]powershell.Edition, error) {
				return []powershell.Edition{{Profile: current}}, nil
			}))
			Expect(records.Save(home, records.Dir(home, "shell-profiles"), "powershell", []string{filepath.Join(home, "other.ps1")})).To(Succeed())
			paths, err := setupundo.ShellRCPaths(ctx, home, true)
			Expect(err).To(MatchError(ContainSubstring("refusing invalid recorded PowerShell profile")))
			Expect(paths).To(ContainElement(current))
			Expect(paths).NotTo(ContainElement(ContainSubstring("other.ps1")))
		})
		It("restores the managed block, keeps later user edits and deletes files setup created", func() {
			bashrc := filepath.Join(home, ".bashrc")
			zshrc := filepath.Join(home, ".zshrc")
			Expect(os.WriteFile(bashrc, []byte("export EDITOR=vim\n"), 0o600)).To(Succeed())
			_, err := managed.Apply(bashrc, []string{"export OLD=1"})
			Expect(err).NotTo(HaveOccurred())

			paths, err := setupundo.ShellRCPaths(ctx, home, false)
			Expect(err).NotTo(HaveOccurred())
			snapshot := setupundo.SnapshotShellRC(paths)
			_, err = managed.Merge(bashrc, []string{"eval \"$(zoxide init bash)\""})
			Expect(err).NotTo(HaveOccurred())
			_, err = managed.Apply(zshrc, []string{"eval \"$(zoxide init zsh)\""})
			Expect(err).NotTo(HaveOccurred())

			changes := snapshot.Changes()
			Expect(changes).To(HaveLen(2))
			resolved, err := filepath.EvalSymlinks(bashrc)
			Expect(err).NotTo(HaveOccurred())
			Expect(changes[0]).To(Equal(setupundo.Change{Kind: setupundo.KindShellRC, Description: "DevEx block in " + bashrc, Path: bashrc, Existed: true, Entries: []string{"export OLD=1"}, Target: resolved}))
			Expect(changes[1].Path).To(Equal(zshrc))
			Expect(changes[1].Existed).To(BeFalse())

			file, err := os.OpenFile(bashrc, os.O_APPEND|os.O_WRONLY, 0o600)
			Expect(err).NotTo(HaveOccurred())
			_, err = file.WriteString("alias gs='git status'\n")
			Expect(err).NotTo(HaveOccurred())
			Expect(file.Close()).To(Succeed())

			Expect(restoreChanges(ctx, runner.run, home, changes)).To(Succeed())
			_, entries, err := managed.Read(bashrc)
			Expect(err).NotTo(HaveOccurred())
			Expect(entries).To(Equal([]string{"export OLD=1"}))
			Expect(read(bashrc)).To(ContainSubstring("export EDITOR=vim\n"))
			Expect(read(bashrc)).To(ContainSubstring("alias gs='git status'"))
			Expect(zshrc).NotTo(BeAnExistingFile())
			leftovers, err := filepath.Glob(zshrc + "*")
			Expect(err).NotTo(HaveOccurred())
			Expect(leftovers).To(BeEmpty())

			// Undo is safe to repeat.
			Expect(restoreChanges(ctx, runner.run, home, changes)).To(Succeed())
		})

		It("keeps a file setup created once the user has added content to it", func() {
			zshrc := filepath.Join(home, ".zshrc")
			snapshot := setupundo.SnapshotShellRC([]string{zshrc})
			_, err := managed.Apply(zshrc, []string{"export A=1"})
			Expect(err).NotTo(HaveOccurred())
			Expect(os.WriteFile(zshrc, []byte(read(zshrc)+"export MINE=1\n"), 0o600)).To(Succeed())

			Expect(restoreChanges(ctx, runner.run, home, snapshot.Changes())).To(Succeed())
			Expect(read(zshrc)).To(Equal("export MINE=1\n"))
		})

		It("never overwrites content an earlier failed undo kept beside the rc file", func() {
			zshrc := filepath.Join(home, ".zshrc")
			kept := filepath.Join(home, ".zshrc.devex-undo-"+fmt.Sprint(os.Getpid()))
			Expect(os.WriteFile(kept, []byte("preserved user content\n"), 0o600)).To(Succeed())
			snapshot := setupundo.SnapshotShellRC([]string{zshrc})
			_, err := managed.Apply(zshrc, []string{"export A=1"})
			Expect(err).NotTo(HaveOccurred())

			Expect(restoreChanges(ctx, runner.run, home, snapshot.Changes())).To(Succeed())
			Expect(zshrc).NotTo(BeAnExistingFile())
			Expect(read(kept)).To(Equal("preserved user content\n"))
			leftovers, err := filepath.Glob(filepath.Join(home, ".zshrc.devex-undo-*"))
			Expect(err).NotTo(HaveOccurred())
			Expect(leftovers).To(ConsistOf(kept))
		})

		It("never deletes a created file whose block markers are damaged", func() {
			zshrc := filepath.Join(home, ".zshrc")
			content := managed.Start + "\nexport MINE=important\n"
			Expect(os.WriteFile(zshrc, []byte(content), 0o600)).To(Succeed())

			err := restoreChanges(ctx, runner.run, home, []setupundo.Change{{Kind: setupundo.KindShellRC, Description: "Created " + zshrc, Path: zshrc}})
			Expect(err).To(MatchError(ContainSubstring("fix the DevEx block markers first")))
			Expect(read(zshrc)).To(Equal(content))
		})

		It("refuses rc changes outside the shell rc files in home", func() {
			other := filepath.Join(home, "notes.txt")
			Expect(os.WriteFile(other, []byte("keep me\n"), 0o600)).To(Succeed())
			changes := []setupundo.Change{
				{Kind: setupundo.KindShellRC, Description: "a", Path: other, Existed: true, Entries: []string{"echo injected"}},
				{Kind: setupundo.KindShellRC, Description: "b", Path: filepath.Join(home, ".config", "..", "notes.txt")},
			}
			Expect(restoreChanges(ctx, runner.run, home, changes)).To(MatchError(ContainSubstring("not a shell rc file")))
			Expect(read(other)).To(Equal("keep me\n"))
		})

		It("refuses a path that only cleans to an rc file, even through a real symlink", func() {
			outside := filepath.Join(GinkgoT().TempDir(), "subdir")
			Expect(os.MkdirAll(outside, 0o700)).To(Succeed())
			Expect(testhelper.Symlink(outside, filepath.Join(home, "link"))).To(Succeed())
			target := filepath.Join(filepath.Dir(outside), ".bashrc")
			Expect(os.WriteFile(target, []byte("keep me\n"), 0o600)).To(Succeed())

			path := home + "/link/../.bashrc" // filepath.Clean would turn this into ~/.bashrc
			err := restoreChanges(ctx, runner.run, home, []setupundo.Change{{Kind: setupundo.KindShellRC, Description: "dotdot", Path: path, Existed: true, Entries: []string{"echo injected"}}})
			Expect(err).To(MatchError(ContainSubstring("not a shell rc file")))
			Expect(read(target)).To(Equal("keep me\n"))
		})

		It("restores through a dotfile symlink but refuses one repointed after setup", func() {
			dotfiles := GinkgoT().TempDir()
			real := filepath.Join(dotfiles, "bashrc")
			Expect(os.WriteFile(real, []byte("export EDITOR=vim\n"), 0o600)).To(Succeed())
			bashrc := filepath.Join(home, ".bashrc")
			Expect(testhelper.Symlink(real, bashrc)).To(Succeed())

			snapshot := setupundo.SnapshotShellRC([]string{bashrc})
			_, err := managed.Apply(bashrc, []string{"export A=1"})
			Expect(err).NotTo(HaveOccurred())
			changes := snapshot.Changes()
			Expect(changes).To(HaveLen(1))
			Expect(restoreChanges(ctx, runner.run, home, changes)).To(Succeed())
			Expect(read(real)).To(Equal("export EDITOR=vim\n"))

			_, err = managed.Apply(bashrc, []string{"export A=1"})
			Expect(err).NotTo(HaveOccurred())
			changes = setupundo.SnapshotShellRC([]string{bashrc}).Changes()
			changes = append(changes, setupundo.Change{Kind: setupundo.KindShellRC, Description: "repointed", Path: bashrc, Existed: true, Target: real})
			other := filepath.Join(dotfiles, "other")
			Expect(os.WriteFile(other, []byte("other user file\n"), 0o600)).To(Succeed())
			Expect(os.Remove(bashrc)).To(Succeed())
			Expect(testhelper.Symlink(other, bashrc)).To(Succeed())

			err = restoreChanges(ctx, runner.run, home, changes[len(changes)-1:])
			Expect(err).To(MatchError(ContainSubstring("now points to")))
			Expect(read(other)).To(Equal("other user file\n"))
		})

		It("reports nothing when no managed block changed", func() {
			bashrc := filepath.Join(home, ".bashrc")
			Expect(os.WriteFile(bashrc, []byte("export A=1\n"), 0o600)).To(Succeed())
			Expect(setupundo.SnapshotShellRC([]string{bashrc}).Changes()).To(BeEmpty())
		})
	})

	Context("Git configuration", func() {
		It("sends only validated keys to the restorer and continues after errors", func() {
			changes := []setupundo.Change{
				{Kind: setupundo.KindGitConfig, Key: "user.name", Value: "-c alias.x=!evil"},
				{Kind: setupundo.KindGitConfig, Key: "alias.review", Value: "!evil", Installed: "status"},
				{Kind: setupundo.KindGitConfig, Key: "alias.review", Value: "!evil", Unset: true, Installed: "status"},
				{Kind: setupundo.KindGitConfig, Key: "alias.bad_name", Unset: true, Installed: "status"},
				{Kind: setupundo.KindGitConfig, Key: "alias.2fast", Unset: true, Installed: "status"},
				{Kind: setupundo.KindGitConfig, Key: "pull.1bad", Unset: true, Installed: "true"},
				{Kind: setupundo.KindGitConfig, Key: "alias.st", Unset: true},
				{Kind: setupundo.KindGitConfig, Key: "alias.st", Unset: true, Installed: "a\x00b"},
				{Kind: setupundo.KindGitConfig, Key: "pull.ff", Unset: true, Installed: "true\n"},
				{Kind: setupundo.KindGitConfig, Key: "user.name", Unset: true, Installed: "Ada"},
				{Kind: setupundo.KindGitConfig, Key: "alias.Test-2", Unset: true, Installed: "status"},
				{Kind: setupundo.KindGitConfig, Key: "pull.ff", Unset: true, Installed: "false"},
				{Kind: setupundo.KindGitConfig, Key: "user.email", Unset: true},
			}
			var calls []setupundo.Change
			_, err := setupundo.RestoreWithMessages(ctx, runner.run, home, changes, func(_ context.Context, key, value, installed string, unset bool) (string, error) {
				calls = append(calls, setupundo.Change{Key: key, Value: value, Installed: installed, Unset: unset})
				if unset {
					return "", fmt.Errorf("plugin failed")
				}
				return "", nil
			})
			Expect(err).To(MatchError(And(ContainSubstring("plugin failed"), ContainSubstring("not undoable"))))
			Expect(calls).To(Equal([]setupundo.Change{
				{Key: "user.email", Unset: true},
				{Key: "pull.ff", Unset: true, Installed: "false"},
				{Key: "alias.Test-2", Unset: true, Installed: "status"},
				{Key: "user.name", Value: "-c alias.x=!evil"},
			}))
			Expect(runner.calls).To(BeEmpty())
		})
		It("accepts removal records for arbitrary valid Git settings including subsections and bang values", func() {
			changes := []setupundo.Change{
				{Kind: setupundo.KindGitConfig, Key: "url.git@github.com:.insteadOf", Unset: true, Installed: "https://github.com/"},
				{Kind: setupundo.KindGitConfig, Key: "credential.helper", Unset: true, Installed: "!gh auth git-credential"},
				{Kind: setupundo.KindGitConfig, Key: "alias.lg", Unset: true, Installed: "log --format=\x1b[31m%h"},
				{Kind: setupundo.KindGitConfig, Key: "core.editor", Value: "vim", Installed: "nano"},
			}
			var calls []setupundo.Change
			_, err := setupundo.RestoreWithMessages(ctx, runner.run, home, changes, func(_ context.Context, key, value, installed string, unset bool) (string, error) {
				calls = append(calls, setupundo.Change{Key: key, Value: value, Installed: installed, Unset: unset})
				return "", nil
			})
			Expect(err).To(MatchError(ContainSubstring(`git key "core.editor" is not undoable`)))
			Expect(calls).To(Equal([]setupundo.Change{
				{Key: "alias.lg", Unset: true, Installed: "log --format=\x1b[31m%h"},
				{Key: "credential.helper", Unset: true, Installed: "!gh auth git-credential"},
				{Key: "url.git@github.com:.insteadOf", Unset: true, Installed: "https://github.com/"},
			}))
		})
	})

	Context("desktop settings", func() {
		It("restores each GNOME and KDE key the plan writes, deleting keys that were unset", func() {
			runner.outputs["gsettings get org.gnome.desktop.interface color-scheme"] = "'default'\n"
			runner.outputs["kreadconfig5 --file kdeglobals --group General --key ColorScheme --default __devex_unset__"] = "Breeze\n"
			runner.outputs["kreadconfig5 --file kwinrc --group Windows --key BorderlessMaximizedWindows --default __devex_unset__"] = "__devex_unset__\n"

			changes, err := setupundo.DesktopChanges(ctx, runner.run, [][]string{
				{"gsettings", "set", "org.gnome.desktop.interface", "color-scheme", "'prefer-dark'"},
				{"kwriteconfig5", "--file", "kdeglobals", "--group", "General", "--key", "ColorScheme", "BreezeDark"},
				{"kwriteconfig5", "--file", "kwinrc", "--group", "Windows", "--key", "BorderlessMaximizedWindows", "true"},
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(changes).To(HaveLen(3))

			runner.calls = nil
			Expect(restoreChanges(ctx, runner.run, home, changes)).To(Succeed())
			Expect(runner.calls).To(Equal([][]string{
				{"kwriteconfig5", "--file", "kwinrc", "--group", "Windows", "--key", "BorderlessMaximizedWindows", "--delete"},
				{"kwriteconfig5", "--file", "kdeglobals", "--group", "General", "--key", "ColorScheme", "--", "Breeze"},
				{"gsettings", "set", "org.gnome.desktop.interface", "color-scheme", "'default'"},
			}))
		})

		It("reports plan commands it cannot undo and keeps the rest", func() {
			runner.errs["gsettings get org.gnome.a b"] = exitStatusError(1)
			changes, err := setupundo.DesktopChanges(ctx, runner.run, [][]string{
				{"gsettings", "set", "org.gnome.a", "b", "1"},
				{"dconf", "write", "/x", "1"},
				{"kwriteconfig5", "--file", "../../.bashrc", "--group", "G", "--key", "K", "v"},
				{"gsettings", "set", "org.gnome.c", "d", "2"},
			})
			Expect(err).To(MatchError(And(
				ContainSubstring("read org.gnome.a b"),
				ContainSubstring(`no undo for desktop command ["dconf","write","/x","1"]`),
				ContainSubstring("invalid KDE setting"),
			)))
			Expect(changes).To(HaveLen(1))
			Expect(changes[0].Description).To(Equal("GNOME org.gnome.c d"))
		})
	})

	Context("tampered history", func() {
		It("builds restores only from validated fields and keeps going after a refusal", func() {
			err := restoreChanges(ctx, runner.run, home, []setupundo.Change{
				{Kind: setupundo.KindGSettings, Description: "ok", Schema: "org.gnome.desktop.interface", Key: "color-scheme", Value: "'default'"},
				{Kind: "command", Description: "old format"},
				{Kind: setupundo.KindGitConfig, Description: "alias", Key: "alias.review", Value: "!sh -c evil"},
				{Kind: setupundo.KindGSettings, Description: "option", Schema: "--schemadir=/tmp", Key: "x"},
				{Kind: setupundo.KindKConfig, Description: "path", File: "/etc/passwd", Group: "g", Key: "k"},
				{Kind: setupundo.KindKConfig, Description: "flag", File: "kdeglobals", Group: "--delete", Key: "k"},
			})
			Expect(err).To(MatchError(And(
				ContainSubstring(`unknown change kind "command"`),
				ContainSubstring(`git key "alias.review" is not undoable`),
				ContainSubstring("invalid GNOME setting"),
				ContainSubstring("invalid KDE setting"),
			)))
			Expect(runner.calls).To(Equal([][]string{
				{"gsettings", "set", "org.gnome.desktop.interface", "color-scheme", "'default'"},
			}))
		})

		It("round-trips changes through the undo history metadata", func() {
			changes := []setupundo.Change{{Kind: setupundo.KindShellRC, Description: "d", Path: "/p", Existed: true, Entries: []string{"x"}}}
			encoded, err := setupundo.Encode(changes)
			Expect(err).NotTo(HaveOccurred())
			Expect(setupundo.Decode(encoded)).To(Equal(changes))
			_, err = setupundo.Decode(map[string]any{})
			Expect(err).To(HaveOccurred())
		})

		It("runs ExecRunner commands as the invoking user under sudo so desktop values are read from that user's session", func() {
			if runtime.GOOS == "windows" {
				Skip("Unix sudo elevation does not apply on Windows")
			}
			rootHome := GinkgoT().TempDir()
			aliceHome := GinkgoT().TempDir()
			testhelper.SetProfileEnv(GinkgoT(), rootHome)
			DeferCleanup(testhelper.FakeSudo(rootHome, aliceHome, "alice", os.Geteuid()+100, os.Getegid()+100))

			var captured sdk.ExecutionPlan
			DeferCleanup(testhelper.FakePrivilegeAdapterInstall(func(_ context.Context, plan sdk.ExecutionPlan, streams sdk.OperationIO) error {
				captured = plan
				_, _ = streams.Stdout.Write([]byte("'prefer-dark'\n"))
				return nil
			}))

			changes, err := setupundo.DesktopChanges(context.Background(), setupundo.ExecRunner, [][]string{
				{"gsettings", "set", "org.gnome.desktop.interface", "color-scheme", "'default'"},
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(captured.SwitchUser).To(BeTrue())
			Expect(captured.IntendedUser).NotTo(BeNil())
			Expect(captured.IntendedUser.Username).To(Equal("alice"))
			Expect(captured.Name).To(Equal("gsettings"))
			Expect(captured.Args).To(Equal([]string{"get", "org.gnome.desktop.interface", "color-scheme"}))
			Expect(changes).To(HaveLen(1))
			Expect(changes[0].Value).To(Equal("'prefer-dark'"))
		})
	})
})

func restoreChanges(ctx context.Context, run setupundo.Runner, home string, changes []setupundo.Change) error {
	_, err := setupundo.RestoreWithMessages(ctx, run, home, changes, nil)
	return err
}
