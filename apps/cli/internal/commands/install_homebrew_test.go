package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/homebrew"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/inventory"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/templates"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

var _ = Describe("Homebrew question (#1731)", func() {
	const question = "Install Homebrew? [y/n, q to cancel]"
	var (
		settings  config.CrossPlatformSettings
		repo      *mocks.MockRepository
		home      string
		out       bytes.Buffer
		installed []string
	)
	run := func(input string, args ...string) error {
		out.Reset()
		installed = nil
		cmd := NewInstallCmdWithPluginProvider(repo, settings, nil)
		cmd.SetIn(strings.NewReader(input))
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(args)
		return cmd.Execute()
	}
	app := func(name, provider string, section map[string]any, dependsOn ...string) types.CrossPlatformApp {
		return types.CrossPlatformApp{Name: name, Category: "Utilities", Description: name, Install: []types.InstallOption{{
			Provider: provider, Official: true, Platforms: []string{"macos"}, DependsOn: dependsOn, Config: section}}}
	}
	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		home = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv("PATH", home)
		for _, key := range []string{"CI", "GITHUB_ACTIONS", "GITLAB_CI", "TERM"} {
			GinkgoT().Setenv(key, "")
		}
		DeferCleanup(types.PinCatalogOSForTesting("darwin"))
		DeferCleanup(types.PinCatalogArchForTesting("arm64"))
		DeferCleanup(homebrew.SetForTesting("", ""))
		viper.Set(state.DBPathConfigKey, filepath.Join(home, "state.db"))
		brew := app(homebrew.App, "vendor", map[string]any{"url": "https://example.test/Homebrew.pkg", "publisher": "927JGANW46", "pkg_id": "sh.brew.homebrew"})
		repo = mocks.NewMockRepository()
		settings = config.CrossPlatformSettings{HomeDir: home, ApplicationOverrides: []types.CrossPlatformApp{
			brew,
			app("Fd", "brew", map[string]any{"packages": []any{"fd"}}),
			app("Finder", "mise", map[string]any{"tools": []any{map[string]any{"tool": "finder"}}}, "Fd"),
			app("Editor", "mise", map[string]any{"tools": []any{map[string]any{"tool": "editor"}}}),
		}}
		oldTerm, oldStart := installHasTerminal, startInteractiveInstall
		DeferCleanup(func() { installHasTerminal, startInteractiveInstall = oldTerm, oldStart })
		installHasTerminal = func(*cobra.Command) bool { return true }
		startInteractiveInstall = func(_ context.Context, apps []types.CrossPlatformApp, _ types.Repository, _ config.CrossPlatformSettings, _ io.Writer, _ func() error, _ func([]types.CrossPlatformApp) error) error {
			for _, a := range apps {
				installed = append(installed, a.Name)
			}
			return nil
		}
	})

	Context("repository consent (#1793)", func() {
		BeforeEach(func() { settings.ApplicationOverrides = testhelper.EPELApps(GinkgoT()) })
		It("asks for a repository by its catalog declaration even under a different name", func() {
			apps := settings.ApplicationOverrides
			apps[0].Name = "Extras"
			apps[0].ThirdPartyRepository.Explanation = "Adds the community archive."
			apps[1].Install[0].DependsOn = []string{"Extras"}
			settings.ApplicationOverrides = append(apps[:2:2], apps[3])
			Expect(run("n\n", "--categories", "Utilities")).To(Succeed())
			Expect(out.String()).To(And(ContainSubstring("Install Extras?"), ContainSubstring("Adds the community archive."), ContainSubstring("Not installed without Extras: bat.")))
			Expect(installed).To(Equal([]string{"Other"}))
		})
		It("does not save a channel for a declined repository", func() {
			repository := &settings.ApplicationOverrides[0]
			other := repository.Install[0]
			other.Provider = "yum"
			repository.Install = append(repository.Install, other)
			Expect(run("\nn\n", "bat", "Other")).To(Succeed())
			Expect(out.String()).To(And(ContainSubstring("Choose a channel for EPEL"), ContainSubstring("Not installed without EPEL: bat."), Not(ContainSubstring("Install this plan?"))))
			Expect(installed).To(Equal([]string{"Other"}))
		})
		It("rejects an implicit repository in a template", func() {
			epel, bat := settings.ApplicationOverrides[0].ToLegacyAppConfig(), settings.ApplicationOverrides[1].ToLegacyAppConfig()
			steps := []templates.PlannedStep{{ID: "repo", Implicit: true, App: &epel}, {ID: "tool", App: &bat, DependsOn: []string{"repo"}}}
			Expect(requireTemplatePrerequisites(&out, steps, false)).To(MatchError(ContainSubstring("needs it for bat")))
			Expect(requireTemplatePrerequisites(&out, steps, true)).To(Succeed())
			Expect(out.String()).To(ContainSubstring("This template would stop here: EPEL"))
		})
		DescribeTable("records ownership only on confirmed absence before installation", func(status sdk.ResultStatus, owned bool) {
			probed := false
			oldPrepare, oldInstall, oldBatch := prepareApplicationInstallers, installApplication, preparePackageBatch
			DeferCleanup(func() {
				prepareApplicationInstallers, installApplication, preparePackageBatch = oldPrepare, oldInstall, oldBatch
			})
			prepareApplicationInstallers = func(context.Context, pluginBootstrapProvider) error { return nil }
			preparePackageBatch = func(context.Context, []types.CrossPlatformApp, types.Repository, config.CrossPlatformSettings) (tui.PackageBatch, error) {
				return tui.PackageBatch{}, nil
			}
			installApplication = func(context.Context, types.CrossPlatformApp, config.CrossPlatformSettings, types.Repository) error {
				if !probed {
					return io.ErrUnexpectedEOF
				}
				status = sdk.StatusInstalled
				return nil
			}
			DeferCleanup(installers.SetProviderRequestRunnerForTesting(func(_ context.Context, _ string, req sdk.Request) (sdk.Response, error) {
				probed = req.Command == sdk.CommandIsInstalled
				if status == "" {
					return sdk.Response{}, io.ErrUnexpectedEOF
				}
				return sdk.Response{Results: []sdk.Result{{Item: "epel-release", Status: status}}}, nil
			}))
			sdktest.NewRecorder(GinkgoT())
			ctx := context.Background()
			Expect(runPlainInstall(ctx, &out, settings.ApplicationOverrides[:1], repo, settings, nil)).To(Succeed())
			receipt, ok := inventory.ReadReceipt(repo, "EPEL")
			Expect(ok).To(BeTrue())
			Expect(receipt.RepositoryAdded).To(Equal(owned))
			Expect(inventory.RecordUpgrade(ctx, repo, settings.ApplicationOverrides[0], "")).To(Succeed())
			updated, _ := inventory.ReadReceipt(repo, "EPEL")
			Expect(updated.RepositoryAdded).To(Equal(owned))
		}, Entry("absent", sdk.StatusNotInstalled, true), Entry("already present", sdk.StatusInstalled, false), Entry("unknown", sdk.ResultStatus(""), false))
		It("leaves out only the tools needing the refused repository", func() {
			Expect(run("n\n", "bat", "fzf", "Other")).To(Succeed())
			Expect(out.String()).To(And(ContainSubstring("third-party repository"), ContainSubstring("These need it: bat, fzf"), ContainSubstring("Not installed without EPEL: bat, fzf.")))
			Expect(installed).To(Equal([]string{"Other"}))
		})
		It("asks once and installs the accepted repository first", func() {
			Expect(run("y\n", "bat", "fzf")).To(Succeed())
			Expect(strings.Count(out.String(), "Install EPEL?")).To(Equal(1))
			Expect(installed).To(Equal([]string{"EPEL", "bat", "fzf"}))
		})
		It("omits an already enabled repository even without a record", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "dnf")
			recorder.Fallback("dnf", sdktest.Response{Stdout: "epel-next Next\nepel Extra Packages\n"})
			Expect(run("", "bat")).To(Succeed())
			Expect(out.String()).NotTo(ContainSubstring("Install EPEL?"))
			Expect(installed).To(Equal([]string{"bat"}))
		})
		It("stops automated setup with an application list before making changes", func() {
			selection, err := agentapi.SelectApplicationsWithWarnings(context.Background(), settings, agentapi.PlanRequest{Names: []string{"bat"}})
			Expect(err).NotTo(HaveOccurred())
			Expect(requireSetupPrerequisites(&selection, nil, repo, false)).To(MatchError(ContainSubstring("devex install epel")))
			Expect(requireSetupPrerequisites(&selection, nil, repo, true)).To(Succeed())
			Expect(selection.Warnings).To(HaveExactElements(ContainSubstring("third-party repository")))
		})
		It("stops unattended before changing anything", func() {
			Expect(run("", "--non-interactive", "bat", "Other")).To(MatchError(And(ContainSubstring("needs it for bat, so nothing was changed"), ContainSubstring("devex install epel"))))
			Expect(installed).To(BeEmpty())
		})
		It("explains the dry run without asking or installing", func() {
			viper.Set("dry-run", true)
			Expect(run("", "bat", "--format", "json")).To(Succeed())
			Expect(out.String()).To(And(ContainSubstring("third-party repository"), ContainSubstring("needs it for bat"), Not(ContainSubstring("Install EPEL?"))))
			Expect(installed).To(BeEmpty())
		})
	})

	It("says what Homebrew changes and installs it first after a yes", func() {
		Expect(run("maybe\ny\n", "Fd", "Editor")).To(Succeed())
		Expect(out.String()).To(And(
			ContainSubstring("Homebrew isn't installed. These need it: Fd."),
			ContainSubstring("Adds /opt/homebrew, which belongs to your account"),
			ContainSubstring("Enter y or n."),
		))
		Expect(strings.Count(out.String(), question)).To(Equal(2))
		Expect(installed).To(Equal([]string{"Homebrew", "Fd", "Editor"}))
	})
	It("leaves out what needs it after a no, and installs the rest", func() {
		Expect(run("n\n", "Finder", "Editor")).To(Succeed())
		Expect(out.String()).To(And(
			ContainSubstring("Not installed without Homebrew: Fd, Finder."),
			ContainSubstring("To install them later, run the same command again.")))
		Expect(installed).To(Equal([]string{"Editor"}))
	})
	DescribeTable("changes nothing", func(input string) {
		Expect(run(input, "Fd", "Editor")).To(Succeed())
		Expect(out.String()).To(ContainSubstring("Nothing was changed."))
		Expect(installed).To(BeEmpty())
	}, Entry("cancel", "q\n"), Entry("end of input", ""))
	It("doesn't ask when nothing needs it", func() {
		Expect(run("", "Editor")).To(Succeed())
		Expect(out.String()).NotTo(ContainSubstring("Homebrew"))
		DeferCleanup(homebrew.SetForTesting(filepath.Join(home, "bin"), ""))
		Expect(run("", "Fd")).To(Succeed())
		Expect(out.String()).NotTo(ContainSubstring(question))
		Expect(installed).To(Equal([]string{"Fd"}))
	})
	It("doesn't ask for an application that is there", func() {
		DeferCleanup(homebrew.SetForTesting("", ""))
		settings.ApplicationOverrides[1].Install[0].Verify.Binary = "fd"
		Expect(os.WriteFile(testhelper.Executable(home, "fd"), []byte("#!/bin/sh\n"), 0o700)).To(Succeed()) //nolint:gosec // an executable
		Expect(run("", "Fd")).To(Succeed())
		Expect(out.String()).NotTo(ContainSubstring(question))
	})
	It("doesn't ask when Homebrew is asked for by name", func() {
		Expect(run("", "Homebrew", "Fd")).To(Succeed())
		Expect(out.String()).NotTo(ContainSubstring(question))
		Expect(installed).To(Equal([]string{"Homebrew", "Fd"}))
	})
	It("asks for a category too, and installs Homebrew only for what needs it", func() {
		Expect(run("n\n", "--categories", "Utilities")).To(Succeed())
		Expect(out.String()).To(ContainSubstring(question))
		Expect(installed).To(Equal([]string{"Editor"}))
		settings.ApplicationOverrides = []types.CrossPlatformApp{settings.ApplicationOverrides[0], settings.ApplicationOverrides[3]}
		Expect(run("", "--categories", "Utilities")).To(Succeed())
		Expect(out.String()).To(And(Not(ContainSubstring(question)), ContainSubstring("run 'devex install homebrew'")))
		Expect(installed).To(Equal([]string{"Editor"}))
	})
	It("asks for a category when the configuration writes Homebrew in another case", func() {
		settings.ApplicationOverrides[0].Name = "homebrew"
		Expect(run("n\n", "--categories", "Utilities")).To(Succeed())
		Expect(out.String()).To(ContainSubstring(question))
		Expect(installed).To(Equal([]string{"Editor"}))
		installHasTerminal = func(*cobra.Command) bool { return false }
		Expect(run("", "--categories", "Utilities")).To(MatchError(ContainSubstring("needs it for Fd")))
		Expect(installed).To(BeEmpty())
	})
	It("doesn't look for a category's channel on Homebrew itself", func() {
		settings.ApplicationOverrides = []types.CrossPlatformApp{settings.ApplicationOverrides[0], settings.ApplicationOverrides[3]}
		Expect(run("", "--categories", "Utilities", "--channel", "mise")).To(Succeed())
		Expect(installed).To(Equal([]string{"Editor"}))
	})
	It("needs Homebrew for a program that is there when a rollback run installs everything", func() {
		settings.ApplicationOverrides[1].Install[0].Verify.Binary = "fd"
		Expect(os.WriteFile(testhelper.Executable(home, "fd"), []byte("#!/bin/sh\n"), 0o700)).To(Succeed()) //nolint:gosec // an executable
		Expect(run("", "--non-interactive", "--rollback-on-failure", "Fd")).To(MatchError(ContainSubstring("needs it for Fd, so nothing was changed")))
	})
	It("keeps what depends on a program that is there", func() {
		settings.ApplicationOverrides[1].Install[0].Verify.Binary = "fd"
		Expect(os.WriteFile(testhelper.Executable(home, "fd"), []byte("#!/bin/sh\n"), 0o700)).To(Succeed()) //nolint:gosec // an executable
		settings.ApplicationOverrides = append(settings.ApplicationOverrides, app("Rg", "brew", map[string]any{"packages": []any{"rg"}}))
		Expect(run("n\n", "Fd", "Finder", "Rg")).To(Succeed())
		Expect(out.String()).To(ContainSubstring("Not installed without Homebrew: Rg."))
		Expect(installed).To(Equal([]string{"Fd", "Finder"}))
	})
	It("asks for an application from elsewhere that names Homebrew as its dependency", func() {
		settings.ApplicationOverrides = append(settings.ApplicationOverrides,
			app("Taps", "mise", map[string]any{"tools": []any{map[string]any{"tool": "taps"}}}, "homebrew"))
		Expect(run("y\n", "Taps", "Editor")).To(Succeed())
		Expect(out.String()).To(ContainSubstring("These need it: Taps."))
		Expect(installed).To(Equal([]string{"Homebrew", "Taps", "Editor"}))

		Expect(run("n\n", "Taps", "Editor")).To(Succeed())
		Expect(out.String()).To(ContainSubstring("Not installed without Homebrew: Taps."))
		Expect(installed).To(Equal([]string{"Editor"}))

		Expect(run("", "--non-interactive", "Taps")).To(MatchError(ContainSubstring("needs it for Taps, so nothing was changed")))
		Expect(installed).To(BeEmpty())

		DeferCleanup(homebrew.SetForTesting("", "Homebrew is only for macOS and Linux"))
		Expect(run("", "Taps", "Editor")).To(Succeed())
		Expect(installed).To(Equal([]string{"Taps", "Editor"}))
	})
	It("leaves out a sandbox prerequisite that only a dropped application needed", func() {
		settings.ApplicationOverrides[1].Install[0].SandboxPrerequisites = []string{"Box"}
		settings.ApplicationOverrides = append(settings.ApplicationOverrides, app("Box", "mise", map[string]any{"tools": []any{map[string]any{"tool": "box"}}}))
		Expect(run("n\n", "Fd", "Editor")).To(Succeed())
		Expect(installed).To(Equal([]string{"Editor"}))
	})
	It("leaves out an application whose sandbox prerequisite goes", func() {
		settings.ApplicationOverrides[3].Install[0].SandboxPrerequisites = []string{"Fd"}
		Expect(run("n\n", "Editor", "Finder")).To(Succeed())
		Expect(out.String()).To(ContainSubstring("Editor"))
		Expect(installed).To(BeEmpty())
	})
	It("asks before it replaces a copy from another channel", func() {
		settings.ApplicationOverrides[1].Install[0].Verify.Binary = "fd"
		Expect(os.WriteFile(testhelper.Executable(home, "fd"), []byte("#!/bin/sh\n"), 0o700)).To(Succeed()) //nolint:gosec // an executable
		Expect(repo.Set(inventory.ReceiptKey("Fd"), `{"manager":"mise","channel":"mise"}`)).To(Succeed())
		need := agentapi.HomebrewNeedOf([]types.CrossPlatformApp{settings.ApplicationOverrides[1]}, repo)
		Expect(need.Apps).To(Equal([]string{"Fd"}))
	})
	It("leaves out what only Homebrew needed", func() {
		settings.ApplicationOverrides[0].Install[0].DependsOn = []string{"Git"}
		settings.ApplicationOverrides = append(settings.ApplicationOverrides, app("Git", "mise", map[string]any{"tools": []any{map[string]any{"tool": "git"}}}))
		Expect(run("n\n", "Fd", "Editor")).To(Succeed())
		Expect(out.String()).To(ContainSubstring("Not installed without Homebrew: Fd."))
		Expect(installed).To(Equal([]string{"Editor"}))
		Expect(run("n\n", "Fd", "Git")).To(Succeed())
		Expect(installed).To(Equal([]string{"Git"}))
		settings.ApplicationOverrides[3].Install[0].DependsOn = []string{"Git"}
		Expect(run("n\n", "Fd", "Editor")).To(Succeed())
		Expect(installed).To(Equal([]string{"Git", "Editor"}))
	})
	It("refuses Homebrew by name where its installer wouldn't work", func() {
		DeferCleanup(homebrew.SetForTesting("", "nobody is logged in"))
		Expect(run("", "Homebrew")).To(MatchError(ContainSubstring("DevEx can't install Homebrew here: nobody is logged in")))
		Expect(installed).To(BeEmpty())
	})
	It("counts a Homebrew that another program installed", func() {
		Expect(tui.InstalledApps(context.Background(), settings.ApplicationOverrides[:1])).To(BeEmpty())
		Expect(statusProbe(context.Background(), types.AppConfig{BaseConfig: types.BaseConfig{Name: homebrew.App}})).To(BeFalse())
		DeferCleanup(homebrew.SetForTesting(home, ""))
		Expect(tui.InstalledApps(context.Background(), settings.ApplicationOverrides[:1])).To(HaveKey(homebrew.App))
		Expect(statusProbe(context.Background(), types.AppConfig{BaseConfig: types.BaseConfig{Name: homebrew.App}})).To(BeTrue())
	})
	It("stops an automated setup whose Git host needs it", func() {
		selection, err := agentapi.SelectApplicationsWithWarnings(context.Background(), settings, agentapi.PlanRequest{Names: []string{"Editor"}})
		Expect(err).NotTo(HaveOccurred())
		host := []types.CrossPlatformApp{settings.ApplicationOverrides[0], settings.ApplicationOverrides[1]}
		Expect(requireSetupPrerequisites(&selection, host, repo, false)).To(MatchError(ContainSubstring("needs it for Fd")))
		Expect(requireSetupPrerequisites(&selection, host, repo, true)).To(Succeed())
		Expect(selection.Warnings).To(ContainElement(ContainSubstring("this plan needs it for Fd")))
		named, err := agentapi.SelectApplicationsWithWarnings(context.Background(), settings, agentapi.PlanRequest{Names: []string{"Homebrew"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(requireSetupPrerequisites(&named, host, repo, false)).To(Succeed())
	})
	It("says why and installs the rest where Homebrew can't be installed", func() {
		DeferCleanup(homebrew.SetForTesting("", "no Intel"))
		Expect(run("", "Fd", "Editor")).To(Succeed())
		Expect(out.String()).To(ContainSubstring("These need Homebrew: Fd. DevEx can't install it here: no Intel."))
		Expect(installed).To(Equal([]string{"Editor"}))
	})

	Describe("without a terminal", func() {
		BeforeEach(func() { installHasTerminal = func(*cobra.Command) bool { return false } })

		It("stops before the first change and names the command", func() {
			Expect(run("", "Fd", "Editor")).To(MatchError(And(
				ContainSubstring("this plan needs it for Fd, so nothing was changed"),
				ContainSubstring("devex install homebrew"), ContainSubstring("https://brew.sh"))))
			Expect(installed).To(BeEmpty())
		})
		It("lists Homebrew in a dry run", func() {
			viper.Set("dry-run", true)
			Expect(run("", "Fd", "--format", "json")).To(Succeed())
			var plan struct {
				Roots    []string `json:"roots"`
				Warnings []string `json:"warnings"`
			}
			Expect(json.Unmarshal([]byte(out.String()[strings.Index(out.String(), "{"):]), &plan)).To(Succeed())
			Expect(plan.Roots).To(Equal([]string{"Homebrew", "Fd"}))
			Expect(plan.Warnings).To(ContainElement(ContainSubstring("Homebrew isn't installed, and this plan needs it for Fd.")))
		})
		It("fails a dry run that would fail", func() {
			DeferCleanup(homebrew.SetForTesting("", "no Intel"))
			viper.Set("dry-run", true)
			Expect(run("", "Fd")).To(MatchError(ContainSubstring("Fd needs Homebrew, which isn't installed: no Intel.")))
		})
	})

	It("stops a template that needs it, unless the template installs it", func() {
		step := func(id, name, provider, command string) templates.PlannedStep {
			planned := templates.PlannedStep{ID: id, Type: templates.StepTypePlugin}
			if name != "" {
				planned.Type, planned.App = templates.StepTypeApp, &types.AppConfig{BaseConfig: types.BaseConfig{Name: name}, InstallMethod: provider}
			}
			planned.Request.Plugin, planned.Request.Command = "package-manager-"+provider, command
			return planned
		}
		check := func(steps ...templates.PlannedStep) error { return requireTemplatePrerequisites(&out, steps, false) }
		own, added := step("homebrew", "Homebrew", "vendor", "install"), step("homebrew", "Homebrew", "vendor", "install")
		added.Implicit = true
		fd := step("fd", "Fd", "brew", "install")
		fd.DependsOn = []string{"homebrew"} // as the planner orders them
		Expect(check(added, fd)).To(MatchError(ContainSubstring("needs it for Fd")))
		out.Reset()
		Expect(requireTemplatePrerequisites(&out, []templates.PlannedStep{added, fd}, true)).To(Succeed())
		Expect(out.String()).To(ContainSubstring("This template would stop here: Homebrew isn't installed"))
		Expect(check(own, fd)).To(Succeed())
		Expect(check(own)).To(Succeed())
		other := step("other", "Other", "vendor", "install")
		other.DependsOn = []string{"homebrew"}
		Expect(check(added, other)).To(MatchError(ContainSubstring("needs it for Other")))
		Expect(check(added)).To(MatchError(ContainSubstring("needs it for step homebrew")))
		Expect(check(own, other)).To(Succeed())

		tools := step("tools", "", "brew", "ensure-installed")
		Expect(check(tools)).To(MatchError(ContainSubstring("needs it for step tools")))
		Expect(check(own, tools)).To(MatchError(ContainSubstring("needs it for step tools")), "it may run first")
		tools.DependsOn = []string{"homebrew"}
		Expect(check(own, tools)).To(Succeed())
		command := step("rg", "Rg", "brew", "install")
		command.App.InstallMethod = types.InstallMethodPlugin
		Expect(check(command)).To(MatchError(ContainSubstring("needs it for Rg")))
		Expect(check(step("ask", "Homebrew", "vendor", "is-installed"), added, fd)).To(MatchError(ContainSubstring("needs it for Fd")))
		Expect(check(step("old", "Fd", "brew", "uninstall"))).To(Succeed())

		restore := homebrew.SetForTesting("", "nobody is logged in")
		Expect(check(own, fd)).To(MatchError(ContainSubstring("nobody is logged in")))
		restore()
		DeferCleanup(homebrew.SetForTesting(home, ""))
		Expect(check(added, fd)).To(Succeed())
	})

	It("drops what depends on a dropped application", func() {
		selection, err := agentapi.SelectApplicationsWithWarnings(context.Background(), settings, agentapi.PlanRequest{Names: []string{"Finder", "Editor"}, DeclinedPrerequisites: []string{homebrew.App}})
		Expect(err).NotTo(HaveOccurred())
		Expect(selection.Apps).To(HaveExactElements(HaveField("Name", "Editor")))
	})
})
