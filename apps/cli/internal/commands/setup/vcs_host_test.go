package setup

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/setupundo"
	"golang.org/x/crypto/ssh"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
	"github.com/jameswlane/devex/packages/plugin-sdk/vcshost"
)

var _ = Describe("vcs-host setup", func() {
	var model *SetupModel
	var calls []string
	var signedOut bool
	var host string
	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		for _, dir := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "XDG_STATE_HOME", "XDG_RUNTIME_DIR"} {
			GinkgoT().Setenv(dir, filepath.Join(home, dir))
		}
		ubuntu := platform.DetectionResult{OS: "linux", Distribution: "ubuntu", Version: "24.04", Architecture: "amd64"}
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(types.PinCatalogArchForTesting("amd64"))
		DeferCleanup(types.PinCatalogPlatformForTesting(ubuntu))
		settings := config.CrossPlatformSettings{HomeDir: home}
		Expect(config.WriteDefaultConfig(settings.GetConfigDir())).To(Succeed())
		loaded, err := config.LoadCrossPlatformSettingsContext(context.Background(), home)
		Expect(err).NotTo(HaveOccurred())
		model = &SetupModel{repo: mocks.NewMockRepository(), settings: loaded, system: SystemInfo{detectedPlatform: ubuntu}, selections: UISelections{skipDefaultApps: true}}
		calls = nil
		signedOut = false
		host = "github"
	})
	selectHost := func(name string) {
		host = name
		viper.Set("stack", map[string]any{"vcs-host": name})
		model.selections.stack = configuredStack()
	}
	executor := configurationExecutorFunc(func(_ context.Context, plugin string, req sdk.Request, opts sdk.PluginRunOptions) (sdk.Response, error) {
		Expect(plugin).To(Equal("tool-" + host))
		calls = append(calls, req.Command)
		result := sdk.Result{Status: sdk.StatusInstalled}
		report := vcshost.Report{}
		if req.Command == "ensure-installed" {
			report.Hosts = []string{host + ".com"}
		} else {
			Expect(string(req.Settings)).To(MatchJSON(`{"hosts":["` + host + `.com"]}`))
		}
		switch req.Command {
		case "auth":
			Expect(opts.IO.Stdin).To(BeIdenticalTo(os.Stdin))
			Expect(opts.IO.Stdout).To(BeIdenticalTo(os.Stdout))
		case "auth-status":
			Expect(opts.IO.Stdin).To(BeNil())
			Expect(req.Options.Unattended).To(BeTrue())
			if signedOut {
				report.NextStep = "sign in with gh auth login, then rerun devex setup"
				result.Status = sdk.StatusSkipped
			}
		case "ssh-key":
			Expect(req.Items).To(HaveLen(1))
			Expect(string(req.Items[0])).To(MatchJSON(`{"id":"` + host + `.com","path":"/tmp/id.pub"}`))
			report.Undo = []vcshost.Undo{{Service: vcshost.Service(host), Host: host + ".com", KeyID: 19, Digest: strings.Repeat("a", 64)}}
		}
		result.Data, _ = json.Marshal(report)
		return sdk.Response{Results: []sdk.Result{result}}, nil
	})
	It("leaves an unset host alone and offers only manifest choices", func(ctx SpecContext) {
		Expect(stackRows(model.settings)).To(ContainElement(stackRow{role: "vcs-host", choices: []string{"", "github", "gitlab"}}))
		Expect(model.configureVCSHost(ctx, executor)).To(Succeed())
		Expect(calls).To(BeEmpty())
		Expect(model.hostPreview()).To(BeEmpty())
		Expect(model.installPlan()).To(BeEmpty())
	})
	DescribeTable("plans and executes the selected provider in order", func(ctx SpecContext, name, app, method string) {
		original := dependencyPresentCheck
		DeferCleanup(func() { dependencyPresentCheck = original })
		dependencyPresentCheck = func(types.Repository, types.CrossPlatformApp, string) bool { return true }
		selectHost(name)
		model.git.sshMode = "existing"
		model.git.sshPath = "/tmp/id"
		plan := model.installPlan()
		Expect(joinPlanChannelErrors(plan)).To(Succeed())
		Expect(plan).To(HaveLen(1))
		Expect(plan[0].app.Name).To(Equal(app))
		Expect(plan[0].app.SelectedOption().Provider).To(Equal(method))
		preview := model.renderInstallPlan()
		for _, word := range []string{app, "ensure-installed", "auth", "ssh-key", "/tmp/id.pub", "setup-git"} {
			Expect(preview).To(ContainSubstring(word))
		}
		Expect(model.configureVCSHost(sdk.WithUnattended(ctx), executor)).To(Succeed())
		Expect(calls).To(Equal([]string{"ensure-installed", "auth-status", "ssh-key", "setup-git"}))
		Expect(model.systemUndo.changes).To(HaveLen(1))
		Expect(model.systemUndo.changes[0].HostChange.KeyID).To(Equal(int64(19)))
	}, Entry("GitHub", "github", "GitHub CLI", "apt"), Entry("GitLab", "gitlab", "GitLab CLI", "deb"))
	It("plans GitHub CLI without curl or gpg, which its apt repository does not need (#1271)", func() {
		original := dependencyPresentCheck
		DeferCleanup(func() { dependencyPresentCheck = original })
		dependencyPresentCheck = func(types.Repository, types.CrossPlatformApp, string) bool { return false }
		selectHost("github")
		plan := model.installPlan()
		Expect(joinPlanChannelErrors(plan)).To(Succeed())
		names := make([]string, 0, len(plan))
		for _, item := range plan {
			names = append(names, item.app.Name)
		}
		Expect(names).To(Equal([]string{"GitHub CLI"}))
	})
	It("keeps --channel off host prerequisites when setup installs an application list", func() {
		selectHost("github")
		model.selections.skipDefaultApps = false
		viper.Set("channel", "docker")
		apps, err := model.gitHostPrerequisiteApps()
		Expect(err).NotTo(HaveOccurred())
		Expect(apps).To(ContainElement(HaveField("Name", "GitHub CLI")))
	})
	It("hands an interactive sign-in to the terminal and skips an unselected key", func(ctx SpecContext) {
		selectHost("github")
		original := hostTerminal
		hostTerminal = func(context.Context) bool { return true }
		DeferCleanup(func() { hostTerminal = original })
		Expect(model.configureVCSHost(ctx, executor)).To(Succeed())
		Expect(calls).To(Equal([]string{"ensure-installed", "auth", "setup-git"}))
	})
	It("skips signed-out CI hosts and prints a next step", func(ctx SpecContext) {
		selectHost("github")
		GinkgoT().Setenv("CI", "true")
		signedOut = true
		model.git.sshMode = "existing"
		Expect(model.configureVCSHost(ctx, executor)).To(Succeed())
		Expect(calls).To(Equal([]string{"ensure-installed", "auth-status"}))
		Expect(model.renderSetupHints()).To(ContainSubstring("sign in with gh auth login, then rerun devex setup"))
	})
	It("runs no host step in a dry run", func(ctx SpecContext) {
		selectHost("github")
		model.git.sshMode = "existing"
		viper.Set("dry-run", true)
		Expect(model.configureVCSHost(ctx, executor)).To(Succeed())
		Expect(calls).To(BeEmpty())
		Expect(model.systemUndo.changes).To(BeEmpty())
	})
	It("stops before authentication when verification fails", func(ctx SpecContext) {
		selectHost("github")
		fail := configurationExecutorFunc(func(_ context.Context, _ string, req sdk.Request, _ sdk.PluginRunOptions) (sdk.Response, error) {
			calls = append(calls, req.Command)
			return sdk.Response{}, errors.New("gh missing from PATH")
		})
		Expect(model.configureVCSHost(ctx, fail)).To(MatchError(ContainSubstring("missing from PATH")))
		Expect(calls).To(Equal([]string{"ensure-installed"}))
	})
	It("plans a required default only once and blocks an unavailable requirement", func() {
		selectHost("github")
		model.selections.skipDefaultApps = false
		count := 0
		for _, item := range model.installPlan() {
			if item.app.Name == "GitHub CLI" {
				count++
			}
		}
		Expect(count).To(Equal(1))
		model.settings = config.CrossPlatformSettings{}
		Expect(joinPlanChannelErrors(model.installPlan())).To(MatchError(ContainSubstring("requires GitHub CLI")))
	})
})

// Exercise the private request/response files as well as the typed API.
// In particular the SDK requires a matching result ID for each item.
var _ = Describe("vcs-host plugin transport", func() {
	DescribeTable("round trips key and helper undo through installed plugins", func(ctx SpecContext, name, binary string) {
		if runtime.GOOS != "linux" {
			Skip("Linux SSH setup fixture")
		}
		viper.Reset()
		DeferCleanup(viper.Reset)
		paths, err := exec.CommandContext(ctx, "go", "env", "GOPATH", "GOMODCACHE", "GOCACHE").Output()
		Expect(err).NotTo(HaveOccurred())
		caches := strings.Split(strings.TrimSpace(string(paths)), "\n")
		Expect(caches).To(HaveLen(3))
		home := testhost.TempDir(GinkgoT())
		testhelper.SetProfileEnv(GinkgoT(), home)
		for _, key := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME", "XDG_RUNTIME_DIR", "GH_CONFIG_DIR", "GLAB_CONFIG_DIR", "DEVEX_DATA_DIR", "DEVEX_CONFIG_DIR"} {
			GinkgoT().Setenv(key, filepath.Join(home, key))
		}
		global := filepath.Join(home, ".gitconfig")
		GinkgoT().Setenv("GIT_CONFIG_GLOBAL", global)
		GinkgoT().Setenv("DEVEX_UNATTENDED", "1")
		plugins, err := bootstrap.NewPluginBootstrap(true)
		Expect(err).NotTo(HaveOccurred())
		plugin := "tool-" + name
		dir := plugins.GetManager().GetPluginDir()
		Expect(os.MkdirAll(dir, 0700)).To(Succeed())
		build := exec.CommandContext(ctx, "go", "build", "-o", filepath.Join(dir, "devex-plugin-"+plugin), ".")
		build.Dir = filepath.Join(setupRepoRoot(), "packages", plugin)
		build.Env = append(os.Environ(), "GOPATH="+caches[0], "GOMODCACHE="+caches[1], "GOCACHE="+caches[2])
		output, err := build.CombinedOutput()
		Expect(err).NotTo(HaveOccurred(), string(output))
		plugins.SetPluginSettings(map[string]map[string]any{plugin: {"hosts": []string{"git.example.org"}, "ssh_key_title": "Test machine"}})
		git, err := exec.LookPath("git")
		Expect(err).NotTo(HaveOccurred())
		Expect(os.Symlink(git, filepath.Join(home, "git"))).To(Succeed())
		GinkgoT().Setenv("PATH", home)
		public, _, err := ed25519.GenerateKey(rand.Reader)
		Expect(err).NotTo(HaveOccurred())
		key, err := ssh.NewPublicKey(public)
		Expect(err).NotTo(HaveOccurred())
		GinkgoT().Setenv("PUBLIC", strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key))))
		Expect(os.WriteFile(filepath.Join(home, "id.pub"), ssh.MarshalAuthorizedKey(key), 0600)).To(Succeed())
		fake := `#!/bin/sh
set -eu
case "$1 $2" in
 "auth status") echo 'SECRET' >&2; test "$4" = git.example.org ;;
 "ssh-key list")
    if test -f "$HOME/added"; then
      if test "$0" = "$HOME/gh";then
        printf 'key\t%s\tdate\t41\tauthentication\n' "$PUBLIC"
      else
        printf '[{"id":41,"key":"%s"}]' "$PUBLIC"
      fi
    elif test "$0" = "$HOME/glab"; then echo '[]'; fi ;;
 "ssh-key add") test "$5" = "Test machine"; : > "$HOME/added" ;;
 "auth setup-git") git config --global credential.https://git.example.org.helper '!gh auth git-credential' ;;
 "ssh-key delete") test "$3" = 41; : > "$HOME/deleted" ;;
 *) exit 4 ;;
esac
`
		Expect(os.WriteFile(filepath.Join(home, binary), []byte(fake), 0700)).To(Succeed())
		viper.Set("stack", map[string]any{"vcs-host": name})
		model := &SetupModel{selections: UISelections{stack: configuredStack()}, git: GitConfiguration{sshMode: "existing", sshPath: filepath.Join(home, "id")}}
		Expect(model.configureVCSHost(ctx, plugins)).To(Succeed())
		Expect(model.systemUndo.changes).To(HaveLen(2))
		record, err := setupundo.Encode(model.systemUndo.changes)
		Expect(err).NotTo(HaveOccurred())
		Expect(record).NotTo(ContainSubstring("SECRET"))
		Expect(record).NotTo(ContainSubstring(os.Getenv("PUBLIC")))
		changes, err := setupundo.Decode(record)
		Expect(err).NotTo(HaveOccurred())
		Expect(restoreChanges(ctx, setupundo.ExecRunner, home, changes)).To(Succeed())
		Expect(filepath.Join(home, "deleted")).To(BeAnExistingFile())
		configBytes, err := os.ReadFile(global)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(configBytes)).NotTo(ContainSubstring("auth git-credential"))
	}, Entry("GitHub", "github", "gh"), Entry("GitLab", "gitlab", "glab"))
})
