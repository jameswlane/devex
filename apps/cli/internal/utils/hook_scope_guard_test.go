//go:build unix

package utils_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/jameswlane/devex/apps/cli/internal/shellrc"

	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/utils"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Install hook scope guard", func() {
	var home string

	BeforeEach(func() {
		originalExec := utils.CommandExec
		originalResolver := sdk.NewPrivilegeResolver
		DeferCleanup(func() {
			utils.CommandExec = originalExec
			sdk.NewPrivilegeResolver = originalResolver
		})
		utils.CommandExec = utils.OSCommandExecutor{}
		home = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
	})

	run := func(script string) (string, error) {
		return utils.ExecInstallHookWithContext(context.Background(), types.InstallCommand{Shell: script},
			utils.InstallHookPolicy{AppName: "demo"})
	}

	It("rejects and removes an rc file a hook creates through a computed path", func() {
		_, err := run(`name=zsh; echo 'eval "$(demo init)"' >> "$HOME/.${name}rc"`)
		var scopeErr *utils.HookScopeError
		Expect(errors.As(err, &scopeErr)).To(BeTrue())
		Expect(utils.IsHookRejection(err)).To(BeTrue())
		Expect(err.Error()).To(And(ContainSubstring(`app "demo"`), ContainSubstring("~/.zshrc"), ContainSubstring("restored")))
		Expect(filepath.Join(home, ".zshrc")).NotTo(BeAnExistingFile())
	})

	It("restores an existing file an external script edits", func() {
		rc := filepath.Join(home, ".bashrc")
		Expect(os.WriteFile(rc, []byte("# mine\n"), 0o640)).To(Succeed())
		script := filepath.Join(home, "installer.sh")
		Expect(os.WriteFile(script, []byte("#!/bin/sh\necho 'export X=1' >> \"$1\"\n"), 0o700)).To(Succeed())

		_, err := run(`sh "$HOME/installer.sh" "$(printf '%s/.%src' "$HOME" bash)"`)
		Expect(err).To(MatchError(ContainSubstring("~/.bashrc")))
		Expect(os.ReadFile(rc)).To(Equal([]byte("# mine\n")))
		info, statErr := os.Stat(rc)
		Expect(statErr).NotTo(HaveOccurred())
		Expect(info.Mode().Perm()).To(Equal(os.FileMode(0o640)))
	})

	It("restores content written through a symlinked rc file", func() {
		target := filepath.Join(home, "dotfiles-zshrc")
		Expect(os.WriteFile(target, []byte("# dotfiles\n"), 0o644)).To(Succeed())
		Expect(os.Symlink(target, filepath.Join(home, ".zshrc"))).To(Succeed())

		_, err := run(`f=.zsh; echo extra >> "$HOME/${f}rc"`)
		Expect(err).To(MatchError(ContainSubstring("~/.zshrc")))
		Expect(os.Readlink(filepath.Join(home, ".zshrc"))).To(Equal(target))
		Expect(os.ReadFile(target)).To(Equal([]byte("# dotfiles\n")))
	})

	It("restores a file the hook only made read-only", func() {
		rc := filepath.Join(home, ".profile")
		Expect(os.WriteFile(rc, []byte("# mine\n"), 0o644)).To(Succeed())
		_, err := run(`p=.prof; chmod 0400 "$HOME/${p}ile"`)
		Expect(err).To(MatchError(And(ContainSubstring("~/.profile"), ContainSubstring("restored"))))
		info, statErr := os.Stat(rc)
		Expect(statErr).NotTo(HaveOccurred())
		Expect(info.Mode().Perm()).To(Equal(os.FileMode(0o644)))
	})

	It("recreates a symlink target the hook deleted", func() {
		target := filepath.Join(home, "dotfiles-zshrc")
		Expect(os.WriteFile(target, []byte("# dotfiles\n"), 0o644)).To(Succeed())
		Expect(os.Symlink(target, filepath.Join(home, ".zshrc"))).To(Succeed())

		_, err := run(`rm "$HOME/dotfiles-zshrc"`)
		Expect(err).To(MatchError(And(ContainSubstring("~/.zshrc"), ContainSubstring("restored"))))
		Expect(os.ReadFile(target)).To(Equal([]byte("# dotfiles\n")))
	})

	It("refuses to restore through a link chain the hook repointed", func() {
		dotfiles := filepath.Join(home, "dotfiles")
		other := filepath.Join(home, "other")
		Expect(os.MkdirAll(dotfiles, 0o755)).To(Succeed())
		Expect(os.MkdirAll(other, 0o755)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(dotfiles, "zshrc"), []byte("# dotfiles\n"), 0o644)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(other, "zshrc"), []byte("unrelated\n"), 0o644)).To(Succeed())
		Expect(os.Symlink(dotfiles, filepath.Join(home, "current"))).To(Succeed())
		Expect(os.Symlink(filepath.Join(home, "current", "zshrc"), filepath.Join(home, ".zshrc"))).To(Succeed())

		_, err := run(`ln -sfn "$HOME/other" "$HOME/current"`)
		Expect(err).To(MatchError(And(ContainSubstring("~/.zshrc"), ContainSubstring("resolves elsewhere"))))
		Expect(os.ReadFile(filepath.Join(other, "zshrc"))).To(Equal([]byte("unrelated\n")))
	})

	It("resolves '..' after a symlinked directory the way the kernel does", func() {
		// ~/.zshrc -> alias/../real-zshrc with alias -> nested/deep writes
		// ~/nested/real-zshrc, not ~/real-zshrc.
		for _, dir := range []string{"nested/deep", "other/deep"} {
			Expect(os.MkdirAll(filepath.Join(home, dir), 0o755)).To(Succeed())
		}
		Expect(os.WriteFile(filepath.Join(home, "nested", "real-zshrc"), []byte("# dotfiles\n"), 0o644)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(home, "other", "real-zshrc"), []byte("unrelated\n"), 0o644)).To(Succeed())
		Expect(os.Symlink("nested/deep", filepath.Join(home, "alias"))).To(Succeed())
		Expect(os.Symlink("alias/../real-zshrc", filepath.Join(home, ".zshrc"))).To(Succeed())

		_, err := run(`ln -sfn other/deep "$HOME/alias"`)
		Expect(err).To(MatchError(And(ContainSubstring("~/.zshrc"), ContainSubstring("resolves elsewhere"))))
		Expect(os.ReadFile(filepath.Join(home, "other", "real-zshrc"))).To(Equal([]byte("unrelated\n")))
		Expect(filepath.Join(home, "real-zshrc")).NotTo(BeAnExistingFile())
	})

	It("does not step '..' back out of a missing directory", func() {
		// ~/.ssh -> alias/../ssh-dir with alias -> nested/missing is unreachable
		// until the hook creates nested/missing; then it reaches a real file.
		existing := filepath.Join(home, "nested", "ssh-dir", "config")
		Expect(os.MkdirAll(filepath.Dir(existing), 0o755)).To(Succeed())
		Expect(os.WriteFile(existing, []byte("# mine\n"), 0o600)).To(Succeed())
		Expect(os.Symlink("nested/missing", filepath.Join(home, "alias"))).To(Succeed())
		Expect(os.Symlink("alias/../ssh-dir", filepath.Join(home, ".ssh"))).To(Succeed())

		_, err := run(`mkdir "$HOME/nested/missing"`)
		Expect(err).To(MatchError(And(ContainSubstring("~/.ssh/config"), ContainSubstring("parent directory changed"))))
		Expect(os.ReadFile(existing)).To(Equal([]byte("# mine\n")))
	})

	It("allows a hook to create the missing ancestor of a link target with '.'", func() {
		Expect(os.Symlink("new/./ssh-dir", filepath.Join(home, ".ssh"))).To(Succeed())

		_, err := run(`mkdir "$HOME/new"`)
		Expect(err).NotTo(HaveOccurred())
	})

	It("refuses to restore through a link the hook made dangling elsewhere", func() {
		real := filepath.Join(home, "real-zshrc")
		Expect(os.WriteFile(real, []byte("# dotfiles\n"), 0o644)).To(Succeed())
		Expect(os.Symlink(real, filepath.Join(home, ".zshrc"))).To(Succeed())

		_, err := run(`rm "$HOME/real-zshrc"; ln -s "$HOME/other-file" "$HOME/real-zshrc"`)
		Expect(err).To(MatchError(And(ContainSubstring("~/.zshrc"), ContainSubstring("resolves elsewhere"))))
		Expect(filepath.Join(home, "other-file")).NotTo(BeAnExistingFile())
	})

	It("refuses to restore through a parent directory the hook swapped", func() {
		elsewhere := GinkgoT().TempDir()
		Expect(os.WriteFile(filepath.Join(elsewhere, "config"), []byte("unrelated\n"), 0o644)).To(Succeed())

		_, err := run(`ln -s "` + elsewhere + `" "$HOME/.s""sh"`)
		Expect(err).To(MatchError(And(ContainSubstring("~/.ssh/config"), ContainSubstring("parent directory changed"))))
		Expect(os.ReadFile(filepath.Join(elsewhere, "config"))).To(Equal([]byte("unrelated\n")))
	})

	It("refuses to write through a hard link the hook introduced", func() {
		Expect(os.WriteFile(filepath.Join(home, ".bashrc"), []byte("# mine\n"), 0o644)).To(Succeed())
		other := filepath.Join(home, "notes.txt")
		Expect(os.WriteFile(other, []byte("unrelated\n"), 0o644)).To(Succeed())

		_, err := run(`b=.bash; ln -f "$HOME/notes.txt" "$HOME/${b}rc"`)
		Expect(err).To(MatchError(And(ContainSubstring("~/.bashrc"), ContainSubstring("hard link"))))
		Expect(os.ReadFile(other)).To(Equal([]byte("unrelated\n")))
	})

	It("restores a group the hook changed without root", func() {
		groups, idErr := exec.Command("id", "-G").Output()
		Expect(idErr).NotTo(HaveOccurred())
		fields := strings.Fields(string(groups))
		if len(fields) < 2 {
			Skip("needs a user in at least two groups")
		}
		rc := filepath.Join(home, ".zshenv")
		Expect(os.WriteFile(rc, []byte("# mine\n"), 0o644)).To(Succeed())
		info, statErr := os.Stat(rc)
		Expect(statErr).NotTo(HaveOccurred())
		original := info.Sys().(*syscall.Stat_t).Gid
		other := fields[0]
		if other == strconv.Itoa(int(original)) {
			other = fields[1]
		}

		_, err := run(`z=.zsh; chgrp ` + other + ` "$HOME/${z}env"`)
		Expect(err).To(MatchError(And(ContainSubstring("~/.zshenv"), ContainSubstring("restored"))))
		info, statErr = os.Stat(rc)
		Expect(statErr).NotTo(HaveOccurred())
		Expect(info.Sys().(*syscall.Stat_t).Gid).To(Equal(original))
	})

	It("lets a declarative rc write wait for a running guarded hook instead of being undone", func() {
		ctx := shellrc.WithShell(context.Background(), "bash")
		done := make(chan error, 1)
		started := filepath.Join(home, "hook-started")
		go func() { _, err := run(`touch "$HOME/hook-started"; sleep 0.5`); done <- err }()
		Eventually(started).Should(BeAnExistingFile())
		Expect(utils.ApplyShellActions(ctx, "other", types.InstallCommand{ShellInit: map[string]string{"bash": `eval "$(other init bash)"`}})).To(Succeed())
		Expect(<-done).To(Succeed())
		Expect(os.ReadFile(filepath.Join(home, ".bashrc"))).To(ContainSubstring("other init bash"))
	})

	It("does not let a concurrent hook capture and put back another hook's violation", func() {
		bad := make(chan error, 1)
		go func() { _, err := run(`n=zsh; echo bad >> "$HOME/.${n}rc"; sleep 0.5`); bad <- err }()
		// Start the second hook only after the first one's write, while it still runs.
		Eventually(filepath.Join(home, ".zshrc")).Should(BeAnExistingFile())
		// The second hook outlasts the first guard's restore, which removes the file.
		_, err := run(`for i in $(seq 100); do [ -e "$HOME/.zs""hrc" ] || break; sleep 0.05; done`)
		Expect(err).NotTo(HaveOccurred())
		Expect(<-bad).To(MatchError(ContainSubstring("~/.zshrc")))
		Expect(filepath.Join(home, ".zshrc")).NotTo(BeAnExistingFile())
	})

	It("reports the scope violation when the hook also fails", func() {
		_, err := run(`d=.ssh; mkdir -p "$HOME/$d"; echo 'Host *' > "$HOME/$d/config"; exit 3`)
		Expect(err).To(MatchError(ContainSubstring("~/.ssh/config")))
		Expect(err).To(MatchError(ContainSubstring("exit status 3")))
		Expect(filepath.Join(home, ".ssh", "config")).NotTo(BeAnExistingFile())
	})

	It("allows hooks that stay inside their own files", func() {
		Expect(os.WriteFile(filepath.Join(home, ".bashrc"), []byte("# mine\n"), 0o644)).To(Succeed())
		_, err := run(`mkdir -p "$HOME/.local/share/demo" && echo ok > "$HOME/.local/share/demo/state"`)
		Expect(err).NotTo(HaveOccurred())
		Expect(filepath.Join(home, ".local", "share", "demo", "state")).To(BeAnExistingFile())
		Expect(os.ReadFile(filepath.Join(home, ".bashrc"))).To(Equal([]byte("# mine\n")))
	})

	Describe("copy hooks", func() {
		runCopy := func(source, destination string) error {
			return utils.RunInstallHooks(context.Background(), []types.InstallCommand{
				{Copy: &types.CopyCommand{Source: source, Destination: destination}},
			}, utils.InstallHookRunOptions{
				Policy: utils.InstallHookPolicy{AppName: "demo"},
			})
		}

		// linkedConfig makes ~/link a symlink to ~/dir, which holds file.
		linkedConfig := func(link, dir, file string) string {
			target := filepath.Join(home, dir, file)
			Expect(os.MkdirAll(filepath.Dir(target), 0o700)).To(Succeed())
			Expect(os.WriteFile(target, []byte("original\n"), 0o600)).To(Succeed())
			Expect(os.MkdirAll(filepath.Dir(filepath.Join(home, link)), 0o700)).To(Succeed())
			Expect(os.Symlink(filepath.Join(home, dir), filepath.Join(home, link))).To(Succeed())
			return target
		}

		It("allows other copies when a protected symlink loops", func() {
			loop := filepath.Join(home, ".npmrc")
			Expect(os.Symlink(loop, loop)).To(Succeed())
			source := filepath.Join(GinkgoT().TempDir(), "notes.txt")
			Expect(os.WriteFile(source, []byte("notes\n"), 0o600)).To(Succeed())

			Expect(runCopy(source, "$HOME/notes.txt")).To(Succeed())

			Expect(os.ReadFile(filepath.Join(home, "notes.txt"))).To(Equal([]byte("notes\n")))
			Expect(runCopy(source, "$HOME/.npmrc")).NotTo(Succeed())
		})

		DescribeTable("refuses copy destinations that resolve to protected user configuration",
			func(setup func() (targetPath, dest string), expectedResolved string) {
				src := filepath.Join(home, "payload")
				Expect(os.WriteFile(src, []byte("overwritten\n"), 0o600)).To(Succeed())

				targetPath, dest := setup()
				err := runCopy("$HOME/payload", dest)

				Expect(errors.Is(err, types.ErrProtectedCopy)).To(BeTrue())
				Expect(utils.IsHookRejection(err)).To(BeTrue())
				Expect(err.Error()).To(And(ContainSubstring("resolves to "), ContainSubstring(expectedResolved)))
				Expect(os.ReadFile(targetPath)).To(Equal([]byte("original\n")))
			},
			Entry("through a symlinked parent directory",
				func() (string, string) {
					sshDir := filepath.Join(home, ".ssh")
					Expect(os.MkdirAll(sshDir, 0o700)).To(Succeed())
					target := filepath.Join(sshDir, "authorized_keys")
					Expect(os.WriteFile(target, []byte("original\n"), 0o600)).To(Succeed())
					Expect(os.Symlink(sshDir, filepath.Join(home, "link"))).To(Succeed())
					return target, "$HOME/link/authorized_keys"
				},
				".ssh/authorized_keys",
			),
			Entry("through a symlinked destination file",
				func() (string, string) {
					sshDir := filepath.Join(home, ".ssh")
					Expect(os.MkdirAll(sshDir, 0o700)).To(Succeed())
					target := filepath.Join(sshDir, "authorized_keys")
					Expect(os.WriteFile(target, []byte("original\n"), 0o600)).To(Succeed())
					Expect(os.Symlink(target, filepath.Join(home, "filelink"))).To(Succeed())
					return target, "$HOME/filelink"
				},
				".ssh/authorized_keys",
			),
			Entry("to a protected file outside HookProtectedPaths",
				func() (string, string) {
					sshDir := filepath.Join(home, ".ssh")
					Expect(os.MkdirAll(sshDir, 0o700)).To(Succeed())
					target := filepath.Join(sshDir, "id_ed25519")
					Expect(os.WriteFile(target, []byte("original\n"), 0o600)).To(Succeed())
					Expect(os.Symlink(sshDir, filepath.Join(home, "link"))).To(Succeed())
					return target, "$HOME/link/id_ed25519"
				},
				".ssh/id_ed25519",
			),
			Entry("through a link to ~/.ssh when that is itself a symlink",
				func() (string, string) {
					target := linkedConfig(".ssh", "dotfiles/ssh", "id_ed25519")
					Expect(os.Symlink(filepath.Join(home, ".ssh"), filepath.Join(home, "link"))).To(Succeed())
					return target, "$HOME/link/id_ed25519"
				},
				"dotfiles/ssh/id_ed25519",
			),
			Entry("to the real path of a symlinked ~/.ssh",
				func() (string, string) {
					return linkedConfig(".ssh", "dotfiles/ssh", "id_ed25519"), "$HOME/dotfiles/ssh/id_ed25519"
				},
				"dotfiles/ssh/id_ed25519",
			),
			Entry("through a link to ~/.config when that is itself a symlink",
				func() (string, string) {
					target := linkedConfig(".config", "dotfiles/config", "app/settings.json")
					Expect(os.Symlink(filepath.Join(home, ".config"), filepath.Join(home, "link"))).To(Succeed())
					return target, "$HOME/link/app/settings.json"
				},
				"dotfiles/config/app/settings.json",
			),
			Entry("through a link to a symlinked folder inside ~/.config",
				func() (string, string) {
					target := linkedConfig(".config/nvim", "dotfiles/nvim", "init.lua")
					Expect(os.Symlink(filepath.Join(home, ".config", "nvim"), filepath.Join(home, "link"))).To(Succeed())
					return target, "$HOME/link/init.lua"
				},
				"dotfiles/nvim/init.lua",
			),
			Entry("to the real path of a symlinked file DevEx doesn't restore",
				func() (string, string) {
					target := filepath.Join(home, "dotfiles", "npmrc")
					Expect(os.MkdirAll(filepath.Dir(target), 0o755)).To(Succeed())
					Expect(os.WriteFile(target, []byte("original\n"), 0o600)).To(Succeed())
					Expect(os.Symlink(target, filepath.Join(home, ".npmrc"))).To(Succeed())
					return target, "$HOME/dotfiles/npmrc"
				},
				"dotfiles/npmrc",
			),
		)

		It("allows a copy next to the real folder of a symlinked ~/.ssh", func() {
			linkedConfig(".ssh", "dotfiles/ssh", "id_ed25519")
			Expect(os.WriteFile(filepath.Join(home, "payload"), []byte("ok\n"), 0o600)).To(Succeed())

			Expect(runCopy("$HOME/payload", "$HOME/dotfiles/ssh-notes")).To(Succeed())
			Expect(os.ReadFile(filepath.Join(home, "dotfiles", "ssh-notes"))).To(Equal([]byte("ok\n")))
		})

		It("refuses a directory as the destination", func() {
			Expect(os.WriteFile(filepath.Join(home, "payload"), []byte("ok\n"), 0o600)).To(Succeed())
			Expect(os.Mkdir(filepath.Join(home, "data"), 0o755)).To(Succeed())

			Expect(runCopy("$HOME/payload", "$HOME/data")).To(MatchError(ContainSubstring("is a directory; add the file name")))
			Expect(filepath.Join(home, "data", "payload")).NotTo(BeAnExistingFile())
		})

		It("refuses a symlink into another account's protected configuration", func() {
			Expect(os.WriteFile(filepath.Join(home, "payload"), []byte("overwritten\n"), 0o600)).To(Succeed())
			Expect(os.Symlink("/Users/devex-no-such-user/.ssh", filepath.Join(home, "link"))).To(Succeed())

			Expect(runCopy("$HOME/payload", "$HOME/link/authorized_keys")).To(MatchError(types.ErrProtectedCopy))
		})

		It("restores a protected symlink target overwritten by a copy to its real path", func() {
			src := filepath.Join(home, "payload")
			Expect(os.WriteFile(src, []byte("overwritten\n"), 0o600)).To(Succeed())
			dotfiles := filepath.Join(home, "dotfiles")
			Expect(os.MkdirAll(dotfiles, 0o755)).To(Succeed())
			target := filepath.Join(dotfiles, "gitconfig")
			Expect(os.WriteFile(target, []byte("# original\n"), 0o644)).To(Succeed())
			Expect(os.MkdirAll(filepath.Join(home, ".config", "git"), 0o755)).To(Succeed())
			Expect(os.Symlink(target, filepath.Join(home, ".config", "git", "config"))).To(Succeed())

			err := runCopy("$HOME/payload", "$HOME/dotfiles/gitconfig")

			var scopeErr *utils.HookScopeError
			Expect(errors.As(err, &scopeErr)).To(BeTrue())
			Expect(utils.IsHookRejection(err)).To(BeTrue())
			Expect(os.ReadFile(target)).To(Equal([]byte("# original\n")))
		})

		It("allows a copy through a symlinked directory to an unprotected destination", func() {
			src := filepath.Join(home, "payload")
			Expect(os.WriteFile(src, []byte("ok\n"), 0o644)).To(Succeed())
			dataDir := filepath.Join(home, "data")
			Expect(os.MkdirAll(dataDir, 0o755)).To(Succeed())
			Expect(os.Symlink(dataDir, filepath.Join(home, "link"))).To(Succeed())

			err := runCopy("$HOME/payload", "$HOME/link/out.conf")

			Expect(err).NotTo(HaveOccurred())
			Expect(os.ReadFile(filepath.Join(dataDir, "out.conf"))).To(Equal([]byte("ok\n")))
		})
	})
})
