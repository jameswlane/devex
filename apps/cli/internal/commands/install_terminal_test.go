package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/catalog"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/templateexec"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/winprereq"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
)

// configFileApp installs by copying one file, so it needs no package manager.
func configFileApp(name, source, destination string) types.CrossPlatformApp {
	return types.CrossPlatformApp{
		Name:        name,
		Description: "Headless install probe",
		Category:    "Utilities",
		Install: []types.InstallOption{{
			Provider:    types.InstallMethodConfig,
			Platforms:   []string{"linux"},
			ConfigFiles: []types.ConfigFile{{Source: source, Destination: destination}},
		}},
	}
}

// runWithoutTerminal runs cmd with no terminal and returns its output and error,
// which must not come from the full-screen interface.
func runWithoutTerminal(cmd *cobra.Command, args ...string) (string, error) {
	GinkgoHelper()
	var out bytes.Buffer
	cmd.SetIn(strings.NewReader(""))
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(append([]string{}, args...)) // nil would read the arguments of the test run
	err := cmd.Execute()
	Expect(err).To(HaveOccurred())
	Expect(err.Error()).NotTo(ContainSubstring("bubbletea"))
	return out.String(), err
}

type unattendedTemplateExecutor struct{ sawUnattended bool }

func (e *unattendedTemplateExecutor) RunPlugin(ctx context.Context, _ string, _ sdk.Request, _ templateexec.PluginExecOptions) (sdk.Response, error) {
	e.sawUnattended = sdk.IsUnattended(ctx)
	return sdk.Response{Results: []sdk.Result{{Item: "echo", Status: sdk.StatusInstalled}}}, nil
}

var _ = Describe("Headless terminal handling (#1754)", func() {
	var (
		home     string
		repo     *mocks.MockRepository
		settings config.CrossPlatformSettings
	)

	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		for _, key := range []string{"CI", "GITHUB_ACTIONS", "GITLAB_CI", "DEVEX_NONINTERACTIVE", "DEVEX_NON_INTERACTIVE", "TERM"} {
			GinkgoT().Setenv(key, "")
		}
		GinkgoT().Setenv("TERM", "xterm-256color")
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{
			OS: "linux", Distribution: "ubuntu", Version: "24.04",
		}))

		home = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		viper.Set(state.DBPathConfigKey, filepath.Join(home, "state.db"))
		repo = mocks.NewMockRepository()

		source := filepath.Join(home, "probe.conf")
		Expect(os.WriteFile(source, []byte("ok=1\n"), 0o600)).To(Succeed())

		settings = config.CrossPlatformSettings{
			HomeDir: home,
			Catalog: &catalog.Result{
				Apps:   []types.CrossPlatformApp{configFileApp("probe-app", source, "~/probe-installed.conf")},
				Source: "bundled",
			},
		}
	})

	runInstallHeadless := func(args ...string) (string, bool, bool, error) {
		oldStart, oldPrepare, oldInstallApp := startInteractiveInstall, prepareApplicationInstallers, installApplication
		defer func() {
			startInteractiveInstall, prepareApplicationInstallers, installApplication = oldStart, oldPrepare, oldInstallApp
		}()
		tuiStarted, sawUnattended := false, false
		startInteractiveInstall = func(context.Context, []types.CrossPlatformApp, types.Repository, config.CrossPlatformSettings, io.Writer, func() error, func([]types.CrossPlatformApp) error) error {
			tuiStarted = true
			return nil
		}
		prepareApplicationInstallers = func(context.Context, pluginBootstrapProvider) error { return nil }
		installApplication = func(ctx context.Context, _ types.CrossPlatformApp, _ config.CrossPlatformSettings, _ types.Repository) error {
			sawUnattended = sdk.IsUnattended(ctx)
			return nil
		}
		var out bytes.Buffer
		cmd := NewInstallCmdWithPluginProvider(repo, settings, nil)
		cmd.SetIn(strings.NewReader(""))
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(args)
		err := cmd.Execute()
		return out.String(), tuiStarted, sawUnattended, err
	}

	It("falls back to plain install with a one-line notice when no terminal is attached", func() {
		out, tuiStarted, sawUnattended, err := runInstallHeadless("probe-app")
		Expect(err).NotTo(HaveOccurred())
		Expect(tuiStarted).To(BeFalse())
		Expect(sawUnattended).To(BeTrue())
		Expect(strings.Count(out, headlessPlainNotice)).To(Equal(1))
		Expect(out).To(ContainSubstring("installed probe-app"))
	})

	It("marks rollback, confirmed-plan, and template installs unattended when no terminal is attached", func() {
		// 1. Rollback branch
		viper.Set("rollback-on-failure", true)
		out, _, sawUnattended, err := runInstallHeadless("probe-app")
		Expect(err).NotTo(HaveOccurred(), out)
		Expect(sawUnattended).To(BeTrue())
		Expect(strings.Count(out, headlessPlainNotice)).To(Equal(1))
		viper.Set("rollback-on-failure", false)

		// 2. Confirmed-plan (--expect-plan) branch
		repo = mocks.NewMockRepository()
		viper.Set("dry-run", true)
		planOut, _, _, err := runInstallHeadless("probe-app", "--format", "json")
		Expect(err).NotTo(HaveOccurred(), planOut)
		var plan struct {
			Digest string `json:"digest"`
		}
		Expect(json.Unmarshal([]byte(planOut), &plan)).To(Succeed(), planOut)
		Expect(plan.Digest).NotTo(BeEmpty())
		viper.Set("dry-run", false)

		out, _, sawUnattended, err = runInstallHeadless("probe-app", "--expect-plan", plan.Digest)
		Expect(err).NotTo(HaveOccurred(), out)
		Expect(sawUnattended).To(BeTrue())
		Expect(strings.Count(out, headlessPlainNotice)).To(Equal(1))

		// 3. Template branch
		templatePath := filepath.Join(home, "headless-template.yaml")
		Expect(os.WriteFile(templatePath, []byte(`schema_version: devex.template/v1
id: headless-probe
name: Headless Probe
version: 1.0.0
lifecycle:
  install:
    - id: echo
      plugin: {name: tool-shell, command: echo, args: [hello]}
`), 0o600)).To(Succeed())

		execStub := &unattendedTemplateExecutor{}
		oldResolver := templateInstallPluginExecutorResolver
		DeferCleanup(func() { templateInstallPluginExecutorResolver = oldResolver })
		templateInstallPluginExecutorResolver = func(pluginBootstrapProvider, bool) (templateexec.PluginExecutor, error) {
			return execStub, nil
		}

		out, _, _, err = runInstallHeadless("--template", templatePath)
		Expect(err).NotTo(HaveOccurred(), out)
		Expect(execStub.sawUnattended).To(BeTrue())
		Expect(strings.Count(out, headlessPlainNotice)).To(Equal(1))
	})

	It("refuses headless devex setup before running Windows prerequisites while keeping --dry-run and --non-interactive working", func() {
		probed, wrote := false, false
		oldDetect, oldProbe := setupDetectPlatform, setupWindowsProbe
		DeferCleanup(func() {
			setupDetectPlatform = oldDetect
			setupWindowsProbe = oldProbe
		})
		setupDetectPlatform = func() platform.DetectionResult {
			return platform.DetectionResult{OS: "windows", Distribution: "windows", Architecture: "amd64"}
		}
		setupWindowsProbe = func() winprereq.Probe {
			return winprereq.Probe{
				ReadDWORD:  func(string, string) (uint32, error) { probed = true; return 0, nil },
				WriteDWORD: func(string, string, uint32) error { wrote = true; return nil },
				LookPath:   func(string) (string, error) { probed = true; return "pwsh.exe", nil },
			}
		}

		_, err := runWithoutTerminal(NewSetupCmd(repo, settings), "--windows-prerequisites=long-paths")
		Expect(err.Error()).To(ContainSubstring("--non-interactive"))
		Expect(probed).To(BeFalse())
		Expect(wrote).To(BeFalse())

		// --dry-run still passes the terminal check and runs Windows preflight.
		viper.Set("dry-run", true)
		viper.Set("applications", []string{})
		var dryOut bytes.Buffer
		dryCmd := NewSetupCmd(repo, settings)
		dryCmd.SetIn(strings.NewReader(""))
		dryCmd.SetOut(&dryOut)
		dryCmd.SetErr(&dryOut)
		dryCmd.SetArgs([]string{"--windows-prerequisites=long-paths"})
		Expect(dryCmd.Execute()).To(Succeed())
		Expect(probed).To(BeTrue())
		Expect(wrote).To(BeFalse())
	})

	DescribeTable("refuses headless interactive commands through root without creating plugin state or contacting the registry",
		func(args []string, wantErr, forbidOut string) {
			var registryRequests atomic.Int32
			registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				registryRequests.Add(1)
				w.WriteHeader(http.StatusNotFound)
			}))
			DeferCleanup(registry.Close)
			GinkgoT().Setenv("DEVEX_PLUGIN_REGISTRY_URL", registry.URL)
			GinkgoT().Setenv("DEVEX_OFFLINE", "false")
			GinkgoT().Setenv("DEVEX_DISABLE_UPDATE_CHECK", "true")

			root := NewRootCmd("test", repo, settings)
			out, err := runWithoutTerminal(root, args...)
			Expect(err.Error()).To(ContainSubstring(wantErr))
			if forbidOut != "" {
				Expect(out).NotTo(ContainSubstring(forbidOut))
			}
			Expect(registryRequests.Load()).To(BeZero())
			Expect(devexpaths.ForHome(home).Plugins()).NotTo(BeADirectory())
		},
		Entry("setup", []string{"setup"}, "--non-interactive", ""),
		Entry("remove without arguments", []string{"remove"}, "devex remove <app>", ""),
		Entry("add without arguments", []string{"add"}, "specify an application name", ""),
		Entry("init --templates", []string{"init", "--templates"}, "non-interactive mode doesn't allow", "DevEx Configuration Wizard"),
	)
})
