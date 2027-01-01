package shellrc_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	rc "github.com/jameswlane/devex/apps/cli/internal/shellrc"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	managed "github.com/jameswlane/devex/packages/plugin-sdk/shellrc"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Aliases (#849)", func() {
	var home string
	files := map[string]string{"bash": ".bashrc", "zsh": ".zshrc", "fish": ".config/fish/config.fish"}
	entries := func(shell string) []string {
		GinkgoHelper()
		_, lines, err := managed.Read(filepath.Join(home, files[shell]))
		Expect(err).NotTo(HaveOccurred())
		return lines
	}
	hook := func(aliases map[string]string) types.InstallCommand { return types.InstallCommand{Alias: aliases} }
	declared := func(aliases map[string]string) rc.Actions {
		return rc.Declared([]types.InstallCommand{hook(aliases)})
	}

	BeforeEach(func() {
		original := sdk.NewPrivilegeResolver
		DeferCleanup(func() { sdk.NewPrivilegeResolver = original })
		sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver { return sdk.PrivilegeResolver{} }
		home = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv("SHELL", "/bin/bash")
	})

	DescribeTable("writes one quoted line for each alias, in the order of their names",
		func(ctx SpecContext, shell string, want []string) {
			_, err := rc.ApplyHook(rc.WithShell(ctx, shell), hook(map[string]string{"q": `echo 'a' \ "$HOME"`, "..": "cd .."}))
			Expect(err).NotTo(HaveOccurred())
			Expect(entries(shell)).To(Equal(want))
			Expect(os.ReadDir(home)).To(HaveLen(1), "only this shell's file")
		},
		Entry("bash", "bash", []string{`alias ..='cd ..'`, `alias q='echo '\''a'\'' \ "$HOME"'`}),
		Entry("zsh", "zsh", []string{`alias ..='cd ..'`, `alias q='echo '\''a'\'' \ "$HOME"'`}),
		Entry("fish", "fish", []string{`abbr -a -g -- .. 'cd ..'`, `abbr -a -g -- q 'echo \'a\' \\ "$HOME"'`}),
	)

	DescribeTable("gives the shell the exact value, and runs nothing of it while the file is read",
		func(ctx SpecContext, shell, show string) {
			binary, err := exec.LookPath(shell)
			if err != nil || runtime.GOOS == "windows" {
				Skip(shell + " is not available")
			}
			marker := filepath.Join(home, "ran")
			value := "echo 'it''s' \\ \\' \"$(touch " + marker + ")\" `touch " + marker + "`; end; touch " + marker + "; begin; }; touch " + marker + " #"
			_, err = rc.ApplyHook(rc.WithShell(ctx, shell), hook(map[string]string{"x": value}))
			Expect(err).NotTo(HaveOccurred())

			if shell == "zsh" { // the option changes what '' means inside quotes
				file := filepath.Join(home, files[shell])
				data, err := os.ReadFile(file)
				Expect(err).NotTo(HaveOccurred())
				Expect(os.WriteFile(file, append([]byte("setopt rc_quotes\n"), data...), 0o600)).To(Succeed())
			}
			cmd := exec.CommandContext(ctx, binary, "-ic", show)
			cmd.Env = append(os.Environ(), "HOME="+home, "ZDOTDIR="+home, "XDG_CONFIG_HOME="+filepath.Join(home, ".config"), "TERM=xterm")
			out, err := cmd.Output()
			Expect(err).NotTo(HaveOccurred())
			Expect(strings.TrimRight(string(out), "\n")).To(HaveSuffix(value))
			Expect(marker).NotTo(BeAnExistingFile())
		},
		// Not BASH_ALIASES: the bash 3.2 of macOS has none.
		Entry("bash", "bash", `quoted=$(alias x); eval "printf '%s\n' ${quoted#*=}"`),
		Entry("zsh", "zsh", `printf '%s\n' "${aliases[x]}"`),
		Entry("fish", "fish", `eval "set -l words "(abbr --show | string match -- '*-- x *'); printf '%s\n' $words[-1]`),
	)

	It("changes nothing the second time, and records and removes each alias in every shell", func(ctx SpecContext) {
		aliases := hook(map[string]string{"..": "cd ..", "g": "git"})
		for shell := range files {
			Expect(rc.InstallHook(rc.WithShell(ctx, shell), "demo", aliases)).To(Succeed())
			preview, err := rc.PreviewHook(rc.WithShell(ctx, shell), aliases)
			Expect(err).NotTo(HaveOccurred())
			Expect(preview.Actions).To(HaveExactElements(
				And(HaveField("Alias", ".."), HaveField("Present", true)), And(HaveField("Alias", "g"), HaveField("Present", true))))
			changed, err := rc.ApplyHook(rc.WithShell(ctx, shell), aliases)
			Expect(err).NotTo(HaveOccurred())
			Expect(changed).To(BeFalse())
		}
		recorded, err := rc.Recorded("demo")
		Expect(err).NotTo(HaveOccurred())
		for shell := range files {
			Expect(recorded.Init[shell]).To(Equal(declared(aliases.Alias).Init[shell]))
		}
		Expect(recorded.Init).To(HaveLen(len(files)))

		removed, err := rc.RemoveActions(ctx, declared(map[string]string{"g": "git"}), rc.Actions{}, false)
		Expect(err).NotTo(HaveOccurred())
		Expect(removed).To(HaveLen(3))
		Expect(entries("bash")).To(Equal([]string{"alias ..='cd ..'"}))
		Expect(entries("fish")).To(Equal([]string{"abbr -a -g -- .. 'cd ..'"}))
	})

	DescribeTable("leaves the user's own alias alone and doesn't count it as DevEx's",
		func(ctx SpecContext, shell, own string) {
			file := filepath.Join(home, files[shell])
			Expect(os.MkdirAll(filepath.Dir(file), 0o700)).To(Succeed())
			Expect(os.WriteFile(file, []byte(own+"\n"), 0o600)).To(Succeed())
			Expect(rc.InstallHook(rc.WithShell(ctx, shell), "demo", hook(map[string]string{"..": "cd .. && ls"}))).To(Succeed())
			Expect(os.ReadFile(file)).To(BeEquivalentTo(own + "\n"))
			recorded, err := rc.Recorded("demo")
			Expect(err).NotTo(HaveOccurred())
			Expect(recorded.Empty()).To(BeTrue())
		},
		Entry("bash", "bash", `alias ..="cd .."`),
		Entry("bash with --", "bash", `alias -- ..="cd .."`),
		Entry("fish alias", "fish", `alias .. 'cd ..'`),
		Entry("fish abbr", "fish", `abbr --add .. cd ..`),
		Entry("fish abbr with options", "fish", `abbr -a -g -- .. "cd .."`),
	)

	It("sees a change that is only spacing or quoting inside the value", func(ctx SpecContext) {
		for _, values := range [][2]string{{"printf 'a b'", "printf 'a  b'"}, {`cat "~/x"`, `cat "$HOME/x"`}} {
			addition, err := rc.NewHook(hook(map[string]string{"x": values[1], "same": "ls"}), declared(map[string]string{"x": values[0], "same": "ls"}))
			Expect(err).NotTo(HaveOccurred())
			Expect(addition.Alias).To(Equal(map[string]string{"x": values[1]}))

			Expect(rc.InstallHook(ctx, "demo", hook(map[string]string{"x": values[0]}))).To(Succeed())
			Expect(rc.InstallHook(ctx, "demo", addition)).To(Succeed())
			_, err = rc.RemoveActions(ctx, declared(map[string]string{"x": values[0]}), rc.Actions{}, false)
			Expect(err).NotTo(HaveOccurred())
			Expect(entries("bash")).To(Equal([]string{"alias x='" + strings.ReplaceAll(values[1], "'", `'\''`) + "'"}))
			_, err = rc.RemoveActions(ctx, declared(map[string]string{"x": values[1]}), rc.Actions{}, false)
			Expect(err).NotTo(HaveOccurred())
		}
	})

	It("writes nothing for a definition with an invalid alias", func(ctx SpecContext) {
		for _, name := range []string{"a b", "x=$(touch ran)", "case"} {
			Expect(rc.InstallHook(ctx, "demo", hook(map[string]string{name: "ls"}))).To(MatchError(ContainSubstring("invalid alias name")))
		}
		Expect(filepath.Join(home, ".bashrc")).NotTo(BeAnExistingFile())
	})
})
