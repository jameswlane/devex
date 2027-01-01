//go:build linux

package setup

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/commands/status"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/gitplugin"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/undo"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
	managed "github.com/jameswlane/devex/packages/plugin-sdk/shellrc"
)

var _ = Describe("Setup undo record", func() {
	It("records shell rc and Git identity changes that devex undo reverses", func(ctx SpecContext) {
		// Build with the caller's Go caches: under the temp HOME, Go would
		// download modules into read-only files that the cleanup cannot remove.
		goEnv, err := exec.CommandContext(ctx, "go", "env", "GOPATH", "GOMODCACHE", "GOCACHE").Output()
		Expect(err).NotTo(HaveOccurred())
		goPaths := strings.Fields(string(goEnv))
		Expect(goPaths).To(HaveLen(3))
		home := testhost.TempDir(GinkgoT())
		testhelper.SetProfileEnv(GinkgoT(), home)
		for _, key := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "DEVEX_DATA_DIR", "DEVEX_CONFIG_DIR"} {
			GinkgoT().Setenv(key, filepath.Join(home, key))
		}
		global := filepath.Join(home, "gitconfig")
		GinkgoT().Setenv("GIT_CONFIG_GLOBAL", global)
		Expect(os.WriteFile(global, []byte("[user]\n name = Old Name\n[core]\n excludesfile = /missing-ignore-file\n[alias]\n co = commit-old\n"), 0600)).To(Succeed())
		plugins, err := bootstrap.NewPluginBootstrap(true)
		Expect(err).NotTo(HaveOccurred())
		dir := plugins.GetManager().GetPluginDir()
		Expect(os.MkdirAll(dir, 0750)).To(Succeed())
		cmd := exec.CommandContext(ctx, "go", "build", "-o", filepath.Join(dir, "devex-plugin-tool-git"), ".")
		cmd.Dir = filepath.Join(setupRepoRoot(), "packages/tool-git")
		cmd.Env = append(os.Environ(), "GOPATH="+goPaths[0], "GOMODCACHE="+goPaths[1], "GOCACHE="+goPaths[2])
		out, err := cmd.CombinedOutput()
		Expect(err).NotTo(HaveOccurred(), string(out))
		readGlobalGitIdentity = gitplugin.ReadIdentity
		app := &types.AppConfig{}
		app.Name = "git"
		Expect(status.RunHealthCheck(ctx, app)).To(Equal("healthy"))
		Expect(status.CheckFileIntegrity(ctx, app)).To(ContainElement("Global gitignore file missing: /missing-ignore-file"))
		bashrc := filepath.Join(home, ".bashrc")
		Expect(os.WriteFile(bashrc, []byte("export EDITOR=vim\n"), 0o600)).To(Succeed())

		model := &SetupModel{settings: config.CrossPlatformSettings{HomeDir: home}}
		model.loadGitIdentity(ctx)
		Expect(model.git.gitFullName).To(Equal("Old Name"))
		Expect(model.git.gitEmail).To(BeEmpty())
		model.git.gitFullName = "New Name"
		model.git.gitEmail = "new@example.com"
		configDir := filepath.Join(home, "source")
		Expect(os.MkdirAll(filepath.Join(configDir, "system"), 0750)).To(Succeed())
		raw, err := os.ReadFile(filepath.Join(setupRepoRoot(), "apps/cli/config/system/git.yaml"))
		Expect(err).NotTo(HaveOccurred())
		extraSettings := string(raw) + "  init.defaultBranch: main\n  url.git@github.com:.insteadOf: https://github.com/\n  credential.helper: '!gh auth git-credential'\n"
		Expect(os.WriteFile(filepath.Join(configDir, "system", "git.yaml"), []byte(extraSettings), 0600)).To(Succeed())
		model.settings, err = config.LoadConfigDirs(ctx, home, []string{configDir}, config.FileApplicationLoader{})
		Expect(err).NotTo(HaveOccurred())
		Expect(model.settings.Dotfiles.Git).To(HaveLen(1))
		plan := model.renderInstallPlan()
		Expect(plan).To(And(
			ContainSubstring("Apply missing Git aliases from system/git.yaml. Existing values are kept."),
			ContainSubstring("Apply missing Git settings from system/git.yaml. Existing values are kept."),
			ContainSubstring("credential.helper = !gh auth git-credential"),
			ContainSubstring("init.defaultBranch = main"),
			ContainSubstring("pull.rebase = true"),
			ContainSubstring("url.git@github.com:.insteadOf = https://github.com/"),
		))
		model.beginSystemUndo(ctx)
		_, err = managed.Apply(bashrc, []string{"export CLICOLOR=1"})
		Expect(err).NotTo(HaveOccurred())
		Expect(model.handleGitConfiguration(ctx, plugins)).To(Succeed())
		Expect(gitplugin.ReadIdentity(ctx)).To(Equal(gitplugin.Identity{Name: "New Name", Email: "new@example.com", NameSet: true, EmailSet: true}))
		configured, err := os.ReadFile(global)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(configured)).To(And(ContainSubstring("co = commit-old"), ContainSubstring("br = branch"),
			ContainSubstring("ci = commit"), ContainSubstring("st = status"), ContainSubstring("rebase = true"),
			ContainSubstring("defaultBranch = main"), ContainSubstring(`[url "git@github.com:"]`),
			ContainSubstring("insteadOf = https://github.com/"), ContainSubstring("helper = !gh auth git-credential")))
		model.finishSystemUndo()

		var undoLine string
		for _, change := range model.installation.getChanges() {
			if strings.HasPrefix(change, "Undo the setup changes with: devex undo setup-") {
				undoLine = change
			}
		}
		Expect(undoLine).NotTo(BeEmpty(), "changes: %v", model.installation.getChanges())

		// Later edits to both Git and DevEx configuration must survive undo.
		Expect(exec.CommandContext(ctx, "git", "config", "--global", "alias.st", "status --short").Run()).To(Succeed())
		Expect(exec.CommandContext(ctx, "git", "config", "--global", "init.defaultBranch", "develop").Run()).To(Succeed())
		configFile := filepath.Join(devexpaths.ForHome(home).Config, "config", "applications.yaml")
		Expect(os.WriteFile(configFile, []byte("later-user-edit\n"), 0o600)).To(Succeed())

		result, err := undoNewest(undo.NewUndoManager(devexpaths.ForHome(home).Config), false)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Success).To(BeTrue())
		restored, err := os.ReadFile(global)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(restored)).To(ContainSubstring("co = commit-old"))
		Expect(string(restored)).To(ContainSubstring("st = status --short"))
		Expect(string(restored)).To(ContainSubstring("defaultBranch = develop"))
		Expect(string(restored)).NotTo(MatchRegexp(`(?m)^\s*(br|ci|rebase|insteadOf|helper)\s*=`))
		Expect(result.Message).To(And(
			ContainSubstring("Restored 10 setup changes"),
			ContainSubstring("Preserved global Git init.defaultBranch because it changed after setup"),
			ContainSubstring("Preserved global Git alias.st because it changed after setup"),
		))

		data, err := os.ReadFile(bashrc)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).To(Equal("export EDITOR=vim\n"))
		edited, err := os.ReadFile(configFile)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(edited)).To(Equal("later-user-edit\n"))
		Expect(gitplugin.ReadIdentity(ctx)).To(Equal(gitplugin.Identity{Name: "Old Name", NameSet: true}))

		// The bundled dynamic action is a boolean. Only Git answers belong on the wire.
		action := types.StepAction{Type: types.ActionTypeConfigure, Params: map[string]any{"configure_git": true}}
		state := types.SetupState{Answers: map[string]any{"git_full_name": "Dynamic", "git_email": "d@example.com", "unrelated": make(chan int)}}
		executor := ActionExecutor{settings: model.settings, pluginBootstrap: plugins}
		Expect(executor.Execute(ctx, &action, &state)).To(Succeed())
		Expect(gitplugin.ReadIdentity(ctx)).To(Equal(gitplugin.Identity{Name: "Dynamic", Email: "d@example.com", NameSet: true, EmailSet: true}))

		// A preview can run before installation. Retrying the read during automated
		// setup must keep an identity that was invisible at preview time.
		retry := SetupModel{git: GitConfiguration{automated: true, identityUnknown: true, gitFullName: "Default", gitEmail: "default@example.com"}}
		Expect(retry.handleGitConfiguration(ctx, plugins)).To(Succeed())
		Expect(retry.systemUndo.changes).To(BeEmpty())
		Expect(gitplugin.ReadIdentity(ctx)).To(Equal(gitplugin.Identity{Name: "Dynamic", Email: "d@example.com", NameSet: true, EmailSet: true}))

		// Setup applies only what Confirmation listed, so a plugins.yaml block
		// must not add aliases, settings or recommended defaults.
		plugins.SetPluginSettings(map[string]map[string]any{"tool-git": {"defaults": true, "aliases": map[string]any{"zz": "unlisted"}, "settings": map[string]any{"core.pager": "unlisted"}}})
		unlisted := SetupModel{settings: config.CrossPlatformSettings{HomeDir: home}}
		unlisted.settings.Dotfiles.Git = []types.GitConfig{{Aliases: map[string]string{"sw": "switch"}}, {Settings: types.GitSettings{"init.defaultBranch": "main"}}}
		Expect(unlisted.handleGitConfiguration(ctx, plugins)).To(Succeed())
		configured, err = os.ReadFile(global)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(configured)).To(And(ContainSubstring("sw = switch"), Not(ContainSubstring("unlisted")), Not(ContainSubstring("colorMoved"))))

		// A custom workflow's Git changes join its single undo operation.
		Expect(executor.RecordUndo()).To(HavePrefix("Undo the setup changes with: devex undo setup-"))
		Expect(executor.RecordUndo()).To(BeEmpty())
		result, err = undoNewest(undo.NewUndoManager(devexpaths.ForHome(home).Config), false)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Success).To(BeTrue())
		Expect(gitplugin.ReadIdentity(ctx)).To(Equal(gitplugin.Identity{Name: "Old Name", NameSet: true}))
	})

	It("reports unavailable and outdated providers without running an old command", func(ctx SpecContext) {
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv("DEVEX_DATA_DIR", home)
		dir := filepath.Join(home, "plugins")
		Expect(os.MkdirAll(dir, 0750)).To(Succeed())
		app := &types.AppConfig{}
		app.Name = "Git"
		Expect(status.RunHealthCheck(ctx, app)).To(ContainSubstring("tool-git is not installed"))
		Expect(status.CheckFileIntegrity(ctx, app)).To(ContainElement(ContainSubstring("tool-git is not installed")))
		stub := `#!/bin/sh
if [ "$1" = "--plugin-info" ]; then
 echo '{"api_version":2,"name":"tool-git","version":"0.5.0","commands":[{"name":"setup"}]}'
else
 exit 1
fi
`
		Expect(os.WriteFile(filepath.Join(dir, "devex-plugin-tool-git"), []byte(stub), 0700)).To(Succeed())
		Expect(status.RunHealthCheck(ctx, app)).To(ContainSubstring("older than the required 0.6.0"))
		plugins, err := bootstrap.NewPluginBootstrap(true)
		Expect(err).NotTo(HaveOccurred())
		model := SetupModel{git: GitConfiguration{gitFullName: "User"}}
		Expect(model.handleGitConfiguration(ctx, plugins)).To(MatchError(ContainSubstring("older than the required 0.6.0")))
	})

	It("records nothing when setup changed no system settings or files", func(ctx SpecContext) {
		sdktest.NewRecorder(GinkgoT(), "git")
		model := &SetupModel{settings: config.CrossPlatformSettings{HomeDir: os.Getenv("HOME")}}
		model.beginSystemUndo(ctx)
		model.finishSystemUndo()
		Expect(model.installation.getChanges()).To(BeEmpty())
	})
})
