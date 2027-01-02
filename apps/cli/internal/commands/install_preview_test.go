package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/inventory"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/shellrc"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

const installPreviewConfig = `applications:
  - name: demo
    description: Shows its hooks
    category: Utilities
    hooks:
      pre_install:
        - shell: |
            echo pre > "$HOME/pre"
            echo done
        - {shell: "DEMO_TOKEN=hunter2-value true", scope: system}
      post_install:
        - shell_init: {bash: export DEMO=1, zsh: export DEMO=zsh}
          path: [~/.demo/bin]
        - copy: {source: $HOME/from, destination: $HOME/to}
    install:
      - provider: script
        platforms: [linux]
        script: {options: {command: "true", uninstall_command: "true"}}
  - name: present
    description: Its program is on PATH
    category: Utilities
    verify: {binary: devex-preview-tool}
    hooks:
      post_install:
        - shell: echo never
    install:
      - provider: curlpipe
        platforms: [linux]
        curlpipe: {url: "https://example.com/present.sh"}
  - name: missing
    description: Its program is not on PATH
    category: Utilities
    verify: {binary: devex-preview-missing}
    install:
      - provider: curlpipe
        platforms: [linux]
        curlpipe: {url: "https://example.com/missing.sh"}
`

// previewBrewPlugin answers that "listed" is installed and logs each request.
const previewBrewPlugin = `#!/bin/sh
if [ "$1" = --plugin-info ]; then
 echo '{"name":"package-manager-brew","version":"1.0.0","api_version":2,"provides":["brew"],"schemas":["item"],"commands":[{"name":"install"},{"name":"is-installed"}]}'
 exit 0
fi
cat "$2" >> "$HOME/requests.log"; echo >> "$HOME/requests.log"
if grep -q '"command":"schema"' "$2"; then
 echo '{"type":"result","item":"schema","status":"installed","data":{"properties":{"item":{"type":"object"}}}}' > "$4"
else
 echo '{"type":"result","item":"listed","status":"installed"}' > "$4"
fi
`

var _ = Describe("Install dry run parity", func() {
	var (
		home, configFile, bashrc string
		repo                     *mocks.MockRepository
		out, errOut              bytes.Buffer
	)

	run := func(args ...string) error {
		out.Reset()
		errOut.Reset()
		viper.Reset()
		cmd := newRootCmd("test", repo, config.CrossPlatformSettings{HomeDir: home}, rootOptions{})
		cmd.SetOut(&out)
		cmd.SetErr(&errOut)
		cmd.SetArgs(append(args, "--dry-run", "--non-interactive", "--config", configFile))
		return cmd.Execute()
	}
	jsonApps := func(args ...string) (apps map[string]plannedInstall, digest string) {
		GinkgoHelper()
		Expect(run(append([]string{"install", "--format", "json"}, args...)...)).To(Succeed())
		var plan struct {
			Apps   []plannedInstall `json:"apps"`
			Digest string           `json:"digest"`
		}
		Expect(json.Unmarshal(out.Bytes(), &plan)).To(Succeed(), out.String())
		apps = map[string]plannedInstall{}
		for _, app := range plan.Apps {
			apps[app.Name] = app
		}
		return apps, plan.Digest
	}

	BeforeEach(func() {
		DeferCleanup(viper.Reset)
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{OS: "linux", Distribution: "ubuntu", Version: "24.04"}))
		home = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv("SHELL", "/bin/bash")
		GinkgoT().Setenv("DEVEX_DISABLE_UPDATE_CHECK", "true")
		// Any download from the plugin registry would fail the run.
		GinkgoT().Setenv("DEVEX_PLUGIN_REGISTRY_URL", "http://127.0.0.1:1")
		bashrc = filepath.Join(home, ".bashrc")
		bin := GinkgoT().TempDir()
		tool := "devex-preview-tool"
		if runtime.GOOS == "windows" {
			tool += ".exe"
		}
		Expect(os.WriteFile(filepath.Join(bin, tool), []byte("#!/bin/sh\n"), 0o755)).To(Succeed())
		GinkgoT().Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		configFile = filepath.Join(GinkgoT().TempDir(), "config.yaml")
		Expect(os.WriteFile(configFile, []byte(installPreviewConfig), 0o600)).To(Succeed())
		repo = mocks.NewMockRepository()
		out.Reset()
	})

	DescribeTable("shows what every hook does and where shell lines go (#1409)", func(command string) {
		Expect(run(command)).To(Succeed())
		text := out.String()
		Expect(text).To(ContainSubstring("  Pre-install hook:\n    | echo pre > \"$HOME/pre\"\n    | echo done\n"))
		Expect(text).To(MatchRegexp(`Pre-install hook \(scope=system, elevation required=(true|false)\): DEMO_TOKEN=\[REDACTED\] true`))
		Expect(text).To(ContainSubstring("  Post-install shell_init: add export DEMO=1 to " + bashrc + "\n"))
		Expect(text).To(ContainSubstring("  Post-install PATH: add ~/.demo/bin to " + bashrc + "\n"))
		Expect(text).To(ContainSubstring(`| case ":$PATH:" in *":$HOME/.demo/bin:"*) ;; *) export PATH="$HOME/.demo/bin:$PATH" ;; esac`))
		Expect(text).To(ContainSubstring("  Post-install copy: " + home + "/from -> " + home + "/to\n"))
		Expect(text).NotTo(Or(ContainSubstring("hunter2"), ContainSubstring("DEMO=zsh")))
		Expect(bashrc).NotTo(BeAnExistingFile())
	},
		Entry("install", "install"),
		Entry("setup with an applications list", "setup"),
	)

	It("puts the same hook details in the JSON plan (#1409)", func() {
		apps, _ := jsonApps()
		for i := range apps["demo"].Hooks {
			apps["demo"].Hooks[i].Elevate = false // depends on the account that runs the specs
		}
		Expect(apps["demo"].Hooks).To(Equal([]tui.HookStep{
			{Stage: "pre_install", Action: "shell", Scope: "user", Command: "echo pre > \"$HOME/pre\"\necho done\n"},
			{Stage: "pre_install", Action: "shell", Scope: "system", Command: "DEMO_TOKEN=[REDACTED] true"},
			{Stage: "post_install", Action: "shell_init", Scope: "user", Line: "export DEMO=1", File: bashrc},
			{Stage: "post_install", Action: "path", Scope: "user", Line: "~/.demo/bin", File: bashrc},
			{Stage: "post_install", Action: "copy", Scope: "user", Source: home + "/from", Destination: home + "/to"},
		}))
		Expect(out.String()).NotTo(ContainSubstring("hunter2"))
	})

	It("says where a hook would fail when no supported shell is set", func() {
		GinkgoT().Setenv("SHELL", "/bin/tcsh")
		Expect(run("install", "demo")).To(Succeed())
		Expect(out.String()).To(ContainSubstring(`would fail: cannot apply shell actions: unsupported or unset shell "tcsh"`))
	})

	It("lists the applications a real run skips and keeps unfinished ones in the plan (#1501)", func() {
		Expect(run("install")).To(Succeed())
		Expect(out.String()).To(ContainSubstring("Already installed: present\n"))
		Expect(out.String()).NotTo(Or(ContainSubstring("Would install present"), ContainSubstring("echo never")))
		Expect(out.String()).To(ContainSubstring("Would install missing"))

		// The real run reaches the same decision through the package batch.
		installers.EnableTestMode()
		batch, err := tui.PreparePackageBatch(context.Background(), []types.CrossPlatformApp{{
			Name: "present", Description: "d", Category: "Utilities", Verify: types.Verify{Binary: "devex-preview-tool"},
			Install: []types.InstallOption{{Provider: "curlpipe", Config: map[string]any{"url": "https://example.com/present.sh"}}},
		}}, repo, config.CrossPlatformSettings{HomeDir: home})
		Expect(err).NotTo(HaveOccurred())
		Expect(batch.Preinstalled).To(HaveKey("present"))
		installers.DisableTestMode()

		Expect(tui.RecordLifecycle(repo, "present", false)).To(Succeed())
		Expect(run("install")).To(Succeed())
		Expect(out.String()).To(ContainSubstring("Would install present"))
		Expect(out.String()).To(ContainSubstring("Post-install hook: echo never"))
		Expect(out.String()).NotTo(ContainSubstring("Already installed"))
	})

	It("marks skipped applications in the JSON plan and keeps the digest (#1501)", func() {
		apps, installedDigest := jsonApps()
		Expect(apps["present"].AlreadyInstalled).To(BeTrue())
		Expect(apps["present"].Effects).To(BeEmpty())
		Expect(apps["present"].Hooks).To(BeEmpty())
		Expect(apps["missing"].AlreadyInstalled).To(BeFalse())
		Expect(apps["missing"].Effects).NotTo(BeEmpty())

		Expect(tui.RecordLifecycle(repo, "present", false)).To(Succeed())
		apps, digest := jsonApps()
		Expect(apps["present"].AlreadyInstalled).To(BeFalse())
		Expect(apps["present"].Hooks).To(HaveLen(1))
		Expect(digest).To(Equal(installedDigest))
	})

	It("keeps installed applications in the plan of a rollback run, which reinstalls them", func() {
		Expect(run("install", "--rollback-on-failure")).To(Succeed())
		Expect(out.String()).To(ContainSubstring("Would install present"))
	})

	It("asks only the plugins on disk when it may not fetch any (#1501)", func() {
		if runtime.GOOS == "windows" {
			Skip("requires POSIX executable scripts")
		}
		var requests atomic.Int32
		registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			requests.Add(1)
			w.WriteHeader(http.StatusNotFound)
		}))
		DeferCleanup(registry.Close)
		GinkgoT().Setenv("DEVEX_PLUGIN_REGISTRY_URL", registry.URL)
		plugins := sdk.PathsForHome(home).Plugins()
		Expect(os.MkdirAll(plugins, 0o755)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(plugins, "devex-plugin-package-manager-brew"), []byte(previewBrewPlugin), 0o755)).To(Succeed())

		app := func(name string) types.CrossPlatformApp {
			return types.CrossPlatformApp{Name: name, Description: "d", Category: "Utilities", Install: []types.InstallOption{{Provider: "brew", Config: map[string]any{"packages": []string{name}}}}}
		}
		Expect(previewInstallationWithSettings(context.Background(), []types.CrossPlatformApp{app("listed"), app("absent")}, repo, config.CrossPlatformSettings{}, nil, &out, nil)).To(Succeed())
		Expect(out.String()).To(ContainSubstring("Already installed: listed\n"))
		Expect(out.String()).To(ContainSubstring("Would install absent"))

		// Without its plugin on disk, an application stays in the plan.
		out.Reset()
		Expect(os.RemoveAll(plugins)).To(Succeed())
		Expect(previewInstallationWithSettings(context.Background(), []types.CrossPlatformApp{app("listed")}, repo, config.CrossPlatformSettings{}, nil, &out, nil)).To(Succeed())
		Expect(out.String()).To(ContainSubstring("Would install listed"))
		Expect(plugins).NotTo(BeADirectory())
		Expect(requests.Load()).To(BeZero())

		log, err := os.ReadFile(filepath.Join(home, "requests.log"))
		Expect(err).NotTo(HaveOccurred())
		for _, line := range strings.Split(strings.TrimSpace(string(log)), "\n") {
			if line != "" {
				Expect(line).To(Or(ContainSubstring(`"command":"is-installed"`), ContainSubstring(`"command":"schema"`)))
			}
		}
	})

	Describe("applications DevEx tracks in a manager without an installed list", func() {
		app := func(name string) types.CrossPlatformApp {
			return types.CrossPlatformApp{Name: name, Description: "d", Category: "Utilities", Install: []types.InstallOption{{Provider: "dnf", Config: map[string]any{"packages": []string{name}}}}}
		}
		preview := func(apps ...types.CrossPlatformApp) string {
			GinkgoHelper()
			out.Reset()
			viper.Set("non-interactive", true)
			Expect(previewInstallationWithSettings(context.Background(), apps, repo, config.CrossPlatformSettings{}, nil, &out, nil)).To(Succeed())
			return out.String()
		}
		BeforeEach(func() {
			original := nativeApplicationInstalled
			DeferCleanup(func() { nativeApplicationInstalled = original })
			nativeApplicationInstalled = func(context.Context, types.CrossPlatformApp) (bool, error) { return true, nil }
			DeferCleanup(installers.UsePluginBootstrap(nil))
		})

		It("skips a tracked one, as the plain run does", func() {
			Expect(preview(app("tree"))).To(ContainSubstring("Would install tree"))
			Expect(repo.AddApp("tree")).To(Succeed())
			Expect(preview(app("tree"))).To(ContainSubstring("Already installed: tree"))
			Expect(tui.RecordLifecycle(repo, "tree", false)).To(Succeed())
			Expect(preview(app("tree"))).To(ContainSubstring("Would install tree"))
		})

		It("does not ask in the TUI, which has no such check", func() {
			for _, key := range []string{"CI", "GITHUB_ACTIONS", "GITLAB_CI"} {
				GinkgoT().Setenv(key, "")
			}
			GinkgoT().Setenv("TERM", "xterm")
			Expect(repo.AddApp("tree")).To(Succeed())
			out.Reset()
			viper.Reset()
			Expect(previewInstallationWithSettings(context.Background(), []types.CrossPlatformApp{app("tree")}, repo, config.CrossPlatformSettings{}, nil, &out, nil)).To(Succeed())
			Expect(out.String()).To(ContainSubstring("Would install tree"))
		})
	})

	It("quotes control characters so a hook can't change the terminal", func() {
		lines := tui.HookStep{Stage: "pre_install", Action: "shell", Command: "echo \x1b[2J"}.Lines()
		Expect(strings.Join(lines, "")).To(ContainSubstring(`\x1b[2J`))
	})

	Describe("details of the hook steps", func() {
		scriptApp := func(post ...types.InstallCommand) types.CrossPlatformApp {
			return types.CrossPlatformApp{Name: "tool", Description: "d", Category: "Utilities", Install: []types.InstallOption{{Provider: "script", Config: map[string]any{"command": "true"}, Hooks: types.Hooks{PostInstall: post}}}}
		}

		It("redacts the startup file and a rejected scope", func() {
			var preview tui.HookPreview
			_, post, err := preview.Steps(context.Background(), scriptApp(types.InstallCommand{ShellInit: map[string]string{"bash": "export A=1"}}),
				map[string]map[string]any{"tool-shell": {"secret_dir": home}})
			Expect(err).NotTo(HaveOccurred())
			Expect(post).To(HaveLen(1))
			Expect(post[0].File).To(Equal("[REDACTED]" + string(filepath.Separator) + ".bashrc"))

			_, _, err = preview.Steps(context.Background(), scriptApp(types.InstallCommand{Shell: "true", Scope: "token=hunter2"}), nil)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).NotTo(ContainSubstring("hunter2"))
		})

		It("counts lines that differ only in spacing as one, as the DevEx block does", func() {
			var preview tui.HookPreview
			_, post, err := preview.Steps(context.Background(), scriptApp(
				types.InstallCommand{ShellInit: map[string]string{"bash": "export A=1"}},
				types.InstallCommand{ShellInit: map[string]string{"bash": "export  A=1"}},
			), nil)
			Expect(err).NotTo(HaveOccurred())
			Expect(post).To(HaveLen(2))
			Expect(post[0].Unchanged).To(BeFalse())
			Expect(post[1].Unchanged).To(BeTrue())
		})
	})

	It("shows the startup lines a channel switch removes and adds again", func() {
		init, dirs := map[string]string{"bash": "export TOOL=1"}, []string{"~/.tool/bin"}
		hooks := types.Hooks{PostInstall: []types.InstallCommand{{ShellInit: init, Path: dirs}}}
		app := types.CrossPlatformApp{Name: "tool", Description: "d", Category: "Utilities", Install: []types.InstallOption{
			{Provider: "apt", ID: "apt", Config: map[string]any{"packages": []string{"tool"}}, Hooks: hooks},
			{Provider: "snap", ID: "snap", Config: map[string]any{"packages": []string{"tool"}}, Hooks: hooks},
		}}
		old, err := app.WithChannel("apt")
		Expect(err).NotTo(HaveOccurred())
		Expect(repo.SaveApp(old.ToLegacyAppConfig())).To(Succeed())
		Expect(inventory.Record(context.Background(), repo, old, inventory.RecordOptions{
			Query: func(context.Context, string, string) (bool, string, error) { return true, "1.0.0", nil },
		})).To(Succeed())
		_, err = shellrc.ApplyHook(context.Background(), types.InstallCommand{ShellInit: init, Path: dirs})
		Expect(err).NotTo(HaveOccurred())
		before, err := os.ReadFile(bashrc)
		Expect(err).NotTo(HaveOccurred())

		selected, err := app.WithChannel("snap")
		Expect(err).NotTo(HaveOccurred())
		Expect(previewInstallationWithSettings(context.Background(), []types.CrossPlatformApp{selected}, repo, config.CrossPlatformSettings{}, nil, &out, nil)).To(Succeed())
		Expect(out.String()).To(ContainSubstring("Would switch tool from channel apt to snap"))
		Expect(out.String()).To(ContainSubstring("Would remove from " + bashrc + ": export TOOL=1\n"))
		Expect(out.String()).To(ContainSubstring("Post-install shell_init: add export TOOL=1 to " + bashrc + "\n"))
		Expect(out.String()).To(ContainSubstring("Post-install PATH: add ~/.tool/bin to " + bashrc + "\n"))
		Expect(os.ReadFile(bashrc)).To(Equal(before))
	})

	It("plans the setup of an existing Docker daemon that isn't ready", func() {
		ready := false
		DeferCleanup(installers.SetDockerDaemonPresentForTesting(func() bool { return true }))
		DeferCleanup(installers.SetDockerReadyCheckForTesting(func(context.Context) (bool, bool) { return ready, true }))
		data, err := os.ReadFile(configFile)
		Expect(err).NotTo(HaveOccurred())
		Expect(os.WriteFile(configFile, append(data, []byte(`  - name: Docker
    description: d
    category: Utilities
    verify: {binary: docker}
    install:
      - provider: apt
        platforms: [linux]
        apt: {packages: [docker-ce]}
`)...), 0o600)).To(Succeed())

		apps, _ := jsonApps("Docker")
		Expect(apps["Docker"].AlreadyInstalled).To(BeFalse())
		Expect(apps["Docker"].Effects).To(Equal([]string{"docker_daemon_setup"}))
		ready = true
		apps, _ = jsonApps("Docker")
		Expect(apps["Docker"].AlreadyInstalled).To(BeTrue())
		Expect(apps["Docker"].Effects).To(BeEmpty())
	})
})
