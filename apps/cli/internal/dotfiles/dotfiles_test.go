package dotfiles_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/dotfiles"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var _ = Describe("Dotfiles", func() {
	It("keeps Git's warnings out of its output", func() {
		if runtime.GOOS == "windows" {
			Skip("the fake Git is a shell script")
		}
		bin := GinkgoT().TempDir()
		Expect(os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\necho 'warning: core.fsync' >&2\necho abc123\n"), 0o700)).To(Succeed()) //nolint:gosec // the fake Git must be executable
		GinkgoT().Setenv("PATH", bin)
		Expect(dotfiles.Git(context.Background(), bin, "rev-parse", "HEAD")).To(Equal("abc123"))
	})

	It("fetches in a child process of the invoking user under sudo and reads a private copy", func() {
		if runtime.GOOS == "windows" {
			Skip("Unix sudo elevation does not apply on Windows")
		}
		originalResolver, originalGit := sdk.NewPrivilegeResolver, dotfiles.Git
		restoreSudo := testhelper.FakeSudo(GinkgoT().TempDir(), GinkgoT().TempDir(), "alice", 4242, 4242)
		elevated := sdk.NewPrivilegeResolver
		DeferCleanup(restoreSudo)
		DeferCleanup(func() { dotfiles.Git = originalGit })

		inChild := false
		var userDir string
		dotfiles.Git = func(_ context.Context, dir string, args ...string) (string, error) {
			Expect(inChild).To(BeTrue(), "root must not run Git")
			userDir = dir
			switch args[0] {
			case "init":
				Expect(os.MkdirAll(filepath.Join(dir, ".git", "objects"), 0o700)).To(Succeed())
			case "fetch":
				if slices.Contains(args, "broken") {
					return "", errors.New("no such ref")
				}
				Expect(os.MkdirAll(filepath.Join(dir, "zsh"), 0o700)).To(Succeed())
				Expect(os.WriteFile(filepath.Join(dir, "zsh", "zshrc"), []byte("mine"), 0o600)).To(Succeed())
				Expect(testhelper.Symlink("/etc/shadow", filepath.Join(dir, "link"))).To(Succeed())
			}
			return "abc123", nil
		}
		DeferCleanup(testhelper.FakePrivilegeAdapterInstall(func(ctx context.Context, plan sdk.ExecutionPlan, streams sdk.OperationIO) error {
			Expect(plan.SwitchUser).To(BeTrue())
			Expect(plan.IntendedUser.Username).To(Equal("alice"))
			sdk.NewPrivilegeResolver, inChild = originalResolver, true
			defer func() { sdk.NewPrivilegeResolver, inChild = elevated, false }()
			handled, err := dotfiles.RunFetchHelper(ctx, plan.Args, streams.Stdin, streams.Stdout, streams.Stderr)
			Expect(handled).To(BeTrue())
			return err
		}))

		checkout, err := dotfiles.Fetch(context.Background(), "git@example.com:alice/dotfiles.git", "")
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(checkout.Remove)
		Expect(checkout.Commit).To(Equal("abc123"))
		Expect(checkout.Dir).NotTo(Equal(userDir))
		Expect(userDir).NotTo(BeADirectory())
		Expect(os.ReadFile(filepath.Join(checkout.Dir, "zsh", "zshrc"))).To(BeEquivalentTo("mine"))
		// Still a symlink, which the manifest refuses.
		Expect(os.Readlink(filepath.Join(checkout.Dir, "link"))).To(Equal("/etc/shadow"))
		Expect(filepath.Join(checkout.Dir, ".git")).NotTo(BeADirectory())

		_, err = dotfiles.Fetch(context.Background(), "git@example.com:alice/dotfiles.git", "broken")
		Expect(err).To(MatchError(ContainSubstring("no such ref")))
		Expect(userDir).NotTo(BeADirectory())
	})

	DescribeTable("validates repositories",
		func(repository string, valid bool) {
			err := dotfiles.ValidateRepository(repository)
			if valid {
				Expect(err).NotTo(HaveOccurred())
			} else {
				Expect(err).To(HaveOccurred())
			}
		},
		Entry("https", "https://github.com/me/dotfiles", true),
		Entry("ssh URL with a user", "ssh://git@github.com/me/dotfiles.git", true),
		Entry("scp-like", "git@github.com:me/dotfiles.git", true),
		Entry("absolute path", func() string {
			if runtime.GOOS == "windows" {
				return `C:\srv\dotfiles`
			}
			return "/srv/dotfiles"
		}(), true),
		Entry("empty", "", false),
		Entry("option injection", "--upload-pack=touch /tmp/x", false),
		Entry("https token", "https://me:ghp_secret@github.com/me/dotfiles", false),
		Entry("https user", "https://me@github.com/me/dotfiles", false),
		Entry("plain http", "http://example.com/dotfiles", false),
		Entry("relative path", "dotfiles", false),
	)

	It("refuses refs that could be options or ranges", func() {
		Expect(dotfiles.ValidateRef("")).To(Succeed())
		Expect(dotfiles.ValidateRef("v1.2.0")).To(Succeed())
		Expect(dotfiles.ValidateRef("feature/zsh")).To(Succeed())
		Expect(dotfiles.ValidateRef("-x")).To(HaveOccurred())
		Expect(dotfiles.ValidateRef("main..dev")).To(HaveOccurred())
		Expect(dotfiles.ValidateRef("main;rm")).To(HaveOccurred())
	})

	It("redacts user information from URLs", func() {
		Expect(dotfiles.Redact("ssh://git@github.com/me/d.git")).To(Equal("ssh://github.com/me/d.git"))
		Expect(dotfiles.Redact("git@github.com:me/d.git")).To(Equal("git@github.com:me/d.git"))
	})

	Describe("LoadManifest", func() {
		var home, repo string
		write := func(path, content string) {
			Expect(os.MkdirAll(filepath.Dir(path), 0o700)).To(Succeed())
			Expect(os.WriteFile(path, []byte(content), 0o600)).To(Succeed())
		}
		load := func(manifest string) error {
			write(filepath.Join(repo, dotfiles.ManifestFile), manifest)
			_, err := dotfiles.LoadManifest(dotfiles.Checkout{Dir: repo}, home)
			return err
		}

		BeforeEach(func() {
			home = GinkgoT().TempDir()
			testhelper.SetProfileEnv(GinkgoT(), home)
			for _, key := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME", "DEVEX_CONFIG_DIR", "DEVEX_DATA_DIR", "DEVEX_STATE_DIR", "DEVEX_CACHE_DIR"} {
				GinkgoT().Setenv(key, "")
			}
			repo = GinkgoT().TempDir()
			write(filepath.Join(repo, "zsh", ".zshrc"), "export EDITOR=vim\n")
		})

		It("maps repository files to home destinations", func() {
			write(filepath.Join(repo, dotfiles.ManifestFile), "files:\n  - source: zsh/.zshrc\n    destination: ~/.zshrc\n")
			mappings, err := dotfiles.LoadManifest(dotfiles.Checkout{Dir: repo}, home)
			Expect(err).NotTo(HaveOccurred())
			Expect(mappings).To(HaveLen(1))
			Expect(mappings[0].Source).To(Equal(filepath.Join(repo, "zsh", ".zshrc")))
			Expect(mappings[0].Destination).To(Equal(filepath.Join(home, ".zshrc")))
		})

		It("explains a missing manifest", func() {
			_, err := dotfiles.LoadManifest(dotfiles.Checkout{Dir: repo}, home)
			Expect(err).To(MatchError(ContainSubstring("no devex-dotfiles.yaml")))
		})

		DescribeTable("rejects unsafe entries",
			func(manifest, message string) {
				Expect(load(manifest)).To(MatchError(ContainSubstring(message)))
			},
			Entry("source traversal", "files:\n  - source: ../outside\n    destination: ~/.x\n", "inside the repository"),
			Entry("absolute source", "files:\n  - source: /etc/passwd\n    destination: ~/.x\n", "inside the repository"),
			Entry("git internals", "files:\n  - source: .git/config\n    destination: ~/.x\n", "inside .git"),
			Entry("missing source", "files:\n  - source: nope\n    destination: ~/.x\n", "nope"),
			Entry("destination outside home", "files:\n  - source: zsh/.zshrc\n    destination: /etc/zshrc\n", "inside your home directory"),
			Entry("destination traversal", "files:\n  - source: zsh/.zshrc\n    destination: ~/../other/.zshrc\n", "traversal"),
			Entry("DevEx directory", func() string {
				if runtime.GOOS == "windows" {
					return "files:\n  - source: zsh/.zshrc\n    destination: ~/AppData/Local/DevEx/x\n"
				}
				return "files:\n  - source: zsh/.zshrc\n    destination: ~/.local/share/devex/x\n"
			}(), "DevEx's own directory"),
			Entry("duplicate destination", "files:\n  - source: zsh/.zshrc\n    destination: ~/.zshrc\n  - source: zsh/.zshrc\n    destination: ~/.zshrc\n", "listed twice"),
			Entry("no files", "files: []\n", "lists no files"),
		)

		It("never deploys a symlink, even one pointing inside the repository", func() {
			Expect(testhelper.Symlink("/etc/passwd", filepath.Join(repo, "evil"))).To(Succeed())
			Expect(load("files:\n  - source: evil\n    destination: ~/.evil\n")).To(MatchError(ContainSubstring("symlinks are not deployed")))
		})
	})

	It("records, reads and clears the sync state", func() {
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		_, found, err := dotfiles.ReadState(home)
		Expect(err).NotTo(HaveOccurred())
		Expect(found).To(BeFalse())
		Expect(dotfiles.WriteState(home, dotfiles.State{Repository: "/srv/d", Commit: "abc"})).To(Succeed())
		state, found, err := dotfiles.ReadState(home)
		Expect(err).NotTo(HaveOccurred())
		Expect(found).To(BeTrue())
		Expect(state.Commit).To(Equal("abc"))
		Expect(dotfiles.ClearState(home)).To(Succeed())
		_, found, _ = dotfiles.ReadState(home)
		Expect(found).To(BeFalse())
	})
})
