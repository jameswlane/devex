package tui

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/utils"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func windowsTerminal(elevated bool, commands ...string) *sdktest.Recorder {
	GinkgoHelper()
	recorder := sdktest.NewRecorder(GinkgoT(), commands...)
	original := sdk.NewPrivilegeResolver
	sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
		r := original()
		r.Elevated = elevated
		return r
	}
	sdk.DefaultPrivilegeAdapter = sdk.NewWindowsPrivilegeAdapter(func() (bool, error) { return elevated, nil })
	return recorder
}

func hookedApp(scope, hookScope string, pre bool) types.CrossPlatformApp {
	app := wingetApp("Editor", scope, types.ProviderConfig([]string{"Example.Editor"}, nil))
	hook := []types.InstallCommand{{Shell: "echo ready", Scope: hookScope}}
	if pre {
		app.Hooks.PreInstall = hook
	} else {
		app.Hooks.PostInstall = hook
	}
	return app
}

var _ = Describe("Windows shell hook planning (#1563)", func() {
	ctx := context.Background()
	planFor := func(preview bool, apps ...types.CrossPlatformApp) TerminalPlan {
		return PlanTerminalInstalls(ctx, apps, nil, sdk.NewExecutableManager(GinkgoT().TempDir()), preview)
	}
	DescribeTable("refuses incompatible hooks before either stage", func(elevated, pre bool, pkg, scope string) {
		rec := windowsTerminal(elevated, "bash", "winget")
		app := hookedApp(pkg, scope, pre)
		dep := wingetApp("Dependent", pkg, types.ProviderConfig([]string{"Example.Child"}, nil))
		dep.DependsOn = []string{app.Name}
		other := wingetApp("Independent", "user", types.ProviderConfig([]string{"Example.Other"}, nil))
		if elevated {
			other.Install[0].Scope = "system"
		}
		for _, preview := range []bool{true, false} {
			plan := planFor(preview, dep, app, other)
			var out bytes.Buffer
			err := plan.Report(&out, nil)
			Expect(out.String()).To(ContainSubstring("shell hook"))
			Expect(out.String()).To(ContainSubstring("dependency Editor"))
			Expect(plan.Ready).To(Equal([]types.CrossPlatformApp{other}))
			Expect(plan.Other).To(BeEmpty())
			if preview {
				Expect(err).NotTo(HaveOccurred())
				Expect(out.String()).To(ContainSubstring("would fail:"))
			} else {
				Expect(err).To(HaveOccurred())
				Expect(errors.Is(err, ErrPendingInstalls)).To(BeFalse())
			}
		}
		Expect(rec.Calls("bash")).To(BeEmpty())
		Expect(rec.Calls("winget")).To(BeEmpty())
	},
		Entry("default pre, regular", false, true, "system", ""),
		Entry("default post, elevated", true, false, "system", ""),
		Entry("user pre, elevated", true, true, "system", "user"),
		Entry("user post, regular", false, false, "system", "user"),
		Entry("system pre, regular", false, true, "user", "system"),
		Entry("system post, regular", false, false, "user", "system"),
		Entry("system pre, elevated", true, true, "user", "system"),
		Entry("system post, elevated", true, false, "user", "system"),
	)
	It("refuses mixed stages even when the package has no privilege metadata", func() {
		windowsTerminal(false, "bash")
		app := hookedApp("", "", true)
		app.Install[0].Provider = "script"
		app.Hooks.PostInstall = hookedApp("", "system", false).Hooks.PostInstall
		Expect(planFor(true, app).Ready).To(BeEmpty())
	})
	It("checks for bash before installation and still skips a present application", func() {
		windowsTerminal(false)
		app := hookedApp("user", "", false)
		var out bytes.Buffer
		Expect(planFor(true, app).Report(&out, nil)).To(Succeed())
		Expect(out.String()).To(ContainSubstring("would fail:"))
		Expect(out.String()).To(ContainSubstring("bash"))
		app.Install[0].Config["installed_binary"] = "sudo"
		Expect(planFor(false, app).Present).To(ContainElement(app.Name))
	})
	It("keeps declarative user copies working in an elevated terminal without bash", func() {
		windowsTerminal(true)
		home := os.Getenv("HOME")
		source := filepath.Join(home, "source")
		Expect(os.WriteFile(source, []byte("data"), 0o600)).To(Succeed())
		app := hookedApp("system", "", false)
		app.Hooks.PostInstall = []types.InstallCommand{{Copy: &types.CopyCommand{
			Source: source, Destination: filepath.Join(home, "destination"),
		}}}
		Expect(planFor(true, app).Ready).To(HaveLen(1))
		Expect(utils.RunInstallHooks(ctx, app.Hooks.PostInstall, utils.InstallHookRunOptions{})).To(Succeed())
		Expect(fs.ReadFile(os.DirFS(home), "destination")).To(BeEquivalentTo("data"))
	})

	It("resolves a relative elevated copy inside the account home", func() {
		windowsTerminal(true)
		home := os.Getenv("HOME")
		GinkgoT().Chdir(home)
		Expect(os.WriteFile("source", []byte("contents"), 0o600)).To(Succeed())
		Expect(utils.CopyUserFileWithContext(ctx, "source", "target")).To(Succeed())
		Expect(fs.ReadFile(os.DirFS(home), "target")).To(BeEquivalentTo("contents"))
	})
	It("refuses an elevated copy outside the account home", func() {
		windowsTerminal(true)
		destination := filepath.Join(GinkgoT().TempDir(), "outside")
		err := utils.CopyUserFileWithContext(ctx, filepath.Join(os.Getenv("HOME"), "source"), destination)
		Expect(err).To(MatchError(ContainSubstring("current user's home")))
		Expect(destination).NotTo(BeAnExistingFile())
	})
	It("records refusal before preparing a TUI install", func() {
		windowsTerminal(true, "bash")
		outcomes := NewOutcomeRecorder()
		prepared := false
		err := StartInstallationWithPreparation(WithOutcomeRecorder(ctx, outcomes), []types.CrossPlatformApp{hookedApp("system", "", false)}, nil, config.CrossPlatformSettings{}, &bytes.Buffer{}, nil, func([]types.CrossPlatformApp) error {
			prepared = true
			return errors.New("should not prepare")
		})
		Expect(prepared).To(BeFalse())
		Expect(err).To(HaveOccurred())
		Expect(outcomes.Results()).To(HaveExactElements(HaveField("Outcome", OutcomeFailed)))
	})
	DescribeTable("reports incompatible shell steps together in JSON", func(mixed bool) {
		windowsTerminal(false, "bash")
		app := hookedApp("system", "user", false)
		if mixed {
			app.Hooks.PreInstall = []types.InstallCommand{{Shell: "echo first", Scope: "system"}}
		}
		var preview HookPreview
		pre, post, err := preview.Steps(ctx, app, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(post).To(HaveLen(1))
		for _, step := range append(pre, post...) {
			Expect(step.Error).To(ContainSubstring("different Windows terminals"))
		}
	}, Entry("package mismatch", false), Entry("mixed stages", true))

	It("checks both stages before a standalone install or upgrade", func() {
		rec := windowsTerminal(false, "bash")
		installers.EnableTestMode()
		DeferCleanup(installers.DisableTestMode)
		app := hookedApp("system", "user", true)
		err := installers.InstallApp(ctx, app.ToLegacyAppConfig(), config.CrossPlatformSettings{}, nil)
		Expect(rec.Calls("bash")).To(BeEmpty())
		Expect(err).To(MatchError(ContainSubstring("different Windows terminals")))
		app.Install[0].Config = types.ProviderConfig([]string{"Example.Editor"}, map[string]any{"flags": []string{"--scope=user"}})
		Expect(installers.InstallApp(ctx, app.ToLegacyAppConfig(), config.CrossPlatformSettings{}, nil)).To(Succeed())
		Expect(rec.Calls("bash")).To(HaveLen(1))
	})
	It("shows the failure on a template hook step", func() {
		windowsTerminal(true, "bash")
		var preview HookPreview
		app := hookedApp("system", "", false)
		_, post, err := preview.TemplateSteps(ctx, app.ToLegacyAppConfig(), nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(post).To(HaveLen(1))
		Expect(post[0].Lines()).To(ContainElement(ContainSubstring("would fail:")))
	})
})
