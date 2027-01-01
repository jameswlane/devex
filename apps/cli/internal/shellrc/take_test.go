package shellrc_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	rc "github.com/jameswlane/devex/apps/cli/internal/shellrc"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	managed "github.com/jameswlane/devex/packages/plugin-sdk/shellrc"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Removing old startup lines with Take", func() {
	const (
		shellBash = "bash"
		shellZsh  = "zsh"
		shellFish = "fish"
		bashrcRel = ".bashrc"
		zshrcRel  = ".zshrc"
		fishRel   = ".config/fish/config.fish"
		appStay   = "stay"
		appOther  = "other"
		appMyst   = "mystery"
		keepLine  = "export KEEP=1"
		v1Bash    = "export STAY=v1"
		v2Bash    = "export STAY=v2"
		userOut   = "export USER_OWNED=1"
		v1Zsh     = "export STAY_ZSH=v1"
		v1Fish    = "set -gx STAY_FISH v1"
		v1Dir     = "~/stay-v1"
		v2Dir     = "~/stay-v2"
		keepDir   = "~/stay-keep"
		userLine  = "# user line\n"
		remPrefix = "  Remove from "
	)

	var (
		home string
		repo *mocks.MockRepository
	)

	readFile := func(rel string) string {
		GinkgoHelper()
		data, err := fs.ReadFile(os.DirFS(home), rel)
		Expect(err).NotTo(HaveOccurred())
		return string(data)
	}
	recorded := func(app string) rc.Actions {
		GinkgoHelper()
		actions, err := rc.Recorded(app)
		Expect(err).NotTo(HaveOccurred())
		return actions
	}

	BeforeEach(func() {
		original := sdk.NewPrivilegeResolver
		DeferCleanup(func() { sdk.NewPrivilegeResolver = original })
		sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver { return sdk.PrivilegeResolver{} }
		var err error
		home, err = filepath.EvalSymlinks(GinkgoT().TempDir())
		Expect(err).NotTo(HaveOccurred())
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv("SHELL", "/bin/bash")
		repo = mocks.NewMockRepository()
		Expect(os.WriteFile(filepath.Join(home, bashrcRel), []byte(userLine+userOut+"\n"), 0o600)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(home, zshrcRel), []byte(userLine), 0o600)).To(Succeed())
		Expect(os.MkdirAll(filepath.Join(home, ".config", "fish"), 0o750)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(home, fishRel), []byte(userLine), 0o600)).To(Succeed())
	})

	It("removes dropped shell_init and PATH lines across every shell while leaving kept and non-recorded lines alone", func(ctx SpecContext) {
		setupLine := "export FROM_SETUP=1"
		_, err := managed.Merge(filepath.Join(home, bashrcRel), []string{setupLine})
		Expect(err).NotTo(HaveOccurred())

		// v1 installs across bash, zsh, and fish; v1Bash is outside the block so
		// install doesn't add v1Bash via bash unless we use another line inside.
		v1Block := "export STAY_BLOCK=v1"
		Expect(rc.InstallHook(rc.WithShell(ctx, shellBash), appStay, types.InstallCommand{ShellInit: map[string]string{shellBash: v1Block}, Path: []string{v1Dir, keepDir}})).To(Succeed())
		Expect(rc.InstallHook(rc.WithShell(ctx, shellBash), appStay, types.InstallCommand{ShellInit: map[string]string{shellBash: keepLine}})).To(Succeed())
		Expect(rc.InstallHook(rc.WithShell(ctx, shellBash), appStay, types.InstallCommand{ShellInit: map[string]string{shellBash: setupLine}})).To(Succeed())
		Expect(rc.InstallHook(rc.WithShell(ctx, shellZsh), appStay, types.InstallCommand{ShellInit: map[string]string{shellZsh: v1Zsh}, Path: []string{v1Dir}})).To(Succeed())
		Expect(rc.InstallHook(rc.WithShell(ctx, shellFish), appStay, types.InstallCommand{ShellInit: map[string]string{shellFish: v1Fish}, Path: []string{v1Dir}})).To(Succeed())
		Expect(rc.InstallHook(rc.WithShell(ctx, shellBash), appStay, types.InstallCommand{ShellInit: map[string]string{shellBash: v2Bash}, Path: []string{v2Dir}})).To(Succeed())
		Expect(repo.AddApp(appStay)).To(Succeed())

		keepActions := rc.Actions{
			Init: map[string][]string{shellBash: {keepLine, v2Bash}},
			Dirs: []string{filepath.Join(home, "stay-keep"), v2Dir},
		}
		var emitted []string
		removed, err := rc.Take(ctx, repo, rc.TakeOptions{
			Name:   appStay,
			Remove: recorded(appStay),
			Keep:   keepActions,
			Emit:   func(line string) { emitted = append(emitted, line) },
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(removed).NotTo(BeEmpty())

		bashContent := readFile(bashrcRel)
		Expect(bashContent).To(HavePrefix(userLine + userOut + "\n"))
		Expect(bashContent).To(ContainSubstring(setupLine))
		Expect(bashContent).To(ContainSubstring(keepLine))
		Expect(bashContent).To(ContainSubstring("stay-keep"))
		Expect(bashContent).To(ContainSubstring(v2Bash))
		Expect(bashContent).To(ContainSubstring("stay-v2"))
		Expect(bashContent).NotTo(Or(ContainSubstring(v1Block), ContainSubstring("stay-v1")))

		Expect(readFile(zshrcRel)).To(Equal(userLine))
		Expect(readFile(fishRel)).To(Equal(userLine))
		Expect(emitted).To(ContainElement(remPrefix + filepath.Join(home, bashrcRel) + ": " + v1Block))
		Expect(emitted).To(ContainElement(remPrefix + filepath.Join(home, zshrcRel) + ": " + v1Zsh))
		Expect(emitted).To(ContainElement(remPrefix + filepath.Join(home, fishRel) + ": " + v1Fish))

		// Removed lines remain in appStay's record.
		Expect(recorded(appStay).Init[shellBash]).To(ContainElements(v1Block, keepLine, v2Bash))
		Expect(recorded(appStay).Init[shellZsh]).To(ContainElement(v1Zsh))
		Expect(recorded(appStay).Init[shellFish]).To(ContainElement(v1Fish))
		Expect(recorded(appStay).Dirs).To(ContainElements(v1Dir, keepDir, v2Dir))
	})

	It("hands over dropped lines declared by another tracked app and keeps lines when another app's definition is missing", func(ctx SpecContext) {
		sharedLine := "export SHARED=1"
		Expect(rc.InstallHook(ctx, appStay, types.InstallCommand{ShellInit: map[string]string{shellBash: sharedLine}, Path: []string{v1Dir}})).To(Succeed())
		Expect(rc.InstallHook(ctx, appOther, types.InstallCommand{ShellInit: map[string]string{shellBash: sharedLine}})).To(Succeed())
		Expect(repo.AddApp(appStay)).To(Succeed())
		Expect(repo.AddApp(appOther)).To(Succeed())

		Expect(recorded(appOther).Empty()).To(BeTrue(), "other did not add the already-present line")

		otherDecl := rc.Actions{Init: map[string][]string{shellBash: {sharedLine}}}
		var emitted []string
		_, err := rc.Take(ctx, repo, rc.TakeOptions{
			Name:   appStay,
			Remove: recorded(appStay),
			Keep:   rc.Actions{Init: map[string][]string{shellBash: {v2Bash}}},
			Resolve: func(name string) (rc.Actions, error) {
				if name == appOther {
					return otherDecl, nil
				}
				return rc.Actions{}, errors.New("unavailable")
			},
			Emit: func(line string) { emitted = append(emitted, line) },
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(readFile(bashrcRel)).To(And(ContainSubstring(sharedLine), Not(ContainSubstring("stay-v1"))))
		Expect(recorded(appOther).Init[shellBash]).To(Equal([]string{sharedLine}))
		Expect(emitted).NotTo(ContainElement(ContainSubstring(sharedLine)))

		// When another tracked app's definition is unavailable, lines stay and are reported.
		Expect(repo.AddApp(appMyst)).To(Succeed())
		before := readFile(bashrcRel)
		emitted = nil
		removed, err := rc.Take(ctx, repo, rc.TakeOptions{
			Name:   appOther,
			Remove: recorded(appOther),
			Resolve: func(name string) (rc.Actions, error) {
				if name == appStay {
					return rc.Actions{}, nil
				}
				return rc.Actions{}, errors.New("unavailable")
			},
			Emit: func(line string) { emitted = append(emitted, line) },
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(removed).To(BeNil())
		Expect(readFile(bashrcRel)).To(Equal(before))
		Expect(emitted).To(ContainElement("  Keep in " + filepath.Join(home, bashrcRel) + ", because the definition of " + appMyst + " is unavailable and it may need this line: " + sharedLine))
		Expect(recorded(appMyst).Init[shellBash]).To(Equal([]string{sharedLine}))
	})

	It("previews pre-record lines via RecordedForPreview without writing a record file", func(ctx SpecContext) {
		earlier := rc.Actions{Init: map[string][]string{shellBash: {v1Bash}}}
		preview, err := rc.RecordedForPreview(appStay, earlier)
		Expect(err).NotTo(HaveOccurred())
		Expect(preview).To(Equal(earlier))
		Expect(recorded(appStay).Empty()).To(BeTrue(), "preview must not create a record")

		Expect(rc.InstallHook(ctx, appStay, types.InstallCommand{ShellInit: map[string]string{shellBash: v2Bash}})).To(Succeed())
		Expect(rc.Register(appStay, rc.Actions{})).To(Succeed())
		preview, err = rc.RecordedForPreview(appStay, earlier)
		Expect(err).NotTo(HaveOccurred())
		Expect(preview.Init[shellBash]).To(Equal([]string{v2Bash}), "registered records ignore earlier")
	})
})
