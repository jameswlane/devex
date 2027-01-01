package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
	managed "github.com/jameswlane/devex/packages/plugin-sdk/shellrc"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func readTestFile(path string) string {
	data, err := os.ReadFile(path)
	Expect(err).NotTo(HaveOccurred())
	return string(data)
}

// previousGit is the real git runner, saved before each spec replaces it.
var previousGit func(context.Context, ...string) error

// resolvedTempDir returns a temporary directory without symlinks such as
// macOS's /var, because undo records store real paths.
func resolvedTempDir() string {
	dir, err := filepath.EvalSymlinks(GinkgoT().TempDir())
	Expect(err).NotTo(HaveOccurred())
	return dir
}

var defaultOptions = ohMyZshOptions{theme: defaultOhMyZshTheme, plugins: []string{"git"}}

var _ = Describe("oh-my-zsh install", func() {
	var (
		home  string
		calls [][]string
	)

	install := func(options ohMyZshOptions) (*ohMyZshResult, error) {
		return installOhMyZsh(context.Background(), home, options, sdk.NewChanges(false))
	}
	describe := func(options ohMyZshOptions) (sdk.Description, error) {
		changes := sdk.NewChanges(true)
		if _, err := installOhMyZsh(context.Background(), home, options, changes); err != nil {
			return sdk.Description{}, err
		}
		return changes.Description("tool-shell", ohMyZshCommand, []string{"install"}), nil
	}
	defaultsDir := func() string { return filepath.Join(devexpaths.ForHome(home).Data, "defaults", "zsh") }

	BeforeEach(func() {
		home = resolvedTempDir()
		testhost.SetHome(GinkgoT(), home)
		// Resolve HOME as an unelevated user even when the suite runs as root.
		resolver := sdk.NewPrivilegeResolver
		DeferCleanup(func() { sdk.NewPrivilegeResolver = resolver })
		sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
			account := func() (*user.User, error) { return &user.User{Username: "tester", Uid: "1000", HomeDir: home}, nil }
			return sdk.PrivilegeResolver{CurrentUser: account, LookupUser: func(string) (*user.User, error) { return account() }, Getenv: os.Getenv}
		}
		GinkgoT().Setenv("DEVEX_DATA_DIR", "")
		GinkgoT().Setenv("XDG_DATA_HOME", "")
		calls = nil
		previous := ohMyZshGit
		previousGit = previous
		ohMyZshGit = func(_ context.Context, args ...string) error {
			calls = append(calls, append([]string(nil), args...))
			if len(args) > 1 && args[len(args)-2] == "--detach" {
				return os.WriteFile(filepath.Join(home, ".oh-my-zsh", "oh-my-zsh.sh"), []byte("fake framework\n"), 0o600)
			}
			return nil
		}
		DeferCleanup(func() { ohMyZshGit = previous })
	})

	Describe("arguments", func() {
		It("defaults to robbyrussell with the git plugin", func() {
			Expect(resolveOhMyZshOptions(nil, []ShellItem{{ID: "install"}})).To(Equal(defaultOptions))
		})

		It("reads the theme and comma- or space-separated plugins", func() {
			raw, err := sdk.MarshalSettings(map[string]any{"theme": "agnoster", "plugins": "git,docker kubectl"})
			Expect(err).NotTo(HaveOccurred())
			options, err := resolveOhMyZshOptions(raw, []ShellItem{{ID: "install"}})
			Expect(err).NotTo(HaveOccurred())
			Expect(options).To(Equal(ohMyZshOptions{theme: "agnoster", plugins: []string{"git", "docker", "kubectl"}}))
		})

		It("reads plugins passed as a JSON array", func() {
			raw, err := sdk.MarshalSettings(map[string]any{"action": "install", "theme": "agnoster", "plugins": []string{"git", "docker"}})
			Expect(err).NotTo(HaveOccurred())
			options, err := resolveOhMyZshOptions(raw, nil)
			Expect(err).NotTo(HaveOccurred())
			Expect(options).To(Equal(ohMyZshOptions{theme: "agnoster", plugins: []string{"git", "docker"}}))
		})

		It("accepts a theme starting with dashes", func() {
			raw, err := sdk.MarshalSettings(map[string]any{"theme": "--odd"})
			Expect(err).NotTo(HaveOccurred())
			options, err := resolveOhMyZshOptions(raw, []ShellItem{{ID: "install"}})
			Expect(err).NotTo(HaveOccurred())
			Expect(options.theme).To(Equal("--odd"))
		})

		It("accepts an empty plugin list", func() {
			raw, err := sdk.MarshalSettings(map[string]any{"plugins": ""})
			Expect(err).NotTo(HaveOccurred())
			options, err := resolveOhMyZshOptions(raw, []ShellItem{{ID: "install"}})
			Expect(err).NotTo(HaveOccurred())
			Expect(options.plugins).To(BeEmpty())
		})

		It("ignores valid settings owned by other tool-shell commands", func() {
			raw, err := sdk.MarshalSettings(map[string]any{
				"shell":                 "zsh",
				"selected_shell":        "zsh",
				"backup_dir":            "/tmp/backups",
				"config_path":           "/tmp/config",
				"powershell_modules":    []any{"posh-git", map[string]any{"name": "Terminal-Icons", "version": "0.11.0"}},
				"powershell_repository": "PSGallery",
				"theme":                 "agnoster",
				"plugins":               "git,docker",
			})
			Expect(err).NotTo(HaveOccurred())
			options, err := resolveOhMyZshOptions(raw, []ShellItem{{ID: "install"}})
			Expect(err).NotTo(HaveOccurred())
			Expect(options).To(Equal(ohMyZshOptions{theme: "agnoster", plugins: []string{"git", "docker"}}))
		})

		DescribeTable("rejects malformed arguments",
			func(settings map[string]any, items []ShellItem) {
				var raw json.RawMessage
				if settings != nil {
					var err error
					raw, err = sdk.MarshalSettings(settings)
					Expect(err).NotTo(HaveOccurred())
				}
				_, err := resolveOhMyZshOptions(raw, items)
				Expect(err).To(MatchError(ContainSubstring("usage: oh-my-zsh install")))
			},
			Entry("no subcommand", nil, nil),
			Entry("other subcommand", nil, []ShellItem{{ID: "remove"}}),
			Entry("missing theme value", map[string]any{"theme": true}, []ShellItem{{ID: "install"}}),
			Entry("unknown option", map[string]any{"force": true}, []ShellItem{{ID: "install"}}),
			Entry("missing plugins value", map[string]any{"plugins": true}, []ShellItem{{ID: "install"}}),
		)
	})

	It("installs a pinned clone, writes one block, and backs up the rc file", func() {
		zshrc := filepath.Join(home, ".zshrc")
		original := "export EDITOR=vim\nalias mine='echo keep'\n"
		Expect(os.WriteFile(zshrc, []byte(original), 0o600)).To(Succeed())

		result, err := install(defaultOptions)
		Expect(err).NotTo(HaveOccurred())

		framework := filepath.Join(home, ".oh-my-zsh")
		Expect(calls).To(Equal([][]string{
			{"-C", framework, "init"},
			{"-C", framework, "remote", "add", "origin", ohMyZshRepository},
			{"-C", framework, "fetch", "--depth", "1", "origin", ohMyZshRevision},
			{"-C", framework, "checkout", "--detach", "FETCH_HEAD"},
		}))
		Expect(readTestFile(filepath.Join(framework, sdk.CreatedMarker))).To(Equal(sdk.CreatedMarkerContent(ohMyZshRevision)))
		content := readTestFile(zshrc)
		Expect(strings.Count(content, managed.Start)).To(Equal(1))
		Expect(content).To(HavePrefix(original))
		Expect(strings.Index(content, zshSourceEntry(filepath.Join(defaultsDir(), "rc"), home))).To(BeNumerically("<", strings.Index(content, `source "$ZSH/oh-my-zsh.sh"`)))
		Expect(content).To(ContainSubstring(`export ZSH="$HOME/.oh-my-zsh"`))
		Expect(content).To(ContainSubstring("ZSH_THEME='robbyrussell'"))
		Expect(content).To(ContainSubstring("plugins=(git)"))
		backups, err := filepath.Glob(zshrc + ".devex-bak-*")
		Expect(err).NotTo(HaveOccurred())
		Expect(backups).To(HaveLen(1))
		Expect(readTestFile(backups[0])).To(Equal(original))
		for _, name := range zshDefaultNames {
			Expect(filepath.Join(defaultsDir(), name)).To(BeAnExistingFile())
		}
		Expect(result.undo).To(HaveLen(5))
		Expect(result.undo[0]).To(Equal(undoRecord{Kind: undoKindOhMyZsh, Description: "Oh My Zsh clone " + framework, Path: framework, Value: ohMyZshRevision}))
		for i, name := range zshDefaultNames {
			record := result.undo[i+1]
			path := filepath.Join(defaultsDir(), name)
			Expect(record.Kind).To(Equal(undoKindCreatedFile))
			Expect(record.Path).To(Equal(path))
			Expect(record.Target).To(Equal(path))
			Expect(record.Root).To(Equal(defaultsDir()))
			Expect(record.Checksum).To(HaveLen(64))
		}
		Expect(result.changes).To(ContainElement("Oh My Zsh installed at " + framework + " (pinned commit " + ohMyZshRevision + ")"))
	})

	It("reuses an existing framework and user defaults without modifying them", func() {
		framework := filepath.Join(home, ".oh-my-zsh")
		Expect(os.MkdirAll(framework, 0o700)).To(Succeed())
		frameworkFile := filepath.Join(framework, "oh-my-zsh.sh")
		Expect(os.WriteFile(frameworkFile, []byte("user framework\n"), 0o600)).To(Succeed())
		defaultFile := filepath.Join(defaultsDir(), "aliases")
		Expect(os.MkdirAll(filepath.Dir(defaultFile), 0o700)).To(Succeed())
		Expect(os.WriteFile(defaultFile, []byte("user aliases\n"), 0o600)).To(Succeed())

		result, err := install(defaultOptions)
		Expect(err).NotTo(HaveOccurred())

		Expect(calls).To(BeEmpty())
		Expect(readTestFile(frameworkFile)).To(Equal("user framework\n"))
		Expect(readTestFile(defaultFile)).To(Equal("user aliases\n"))
		Expect(filepath.Join(framework, sdk.CreatedMarker)).NotTo(BeAnExistingFile())
		Expect(result.undo).To(HaveLen(3))
		for _, record := range result.undo {
			Expect(record.Kind).To(Equal(undoKindCreatedFile))
			Expect(record.Path).NotTo(Equal(defaultFile))
		}
	})

	It("changes nothing and describes nothing to change on a second run", func() {
		zshrc := filepath.Join(home, ".zshrc")
		Expect(os.WriteFile(zshrc, []byte("export MINE=1\n"), 0o600)).To(Succeed())
		_, err := install(defaultOptions)
		Expect(err).NotTo(HaveOccurred())
		first := readTestFile(zshrc)
		calls = nil

		description, err := describe(defaultOptions)
		Expect(err).NotTo(HaveOccurred())
		Expect(description.Validate()).To(Succeed())
		Expect(description.AlreadySatisfied).To(BeTrue())
		result, err := install(defaultOptions)
		Expect(err).NotTo(HaveOccurred())

		Expect(calls).To(BeEmpty())
		Expect(readTestFile(zshrc)).To(Equal(first))
		Expect(strings.Count(first, managed.Start)).To(Equal(1))
		backups, err := filepath.Glob(zshrc + ".devex-bak-*")
		Expect(err).NotTo(HaveOccurred())
		Expect(backups).To(HaveLen(1))
		Expect(result.undo).To(BeEmpty())
		Expect(result.changes).To(ContainElement("Bundled Zsh and Oh My Zsh rc configuration already up to date"))
	})

	It("describes the clone, destinations, managed entries, backup, and unchanged login shell without changing anything", func() {
		zshrc := filepath.Join(home, ".zshrc")
		Expect(os.WriteFile(zshrc, []byte("export MINE=1\n"), 0o600)).To(Succeed())

		description, err := describe(defaultOptions)

		Expect(err).NotTo(HaveOccurred())
		Expect(description.Validate()).To(Succeed())
		framework := filepath.Join(home, ".oh-my-zsh")
		Expect(description.Actions[0].Kind).To(Equal(sdk.ActionDownload))
		Expect(description.Actions[0].Target).To(Equal(framework))
		Expect(description.Actions[0].Detail).To(ContainSubstring(ohMyZshRevision))
		Expect(description.Actions[0].Detail).To(ContainSubstring("git fetch --depth 1"))
		Expect(description.Actions[0].Detail).To(ContainSubstring(ohMyZshRepository))
		Expect(description.Downloads).To(Equal([]sdk.PlannedDownload{{URL: "https://github.com/ohmyzsh/ohmyzsh.git", Detail: "pinned to commit " + ohMyZshRevision}}))
		for i, name := range zshDefaultNames {
			Expect(description.Actions[i+1]).To(Equal(sdk.PlannedAction{Kind: sdk.ActionFile, Target: filepath.Join(defaultsDir(), name), Scope: sdk.ScopeUser, Detail: "bundled Zsh default, created only if absent"}))
		}
		rcActions := description.Actions[5:]
		rcDetails := make([]string, 0, len(rcActions))
		for _, action := range rcActions {
			Expect(action.Target).To(Equal(zshrc))
			Expect(action.Scope).To(Equal(sdk.ScopeUser))
			rcDetails = append(rcDetails, action.Detail)
		}
		Expect(rcDetails).To(ContainElement("set in the DevEx block: plugins=(git)"))
		Expect(rcDetails).To(ContainElement(`set in the DevEx block: source "$ZSH/oh-my-zsh.sh"`))
		Expect(description.Notes).To(ContainElement(ContainSubstring(".zshrc.devex-bak-*")))
		Expect(description.Notes).To(ContainElement(ContainSubstring("History: keep 5,000 entries")))
		Expect(description.Notes).To(ContainElement(ContainSubstring("PATH: preserve existing entries")))
		Expect(description.Notes).To(ContainElement(ContainSubstring("Aliases: add shortcuts only when their external tools are installed")))
		Expect(description.Notes).To(ContainElement(ContainSubstring("Init: activate mise once; initialize zoxide and fzf only when installed")))
		Expect(description.Notes).To(ContainElement(loginShellNote))

		Expect(calls).To(BeEmpty())
		Expect(framework).NotTo(BeADirectory())
		Expect(defaultsDir()).NotTo(BeADirectory())
		Expect(readTestFile(zshrc)).To(Equal("export MINE=1\n"))
		backups, err := filepath.Glob(zshrc + ".devex-bak-*")
		Expect(err).NotTo(HaveOccurred())
		Expect(backups).To(BeEmpty())
	})

	It("installs a missing framework for an existing rc source line without changing the rc file", func() {
		zshrc := filepath.Join(home, ".zshrc")
		original := "export ZSH=\"$HOME/.oh-my-zsh\"\nsource \"$ZSH/oh-my-zsh.sh\"\n"
		Expect(os.WriteFile(zshrc, []byte(original), 0o600)).To(Succeed())

		description, err := describe(defaultOptions)
		Expect(err).NotTo(HaveOccurred())
		Expect(description.Actions).To(HaveLen(1))
		Expect(description.Actions[0].Target).To(Equal(filepath.Join(home, ".oh-my-zsh")))
		Expect(description.Notes).To(ContainElement(ContainSubstring("existing rc line will load it")))
		result, err := install(defaultOptions)
		Expect(err).NotTo(HaveOccurred())

		Expect(calls).To(HaveLen(4))
		Expect(readTestFile(zshrc)).To(Equal(original))
		Expect(defaultsDir()).NotTo(BeADirectory())
		Expect(result.changes).To(ContainElement(ContainSubstring("existing rc line will load it")))
	})

	It("replaces only owned entries when theme and plugins change and preserves tool-shell entries", func() {
		zshrc := filepath.Join(home, ".zshrc")
		toolEntries := []string{"autoload -U colors && colors", "alias ll='ls -la'"}
		_, err := managed.Apply(zshrc, toolEntries)
		Expect(err).NotTo(HaveOccurred())
		_, err = install(ohMyZshOptions{theme: "theme-a", plugins: []string{"git"}})
		Expect(err).NotTo(HaveOccurred())

		_, err = install(ohMyZshOptions{theme: "theme-b", plugins: []string{"git", "docker", "kubectl"}})
		Expect(err).NotTo(HaveOccurred())

		_, entries, err := managed.Read(zshrc)
		Expect(err).NotTo(HaveOccurred())
		expected := append(append([]string(nil), toolEntries...),
			zshSourceEntry(filepath.Join(defaultsDir(), "rc"), home),
			`export ZSH="$HOME/.oh-my-zsh"`,
			"ZSH_THEME='theme-b'",
			"plugins=(git docker kubectl)",
			`source "$ZSH/oh-my-zsh.sh"`,
		)
		Expect(entries).To(Equal(expected))
		content := readTestFile(zshrc)
		Expect(strings.Count(content, "ZSH_THEME=")).To(Equal(1))
		Expect(strings.Count(content, "plugins=(")).To(Equal(1))
		Expect(strings.Count(content, `source "$ZSH/oh-my-zsh.sh"`)).To(Equal(1))
	})

	DescribeTable("leaves a user's rc untouched when it already loads an installed Oh My Zsh",
		func(sourceLine string) {
			framework := filepath.Join(home, ".oh-my-zsh")
			Expect(os.MkdirAll(framework, 0o700)).To(Succeed())
			Expect(os.WriteFile(filepath.Join(framework, "oh-my-zsh.sh"), []byte("existing\n"), 0o600)).To(Succeed())
			zshrc := filepath.Join(home, ".zshrc")
			original := "export ZSH=\"$HOME/.oh-my-zsh\"\n" + sourceLine + "\nalias mine='keep'\n"
			Expect(os.WriteFile(zshrc, []byte(original), 0o600)).To(Succeed())

			description, err := describe(defaultOptions)
			Expect(err).NotTo(HaveOccurred())
			Expect(description.AlreadySatisfied).To(BeTrue())
			Expect(description.Notes).To(ContainElement("your ~/.zshrc already loads Oh My Zsh; it is left unchanged."))
			result, err := install(defaultOptions)
			Expect(err).NotTo(HaveOccurred())

			Expect(readTestFile(zshrc)).To(Equal(original))
			Expect(calls).To(BeEmpty())
			Expect(defaultsDir()).NotTo(BeADirectory())
			Expect(result.changes).To(ConsistOf("your ~/.zshrc already loads Oh My Zsh; it is left unchanged"))
		},
		Entry("source with an unquoted ZSH variable", `source $ZSH/oh-my-zsh.sh`),
		Entry("dot source with a quoted ZSH variable", `. "$ZSH/oh-my-zsh.sh"`),
		Entry("braced ZSH variable and trailing comment", `source "${ZSH}/oh-my-zsh.sh" # existing`),
		Entry("single-quoted HOME path", `source '$HOME/.oh-my-zsh/oh-my-zsh.sh'`),
		Entry("double-bracket conditional source", `[[ -f "$ZSH/oh-my-zsh.sh" ]] && source "$ZSH/oh-my-zsh.sh"`),
		Entry("single-bracket conditional dot source", `[ -f "$ZSH/oh-my-zsh.sh" ] && . "$ZSH/oh-my-zsh.sh"`),
		Entry("one-line if source", `if [ -f "$ZSH/oh-my-zsh.sh" ]; then source "$ZSH/oh-my-zsh.sh"; fi`),
		Entry("unclassifiable mention is conservative", `print -r -- "$ZSH/oh-my-zsh.sh"`),
	)

	It("uses DEVEX_DATA_DIR for deployed files and rc sourcing", func() {
		underHome := filepath.Join(home, "custom-data")
		GinkgoT().Setenv("DEVEX_DATA_DIR", underHome)
		plan, err := planOhMyZsh(home, defaultOptions)
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.defaultsDir).To(Equal(filepath.Join(underHome, "defaults", "zsh")))
		Expect(plan.rcEntries()[0]).To(Equal(`source "$HOME/custom-data/defaults/zsh/rc"`))

		outsideHome := resolvedTempDir()
		GinkgoT().Setenv("DEVEX_DATA_DIR", outsideHome)
		result, err := install(defaultOptions)
		Expect(err).NotTo(HaveOccurred())
		dir := filepath.Join(outsideHome, "defaults", "zsh")
		Expect(readTestFile(filepath.Join(home, ".zshrc"))).To(ContainSubstring("source " + shellSingleQuote(filepath.Join(dir, "rc"))))
		for _, name := range zshDefaultNames {
			Expect(filepath.Join(dir, name)).To(BeAnExistingFile())
		}
		Expect(filepath.Join(dir, "prompt")).NotTo(BeAnExistingFile())
		for _, record := range result.undo {
			if record.Kind == undoKindCreatedFile {
				Expect(record.Root).To(Equal(dir))
				Expect(record.Target).To(Equal(record.Path))
			}
		}
	})

	It("deploys zsh-syntax-valid defaults with safe PATH and guarded tool aliases", func(ctx SpecContext) {
		_, err := install(defaultOptions)
		Expect(err).NotTo(HaveOccurred())

		shell := readTestFile(filepath.Join(defaultsDir(), "shell"))
		Expect(shell).To(ContainSubstring(`case ":$PATH:" in`))
		Expect(shell).To(ContainSubstring(`$DEVEX_PATH/bin`))
		Expect(shell).To(ContainSubstring(`$HOME/.local/bin`))
		Expect(shell).To(ContainSubstring(`export DEVEX_PATH="${_devex_shell_dir:h:h}"`))
		Expect(shell).NotTo(ContainSubstring("./bin"))
		Expect(shell).NotTo(ContainSubstring("/usr/local/sbin"))
		Expect(shell).NotTo(ContainSubstring("set +h"))
		Expect(shell).NotTo(ContainSubstring("/home/$USER"))
		init := readTestFile(filepath.Join(defaultsDir(), "init"))
		Expect(strings.Count(shell+init, "mise activate")).To(Equal(1))
		Expect(init).NotTo(ContainSubstring("oh-my-posh"))

		aliases := readTestFile(filepath.Join(defaultsDir(), "aliases"))
		for _, tool := range []string{"eza", "fzf", "batcat", "fdfind", "nvim", "git", "docker", "rails", "bat", "lazygit", "lazydocker"} {
			Expect(aliases).To(ContainSubstring("command -v " + tool))
		}
		rc := readTestFile(filepath.Join(defaultsDir(), "rc"))
		Expect(rc).To(ContainSubstring(`${${(%):-%x}:A:h}`))
		Expect(rc).NotTo(ContainSubstring(".local/share"))
		Expect(rc).NotTo(ContainSubstring("prompt"))

		// Only the syntax check needs a zsh binary; the checks above always run.
		zsh, err := exec.LookPath("zsh")
		if err != nil {
			Skip("zsh is not installed; skipped only the zsh -n syntax check")
		}
		for _, name := range zshDefaultNames {
			output, err := exec.CommandContext(ctx, zsh, "-n", filepath.Join(defaultsDir(), name)).CombinedOutput()
			Expect(err).NotTo(HaveOccurred(), "%s: %s", name, output)
		}
	})

	DescribeTable("rejects invalid choices before changing anything",
		func(options ohMyZshOptions, message string) {
			_, describeErr := describe(options)
			_, installErr := install(options)
			Expect(describeErr).To(MatchError(message))
			Expect(installErr).To(MatchError(message))
			Expect(calls).To(BeEmpty())
			Expect(os.ReadDir(home)).To(BeEmpty())
		},
		Entry("plugin name", ohMyZshOptions{theme: "robbyrussell", plugins: []string{"git", "bad;name"}}, `invalid Oh My Zsh plugin "bad;name": use letters, digits, dots, underscores, or hyphens`),
		Entry("theme with a newline", ohMyZshOptions{theme: "a\nb"}, "setup.oh_my_zsh.theme must not contain newlines"),
	)

	It("reports the clone it made when a later step fails, so undo can remove it", func() {
		clone := ohMyZshGit
		ohMyZshGit = func(ctx context.Context, args ...string) error {
			if err := clone(ctx, args...); err != nil || args[len(args)-2] != "--detach" {
				return err
			}
			// Something takes the defaults directory while the clone runs.
			Expect(os.MkdirAll(filepath.Dir(defaultsDir()), 0o700)).To(Succeed())
			return os.WriteFile(defaultsDir(), []byte("not a directory"), 0o600)
		}

		req := sdktest.NewRequest(ohMyZshCommand).
			Item(sdk.PackagesItem{ID: "install", Packages: []string{"install"}}).
			Build()
		resp, err := sdktest.RunProvider(context.Background(), NewShellPlugin(), req)
		Expect(err).To(MatchError(ContainSubstring("create bundled Zsh directory")))
		Expect(resp.Results).To(HaveLen(1))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusFailed))
		Expect(resp.Results[0].Error).To(ContainSubstring("create bundled Zsh directory"))

		var data map[string]any
		Expect(json.Unmarshal(resp.Results[0].Data, &data)).To(Succeed())
		undo, ok := data["undo"].([]any)
		Expect(ok).To(BeTrue())
		Expect(undo).To(HaveLen(1))
		Expect(undo[0]).To(HaveKeyWithValue("kind", undoKindOhMyZsh))
		Expect(filepath.Join(home, ".oh-my-zsh", sdk.CreatedMarker)).To(BeAnExistingFile())
	})

	It("removes an interrupted clone when its context is cancelled", func() {
		ctx, cancel := context.WithCancel(context.Background())
		ohMyZshGit = func(gitCtx context.Context, args ...string) error {
			if args[2] == "fetch" {
				cancel()
				<-gitCtx.Done()
				return gitCtx.Err()
			}
			return nil
		}
		req := sdktest.NewRequest(ohMyZshCommand).
			Item(sdk.PackagesItem{ID: "install", Packages: []string{"install"}}).
			Build()
		_, err := sdktest.RunProvider(ctx, NewShellPlugin(), req)
		Expect(err).To(MatchError(ContainSubstring(context.Canceled.Error())))
		Expect(filepath.Join(home, ".oh-my-zsh")).NotTo(BeADirectory())
	})

	It("does not preview rc edits the user's own lines already make", func() {
		framework := filepath.Join(home, ".oh-my-zsh")
		Expect(os.MkdirAll(framework, 0o700)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(framework, "oh-my-zsh.sh"), []byte("existing\n"), 0o600)).To(Succeed())
		zshrc := filepath.Join(home, ".zshrc")
		Expect(os.WriteFile(zshrc, []byte(`export ZSH="$HOME/.oh-my-zsh"`+"\n"), 0o600)).To(Succeed())

		first, err := describe(defaultOptions)
		Expect(err).NotTo(HaveOccurred())
		for _, action := range first.Actions {
			Expect(action.Detail).NotTo(ContainSubstring("export ZSH="))
		}
		_, err = install(defaultOptions)
		Expect(err).NotTo(HaveOccurred())
		second, err := describe(defaultOptions)

		Expect(err).NotTo(HaveOccurred())
		Expect(second.AlreadySatisfied).To(BeTrue(), "%v", second.Actions)
	})

	It("runs git without variables that point it at another repository", func() {
		if runtime.GOOS == "windows" {
			Skip("the fake git is a POSIX shell script")
		}
		ohMyZshGit = previousGit
		bin := GinkgoT().TempDir()
		seen := filepath.Join(bin, "seen")
		Expect(os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\necho \"GIT_DIR=$GIT_DIR GIT_WORK_TREE=$GIT_WORK_TREE\" >> "+seen+"\n"), 0o700)).To(Succeed())
		GinkgoT().Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		GinkgoT().Setenv("GIT_DIR", filepath.Join(home, "other", ".git"))
		GinkgoT().Setenv("GIT_WORK_TREE", filepath.Join(home, "other"))

		Expect(ohMyZshGit(context.Background(), "-C", home, "init")).To(Succeed())

		Expect(readTestFile(seen)).To(Equal("GIT_DIR= GIT_WORK_TREE=\n"))
	})

	It("names the symlink target as the backup location for a linked .zshrc", func() {
		target := filepath.Join(home, "dotfiles", "zshrc")
		Expect(os.MkdirAll(filepath.Dir(target), 0o700)).To(Succeed())
		Expect(os.WriteFile(target, []byte("export MINE=1\n"), 0o600)).To(Succeed())
		testhost.Symlink(GinkgoT(), target, filepath.Join(home, ".zshrc"))
		resolved, err := filepath.EvalSymlinks(target)
		Expect(err).NotTo(HaveOccurred())

		description, err := describe(defaultOptions)
		Expect(err).NotTo(HaveOccurred())
		result, err := install(defaultOptions)
		Expect(err).NotTo(HaveOccurred())

		Expect(description.Notes).To(ContainElement(ContainSubstring("backed up as " + resolved + ".devex-bak-*")))
		Expect(result.changes).To(ContainElement(ContainSubstring("first-write backup uses " + resolved + ".devex-bak-*")))
		backups, err := filepath.Glob(resolved + ".devex-bak-*")
		Expect(err).NotTo(HaveOccurred())
		Expect(backups).To(HaveLen(1))
	})

	It("refuses a framework path that is not a directory", func() {
		Expect(os.WriteFile(filepath.Join(home, ".oh-my-zsh"), []byte("collision"), 0o600)).To(Succeed())
		_, err := install(defaultOptions)
		Expect(err).To(MatchError(ContainSubstring("exists but is not an Oh My Zsh directory")))
		Expect(os.ReadDir(home)).To(HaveLen(1))
	})

	It("removes an incomplete clone when git fails", func() {
		ohMyZshGit = func(_ context.Context, args ...string) error {
			if args[2] == "fetch" {
				return os.ErrDeadlineExceeded
			}
			return nil
		}
		_, err := install(defaultOptions)
		Expect(err).To(MatchError(ContainSubstring("install pinned Oh My Zsh")))
		Expect(filepath.Join(home, ".oh-my-zsh")).NotTo(BeADirectory())
		Expect(filepath.Join(home, ".zshrc")).NotTo(BeAnExistingFile())
	})

	DescribeTable("rejects a conflicting ZSH assignment before cloning or writing files",
		func(assignment string, alternateExists bool) {
			alternate := filepath.Join(home, "alternate-oh-my-zsh")
			if alternateExists {
				Expect(os.MkdirAll(alternate, 0o700)).To(Succeed())
				Expect(os.WriteFile(filepath.Join(alternate, "oh-my-zsh.sh"), []byte("alternate\n"), 0o600)).To(Succeed())
			}
			zshrc := filepath.Join(home, ".zshrc")
			original := assignment + "\nalias mine='keep'\n"
			Expect(os.WriteFile(zshrc, []byte(original), 0o600)).To(Succeed())

			_, describeErr := describe(defaultOptions)
			_, installErr := install(defaultOptions)

			Expect(describeErr).To(MatchError(ContainSubstring("conflicting ZSH assignment")))
			Expect(installErr).To(MatchError(ContainSubstring("conflicting ZSH assignment")))
			Expect(readTestFile(zshrc)).To(Equal(original))
			Expect(filepath.Join(home, ".oh-my-zsh")).NotTo(BeADirectory())
			Expect(defaultsDir()).NotTo(BeADirectory())
		},
		Entry("missing alternate installation", `export ZSH="$HOME/alternate-oh-my-zsh"`, false),
		Entry("existing alternate installation", `ZSH="${HOME}/alternate-oh-my-zsh"`, true),
		Entry("literal single-quoted HOME", `export ZSH='$HOME/.oh-my-zsh'`, false),
		Entry("literal single-quoted tilde", `export ZSH='~/.oh-my-zsh'`, false),
	)

	for _, frameworkExists := range []bool{false, true} {
		contextName := "with a missing local framework"
		if frameworkExists {
			contextName = "with an existing local framework"
		}
		Context(contextName, func() {
			DescribeTable("rejects parent-traversal ZSH assignments before cloning or writing files",
				func(form string, alternateExists bool) {
					other := resolvedTempDir()
					Expect(os.MkdirAll(filepath.Join(other, "deep"), 0o700)).To(Succeed())
					testhost.Symlink(GinkgoT(), filepath.Join(other, "deep"), filepath.Join(home, "link"))
					if frameworkExists {
						Expect(os.MkdirAll(filepath.Join(home, ".oh-my-zsh"), 0o700)).To(Succeed())
						Expect(os.WriteFile(filepath.Join(home, ".oh-my-zsh", "oh-my-zsh.sh"), []byte("local\n"), 0o600)).To(Succeed())
					}
					alternate := filepath.Join(other, ".oh-my-zsh")
					if alternateExists {
						Expect(os.MkdirAll(alternate, 0o700)).To(Succeed())
						Expect(os.WriteFile(filepath.Join(alternate, "oh-my-zsh.sh"), []byte("alternate\n"), 0o600)).To(Succeed())
						resolved, err := filepath.EvalSymlinks(home + "/link/../.oh-my-zsh")
						Expect(err).NotTo(HaveOccurred())
						Expect(resolved).To(Equal(alternate))
					}
					assignment := strings.ReplaceAll(form, "ABSOLUTE", home)
					zshrc := filepath.Join(home, ".zshrc")
					original := assignment + "\nalias mine='keep'\n"
					Expect(os.WriteFile(zshrc, []byte(original), 0o600)).To(Succeed())
					before, err := os.ReadDir(home)
					Expect(err).NotTo(HaveOccurred())

					_, describeErr := describe(defaultOptions)
					_, installErr := install(defaultOptions)

					Expect(describeErr).To(MatchError(ContainSubstring("conflicting ZSH assignment")))
					Expect(installErr).To(MatchError(ContainSubstring("conflicting ZSH assignment")))
					Expect(calls).To(BeEmpty())
					Expect(readTestFile(zshrc)).To(Equal(original))
					after, err := os.ReadDir(home)
					Expect(err).NotTo(HaveOccurred())
					Expect(after).To(Equal(before), "no clone, default directory, or rc backup may be created")
					if frameworkExists {
						Expect(readTestFile(filepath.Join(home, ".oh-my-zsh", "oh-my-zsh.sh"))).To(Equal("local\n"))
					}
					if alternateExists {
						Expect(readTestFile(filepath.Join(alternate, "oh-my-zsh.sh"))).To(Equal("alternate\n"))
					} else {
						Expect(alternate).NotTo(BeADirectory())
					}
				},
				Entry("double HOME missing alternate", `export ZSH="$HOME/link/../.oh-my-zsh"`, false),
				Entry("double HOME existing alternate", `export ZSH="$HOME/link/../.oh-my-zsh"`, true),
				Entry("double braced HOME missing alternate", `ZSH="${HOME}/link/../.oh-my-zsh"`, false),
				Entry("double braced HOME existing alternate", `ZSH="${HOME}/link/../.oh-my-zsh"`, true),
				Entry("unquoted HOME missing alternate", `ZSH=$HOME/link/../.oh-my-zsh`, false),
				Entry("unquoted HOME existing alternate", `ZSH=$HOME/link/../.oh-my-zsh`, true),
				Entry("unquoted tilde missing alternate", `ZSH=~/link/../.oh-my-zsh`, false),
				Entry("unquoted tilde existing alternate", `ZSH=~/link/../.oh-my-zsh`, true),
				Entry("single absolute missing alternate", `export ZSH='ABSOLUTE/link/../.oh-my-zsh'`, false),
				Entry("single absolute existing alternate", `export ZSH='ABSOLUTE/link/../.oh-my-zsh'`, true),
				Entry("unquoted absolute missing alternate", `ZSH=ABSOLUTE/link/../.oh-my-zsh`, false),
				Entry("unquoted absolute existing alternate", `ZSH=ABSOLUTE/link/../.oh-my-zsh`, true),
			)
		})
	}

	DescribeTable("accepts assignments that resolve to the validated framework",
		func(quoting string) {
			framework := filepath.Join(home, ".oh-my-zsh")
			Expect(os.MkdirAll(framework, 0o700)).To(Succeed())
			Expect(os.WriteFile(filepath.Join(framework, "oh-my-zsh.sh"), []byte("framework\n"), 0o600)).To(Succeed())
			assignment := `export ZSH="$HOME/.oh-my-zsh"`
			switch quoting {
			case "single-absolute":
				assignment = "export ZSH='" + framework + "'"
			case "double-braced-home":
				assignment = `export ZSH="${HOME}/.oh-my-zsh"`
			case "unquoted-home":
				assignment = `export ZSH=$HOME/.oh-my-zsh`
			case "unquoted-tilde":
				assignment = `export ZSH=~/.oh-my-zsh`
			case "unquoted-absolute":
				assignment = "export ZSH=" + framework
			case "double-absolute":
				assignment = `export ZSH="` + filepath.ToSlash(framework) + `"`
			case "dot-alias":
				assignment = `export ZSH="$HOME/./.oh-my-zsh/."`
			}
			zshrc := filepath.Join(home, ".zshrc")
			Expect(os.WriteFile(zshrc, []byte(assignment+"\n"), 0o600)).To(Succeed())

			_, err := install(defaultOptions)
			Expect(err).NotTo(HaveOccurred())
			content := readTestFile(zshrc)
			Expect(content).To(ContainSubstring(assignment))
			Expect(content).To(ContainSubstring(`source "$ZSH/oh-my-zsh.sh"`))
			Expect(strings.Count(content, "export ZSH=")).To(Equal(1))
		},
		Entry("double-quoted HOME", "double-home"),
		Entry("single-quoted absolute path", "single-absolute"),
		Entry("double-quoted braced HOME", "double-braced-home"),
		Entry("unquoted HOME", "unquoted-home"),
		Entry("unquoted tilde", "unquoted-tilde"),
		Entry("unquoted absolute path", "unquoted-absolute"),
		Entry("double-quoted absolute path", "double-absolute"),
		Entry("safe dot alias", "dot-alias"),
	)

	Describe("the plugin command", func() {
		It("describes only oh-my-zsh install", func() {
			_, err := sdktest.DescribeProvider(context.Background(), NewShellPlugin(), sdktest.NewRequest("setup").Build())
			Expect(err).To(MatchError(sdk.ErrDescribeUnsupported))
		})

		It("tells the CLI that describe names what oh-my-zsh downloads, and nothing for an installed framework (#1540)", func() {
			resp, err := sdktest.RunProvider(context.Background(), NewShellPlugin(), sdktest.NewRequest(sdk.CommandSchema).Build())
			Expect(err).NotTo(HaveOccurred())
			var doc sdk.ConfigSchema
			Expect(json.Unmarshal(resp.Results[0].Data, &doc)).To(Succeed())
			Expect(doc.Properties.Item).To(HaveKeyWithValue(sdk.AnnotationDescribedSources, ConsistOf(ohMyZshCommand, psModulesCommand)))

			framework := filepath.Join(home, ".oh-my-zsh")
			Expect(os.Mkdir(framework, 0o750)).To(Succeed())
			Expect(os.WriteFile(filepath.Join(framework, "oh-my-zsh.sh"), nil, 0o600)).To(Succeed())
			description, err := describe(defaultOptions)
			Expect(err).NotTo(HaveOccurred())
			Expect(description.Actions).NotTo(BeEmpty())
			Expect(description.Downloads).To(BeEmpty())
		})

		It("describes through the plugin with HOME's state", func() {
			req := sdktest.NewRequest(ohMyZshCommand).
				Item(sdk.PackagesItem{ID: "install", Packages: []string{"install"}}).
				Settings(map[string]any{"plugins": "git,docker"}).
				Build()
			description, err := sdktest.DescribeProvider(context.Background(), NewShellPlugin(), req)
			Expect(err).NotTo(HaveOccurred())
			Expect(description.Validate()).To(Succeed())
			Expect(description.Plugin).To(Equal("tool-shell"))
			Expect(description.Actions[0].Target).To(Equal(filepath.Join(home, ".oh-my-zsh")))
			Expect(calls).To(BeEmpty())
		})

		It("honors dry_run without cloning or writing files", func() {
			req := sdktest.NewRequest(ohMyZshCommand).
				Item(sdk.PackagesItem{ID: "install", Packages: []string{"install"}}).
				Settings(map[string]any{"theme": "robbyrussell", "plugins": "git"}).
				DryRun(true).
				Build()
			resp, err := sdktest.RunProvider(context.Background(), NewShellPlugin(), req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(1))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusPlanned))
			Expect(calls).To(BeEmpty())
			Expect(filepath.Join(home, ".oh-my-zsh")).NotTo(BeADirectory())
		})

		It("rejects bad plugin names with its own message, not the generic argument check", func() {
			req := sdktest.NewRequest(ohMyZshCommand).
				Item(sdk.PackagesItem{ID: "install", Packages: []string{"install"}}).
				Settings(map[string]any{"plugins": "git,bad;name"}).
				Build()
			_, err := sdktest.RunProvider(context.Background(), NewShellPlugin(), req)
			Expect(err).To(MatchError(ContainSubstring(`invalid Oh My Zsh plugin "bad;name": use letters, digits, dots, underscores, or hyphens`)))
			Expect(os.ReadDir(home)).To(BeEmpty())
		})

		It("reports changes and undo records in the v2 result data", func() {
			req := sdktest.NewRequest(ohMyZshCommand).
				Item(sdk.PackagesItem{ID: "install", Packages: []string{"install"}}).
				Settings(map[string]any{"theme": "robbyrussell", "plugins": "git"}).
				Build()
			resp, err := sdktest.RunProvider(context.Background(), NewShellPlugin(), req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(1))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
			Expect(resp.Results[0].Changes).To(HaveLen(5))

			var data map[string]any
			Expect(json.Unmarshal(resp.Results[0].Data, &data)).To(Succeed())
			Expect(data["changes"]).To(ContainElement(ContainSubstring("Oh My Zsh installed at")))
			undo, ok := data["undo"].([]any)
			Expect(ok).To(BeTrue())
			Expect(undo).To(HaveLen(5))
			Expect(undo[0]).To(HaveKeyWithValue("kind", undoKindOhMyZsh))
			Expect(undo[1]).To(HaveKeyWithValue("kind", undoKindCreatedFile))
		})
	})
})
