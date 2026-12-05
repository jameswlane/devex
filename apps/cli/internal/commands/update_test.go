package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"
)

type maintenanceRecorder struct {
	calls      []string
	fail       string
	unattended bool
}

func (r *maintenanceRecorder) RunPluginWithIO(ctx context.Context, name string, req sdk.Request, _ sdk.OperationIO) (sdk.Response, error) {
	parts := []string{name, req.Command}
	if req.Options.Scope != "" {
		if name == "package-manager-curlpipe" && req.Options.Scope == "user" {
			parts = append(parts, "--user")
		} else {
			parts = append(parts, "--scope="+req.Options.Scope)
		}
	}
	for _, raw := range req.Items {
		var item sdk.PackagesItem
		if json.Unmarshal(raw, &item) == nil && item.ID != "" {
			parts = append(parts, item.ID)
		}
	}
	r.calls = append(r.calls, strings.Join(parts, " "))
	original := sdk.DefaultPrivilegeAdapter
	adapter := &maintenancePlanRecorder{}
	sdk.DefaultPrivilegeAdapter = adapter
	defer func() { sdk.DefaultPrivilegeAdapter = original }()
	if err := sdk.RunOperation(ctx, sdk.ExecutionRequest{Name: "devex-test-not-executed", Privilege: sdk.OperationPrivilege{Scope: sdk.ScopeSystem}}, sdk.OperationIO{}); err != nil {
		return sdk.Response{}, err
	}
	r.unattended = adapter.unattended

	if name == r.fail {
		return sdk.Response{}, errors.New("manager failed")
	}
	return sdk.Response{}, nil
}

type managerAdapter struct {
	manager *sdk.ExecutableManager
}

func (a managerAdapter) RunPluginWithIO(ctx context.Context, name string, req sdk.Request, streams sdk.OperationIO) (sdk.Response, error) {
	return a.manager.Run(ctx, name, req, sdk.PluginRunOptions{IO: streams})
}

type maintenancePlanRecorder struct{ unattended bool }

func (r *maintenancePlanRecorder) Run(_ context.Context, plan sdk.ExecutionPlan, _ sdk.OperationIO) error {
	r.unattended = plan.Unattended
	return nil
}

var _ = Describe("Package maintenance commands", func() {
	var settings config.CrossPlatformSettings
	var out, diagnostics bytes.Buffer
	var recorder *maintenanceRecorder
	var initialized int
	app := func(name, manager, command string) types.CrossPlatformApp {
		return types.CrossPlatformApp{Name: name, Category: "Tools", Default: true, AllPlatforms: types.OSConfig{InstallMethod: manager, InstallCommand: command}}
	}
	run := func(action string, args ...string) error {
		cmd := newPackageMaintenanceCmd(action, settings, nil)
		cmd.SetOut(&out)
		cmd.SetErr(&diagnostics)
		cmd.SetArgs(append([]string{}, args...))
		return cmd.Execute()
	}
	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		testhelper.SetProfileEnv(GinkgoT(), GinkgoT().TempDir())
		settings = config.CrossPlatformSettings{Terminal: config.TerminalApplicationsConfig{Utilities: []types.CrossPlatformApp{app("Git", "apt", "apt install git"), app("Curl", "apt", "curl"), app("Editor", "dnf", "editor")}}}
		recorder = &maintenanceRecorder{}
		initialized = 0
		out.Reset()
		diagnostics.Reset()
		old := maintenanceExecutor
		DeferCleanup(func() { maintenanceExecutor = old })
		maintenanceExecutor = func(context.Context, pluginBootstrapProvider) (packageMaintenanceExecutor, error) {
			initialized++
			return recorder, nil
		}
	})
	It("refreshes each selected manager once without package arguments", func() {
		Expect(run("update", "--categories", "tools")).To(Succeed())
		Expect(recorder.calls).To(Equal([]string{"package-manager-apt update", "package-manager-dnf update"}))
	})
	It("upgrades only selected packages and deduplicates selections", func() {
		Expect(run("upgrade", "Git", "git")).To(Succeed())
		Expect(recorder.calls).To(Equal([]string{"package-manager-apt upgrade git"}))
	})
	It("previews the same exact plugin command without initializing the runtime", func() {
		Expect(run("upgrade", "Git", "--dry-run")).To(Succeed())
		Expect(out.String()).To(ContainSubstring(`devex-plugin-package-manager-apt "upgrade" "git"`))
		Expect(initialized).To(BeZero())
		Expect(recorder.calls).To(BeEmpty())
	})
	It("refuses an outdated v1 APT plugin before executing upgrade", func() {
		dir := GinkgoT().TempDir()
		logPath := filepath.Join(dir, "calls")
		GinkgoT().Setenv("DEVEX_TEST_CALL_LOG", logPath)
		srcDir := GinkgoT().TempDir()
		src := `package main
import ("fmt"; "os"; "strings")
func main() {
	if len(os.Args) > 1 && os.Args[1] == "--plugin-info" {
		fmt.Println("{\"name\":\"package-manager-apt\",\"version\":\"old\",\"commands\":[{\"name\":\"upgrade\"}]}")
		return
	}
	f, _ := os.OpenFile(os.Getenv("DEVEX_TEST_CALL_LOG"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if f != nil {
		_, _ = f.WriteString(strings.Join(os.Args[1:], " ") + "\n")
		_ = f.Close()
	}
	os.Exit(1)
}
`
		Expect(os.WriteFile(filepath.Join(srcDir, "main.go"), []byte(src), 0o600)).To(Succeed())
		pluginBin := testhelper.Executable(dir, "devex-plugin-package-manager-apt")
		build := exec.CommandContext(context.Background(), "go", "build", "-o", pluginBin, "main.go")
		build.Dir = srcDir
		buildOut, buildErr := build.CombinedOutput()
		Expect(buildErr).NotTo(HaveOccurred(), string(buildOut))
		manager := sdk.NewExecutableManager(dir)
		maintenanceExecutor = func(context.Context, pluginBootstrapProvider) (packageMaintenanceExecutor, error) {
			return managerAdapter{manager}, nil
		}
		Expect(run("upgrade", "Git")).To(MatchError(ContainSubstring("outdated protocol API version")))
		Expect(logPath).NotTo(BeAnExistingFile())
	})
	DescribeTable("prints the exact selected-upgrade plugin argv for each manager", func(manager, verb string) {
		settings.Terminal.Utilities = []types.CrossPlatformApp{app("Selected", manager, "git")}
		Expect(run("upgrade", "Selected", "--dry-run")).To(Succeed())
		Expect(out.String()).To(ContainSubstring("Plugin invocation: devex-plugin-package-manager-" + manager + " " + `"` + verb + `" "git"` + "\n"))
		Expect(initialized).To(BeZero())
		Expect(recorder.calls).To(BeEmpty())
	}, Entry("APT", "apt", "upgrade"), Entry("DNF", "dnf", "upgrade"), Entry("Zypper", "zypper", "upgrade"), Entry("XBPS", "xbps", "upgrade"), Entry("Eopkg", "eopkg", "upgrade"), Entry("Snap", "snap", "upgrade"), Entry("Nixpkgs", "nixpkgs", "upgrade"), Entry("Mac App Store", "mas", "upgrade"), Entry("winget", "winget", "upgrade"))
	DescribeTable("prints the exact metadata-refresh argv without packages", func(manager string) {
		settings.Terminal.Utilities = []types.CrossPlatformApp{app("Selected", manager, "git")}
		Expect(run("update", "Selected", "--dry-run")).To(Succeed())
		Expect(out.String()).To(ContainSubstring("Plugin invocation: devex-plugin-package-manager-" + manager + ` "update"` + "\n"))
		Expect(initialized).To(BeZero())
		Expect(recorder.calls).To(BeEmpty())
	}, Entry("APT", "apt"), Entry("DNF", "dnf"), Entry("Zypper", "zypper"), Entry("XBPS", "xbps"), Entry("Eopkg", "eopkg"), Entry("Emerge", "emerge"), Entry("APK", "apk"), Entry("winget", "winget"))
	It("rejects a Mac App Store refresh because the App Store has no local index", func() {
		settings.Terminal.Utilities = []types.CrossPlatformApp{app("Xcode", "mas", "497799835")}
		Expect(run("update", "Xcode", "--dry-run")).To(MatchError(ContainSubstring(`manager "mas" does not support safe update`)))
		Expect(out.String()).NotTo(ContainSubstring("Plugin invocation"))
	})
	It("prints the native Mac App Store upgrade for selected app IDs", func() {
		settings.Terminal.Utilities = []types.CrossPlatformApp{app("Xcode", "mas", "497799835")}
		Expect(run("upgrade", "Xcode", "--dry-run")).To(Succeed())
		Expect(out.String()).To(ContainSubstring(`Native invocation: mas upgrade "497799835"`))
	})
	It("prints the native winget refresh and upgrade separately", func() {
		settings.Terminal.Utilities = []types.CrossPlatformApp{app("Git", "winget", "Git.Git")}
		Expect(run("update", "Git", "--dry-run")).To(Succeed())
		Expect(out.String()).To(ContainSubstring("Native invocation: winget source update\n"))
		out.Reset()
		Expect(run("upgrade", "Git", "--dry-run")).To(Succeed())
		Expect(out.String()).To(ContainSubstring(`Native invocation: winget upgrade "Git.Git"`))
	})
	It("upgrades the packages a structured definition installs and keeps winget scope", func() {
		structured := app("Docker", "winget", "")
		structured.AllPlatforms.Packages = []string{"Docker.DockerDesktop"}
		structured.AllPlatforms.Options = []string{"--scope=machine"}
		legacy := app("Git", "winget", "Git.Git --scope machine")
		settings.Terminal.Utilities = []types.CrossPlatformApp{structured, legacy}
		Expect(run("upgrade", "Docker", "Git", "--dry-run")).To(Succeed())
		Expect(out.String()).To(ContainSubstring(`Plugin invocation: devex-plugin-package-manager-winget "upgrade" "--scope=machine" "Docker.DockerDesktop" "Git.Git"` + "\n"))
	})
	It("groups winget upgrades separately by scope", func() {
		machine := app("Docker", "winget", "")
		machine.AllPlatforms.Packages = []string{"Docker.DockerDesktop"}
		machine.AllPlatforms.Options = []string{"--scope=machine"}
		user := app("JQ", "winget", "")
		user.AllPlatforms.Packages = []string{"jqlang.jq"}
		user.AllPlatforms.Options = []string{"--scope=user"}
		unscoped := app("Git", "winget", "Git.Git")
		settings.Terminal.Utilities = []types.CrossPlatformApp{machine, user, unscoped}
		Expect(run("upgrade", "Docker", "JQ", "Git", "--dry-run")).To(Succeed())
		Expect(out.String()).To(ContainSubstring(`Plugin invocation: devex-plugin-package-manager-winget "upgrade" "Git.Git"` + "\n"))
		Expect(out.String()).To(ContainSubstring(`Plugin invocation: devex-plugin-package-manager-winget "upgrade" "--scope=machine" "Docker.DockerDesktop"` + "\n"))
		Expect(out.String()).To(ContainSubstring(`Plugin invocation: devex-plugin-package-manager-winget "upgrade" "--scope=user" "jqlang.jq"` + "\n"))
	})
	It("rejects conflicting winget scopes and accepts repeated identical scopes", func() {
		conflicting := app("Docker", "winget", "")
		conflicting.AllPlatforms.Packages = []string{"Docker.DockerDesktop"}
		conflicting.AllPlatforms.Options = []string{"--scope=user", "--scope=machine"}
		repeated := app("JQ", "winget", "")
		repeated.AllPlatforms.Packages = []string{"jqlang.jq"}
		repeated.AllPlatforms.Options = []string{"--scope=user", "--scope", "user"}
		settings.Terminal.Utilities = []types.CrossPlatformApp{conflicting, repeated}
		Expect(run("upgrade", "Docker", "--dry-run")).To(MatchError(ContainSubstring(`conflicting --scope values "user" and "machine"`)))
		Expect(out.String()).NotTo(ContainSubstring("Plugin invocation"))
		out.Reset()
		Expect(run("upgrade", "JQ", "--dry-run")).To(Succeed())
		Expect(out.String()).To(ContainSubstring(`Plugin invocation: devex-plugin-package-manager-winget "upgrade" "--scope=user" "jqlang.jq"` + "\n"))
	})
	It("refuses a structured Zypper pattern upgrade instead of upgrading a package", func() {
		pattern := app("Devel", "zypper", "")
		pattern.AllPlatforms.Packages = []string{"devel_basis"}
		pattern.AllPlatforms.Options = []string{"--type=pattern"}
		settings.Terminal.Utilities = []types.CrossPlatformApp{pattern}
		Expect(run("upgrade", "Devel", "--dry-run")).To(MatchError(ContainSubstring("unsafe package identifier")))
		Expect(out.String()).NotTo(ContainSubstring("Plugin invocation"))
	})
	It("rejects a definition that mixes packages and install_command", func() {
		mixed := app("Git", "apt", "git")
		mixed.AllPlatforms.Packages = []string{"git"}
		settings.Terminal.Utilities = []types.CrossPlatformApp{mixed}
		Expect(run("upgrade", "Git", "--dry-run")).To(MatchError(ContainSubstring("use packages or install_command, not both")))
	})
	It("reports unsupported managers without broadening package scope", func() {
		settings.Terminal.Utilities = append(settings.Terminal.Utilities, app("World", "emerge", "world"))
		Expect(run("upgrade")).To(MatchError(ContainSubstring("does not support safe upgrade")))
		Expect(recorder.calls).To(HaveLen(2))
		Expect(diagnostics.String()).To(ContainSubstring("World"))
	})
	It("continues after a manager failure and returns a failing result", func() {
		recorder.fail = "package-manager-apt"
		Expect(run("upgrade")).To(MatchError(ContainSubstring("manager failed")))
		Expect(recorder.calls).To(HaveLen(2))
		Expect(out.String()).To(ContainSubstring("dnf upgrade succeeded"))
	})
	It("honors CI unattended execution", func() {
		GinkgoT().Setenv("CI", "true")
		Expect(run("upgrade", "Git")).To(Succeed())
		Expect(recorder.unattended).To(BeTrue())
	})
	It("forwards the non-interactive flag through the SDK context", func() {
		GinkgoT().Setenv("CI", "")
		Expect(run("upgrade", "Git", "--non-interactive")).To(Succeed())
		Expect(recorder.unattended).To(BeTrue())
	})
	It("rejects invalid selections before initialization", func() {
		Expect(run("upgrade", "unknown")).NotTo(Succeed())
		Expect(initialized).To(BeZero())
		Expect(run("update", "Git", "--categories", "Tools")).NotTo(Succeed())
		Expect(initialized).To(BeZero())
	})
	It("stops on canceled contexts before any plugin execution", func() {
		cmd := newPackageMaintenanceCmd("upgrade", settings, nil)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{})
		Expect(cmd.Execute()).NotTo(Succeed())
		Expect(initialized).To(BeZero())
	})
	It("skips self-updating applications for both update and upgrade without failing", func() {
		claude := types.CrossPlatformApp{
			Name:     "Claude Code",
			Category: "AI Coding Agents",
			Default:  false,
			AllPlatforms: types.OSConfig{
				InstallMethod: "curlpipe",
				DownloadURL:   "https://claude.ai/install.sh",
				InstallScope:  "user",
				SelfUpdating:  true,
			},
		}
		settings.Terminal.Utilities = append(settings.Terminal.Utilities, claude)

		Expect(run("update", "Claude Code")).To(Succeed())
		Expect(out.String()).To(ContainSubstring("Claude Code manages its own updates; skipped\n"))
		Expect(recorder.calls).To(BeEmpty())
		Expect(initialized).To(BeZero())

		out.Reset()
		diagnostics.Reset()
		Expect(run("upgrade", "Claude Code")).To(Succeed())
		Expect(out.String()).To(ContainSubstring("Claude Code manages its own updates; skipped\n"))
		Expect(recorder.calls).To(BeEmpty())
		Expect(initialized).To(BeZero())

		out.Reset()
		diagnostics.Reset()
		Expect(run("upgrade", "Claude Code", "Git")).To(Succeed())
		Expect(out.String()).To(ContainSubstring("Claude Code manages its own updates; skipped\n"))
		Expect(recorder.calls).To(Equal([]string{"package-manager-apt upgrade git"}))

		out.Reset()
		diagnostics.Reset()
		recorder.calls = nil
		Expect(run("update", "Claude Code", "Git", "--dry-run")).To(Succeed())
		Expect(out.String()).To(ContainSubstring("Claude Code manages its own updates; skipped\n"))
		Expect(out.String()).To(ContainSubstring(`devex-plugin-package-manager-apt "update"`))
		Expect(recorder.calls).To(BeEmpty())
	})
	It("rejects shell commands and empty identifiers without a global upgrade", func() {
		plan, skipped, failures := planPackageMaintenance("upgrade", []types.CrossPlatformApp{app("bad", "apt", "git; touch marker"), app("empty", "dnf", "")})
		Expect(plan).To(BeEmpty())
		Expect(skipped).To(BeEmpty())
		Expect(failures).To(HaveLen(2))
	})
	It("rejects snap update because it upgrades packages instead of metadata", func() {
		plan, skipped, failures := planPackageMaintenance("update", []types.CrossPlatformApp{app("snap", "snap", "example")})
		Expect(plan).To(BeEmpty())
		Expect(skipped).To(BeEmpty())
		Expect(failures).To(HaveLen(1))
	})
})
