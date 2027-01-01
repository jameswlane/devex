package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/powershell"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("powershell-modules ownership", func() {
	var env *fakePSModulesEnv
	const (
		app    = "App"
		helper = "Helper"
	)

	BeforeEach(func() {
		root := GinkgoT().TempDir()
		testhost.SetHome(GinkgoT(), root)
		GinkgoT().Setenv("DEVEX_STATE_DIR", filepath.Join(root, "state"))
		useFakeWindowsPlatform(true)
		DeferCleanup(powershell.UseForTest(func(context.Context) ([]powershell.Edition, error) {
			return []powershell.Edition{{Name: "PowerShell 7", Version: "7.7.1", Core: true, Policy: "RemoteSigned"}}, nil
		}))
		env = newFakePSModulesEnv()
		oldRun := psRunScript
		psRunScript = env.run
		DeferCleanup(func() { psRunScript = oldRun })
		env.gallery["helper"] = []psFoundModule{{Name: helper, Version: "2.0.0"}}
		env.gallery["app"] = []psFoundModule{
			{Name: app, Version: "1.0.0", Dependencies: psJSONList[string]{helper}},
			{Name: helper, Version: "2.0.0"},
		}
	})

	run := func(action string, modules ...any) (sdk.Response, error) {
		req := sdktest.NewRequest(psModulesCommand).Item(ShellItem{ID: action}).Settings(map[string]any{"powershell_modules": modules}).Build()
		return sdktest.RunProvider(context.Background(), NewShellPlugin(), req)
	}
	// preview returns what a dry run prints, which also fails when a step would.
	preview := func(action string, modules ...any) string {
		GinkgoHelper()
		req := sdktest.NewRequest(psModulesCommand).Item(ShellItem{ID: action}).Settings(map[string]any{"powershell_modules": modules}).DryRun(true).Build()
		return capturedStdout(func() {
			_, _ = sdktest.RunProvider(context.Background(), NewShellPlugin(), req)
		})
	}
	scripts := func(command string) []string {
		var found []string
		for _, call := range env.calls {
			if strings.Contains(call.script, "\n"+command) {
				found = append(found, extractQuotedAfter(call.script, command+" -Name ")+" "+extractQuotedAfter(call.script, "-RequiredVersion "))
			}
		}
		return found
	}
	local := func(name, version string) psLocalModule {
		return psLocalModule{Name: name, Version: version, Location: env.userRoots[psEditionCoreKey] + `\` + name + `\` + version}
	}
	owned := func() []psModuleRecord {
		state, err := loadPSModuleState()
		Expect(err).NotTo(HaveOccurred())
		return state.Modules
	}

	It("refuses a dependency version that Install-Module would fetch next to the installed one", func() {
		env.installed[psEditionCoreKey] = []psLocalModule{local(helper, "1.0.0")}
		_, err := run(psActionApply, app)
		Expect(err).To(MatchError(ContainSubstring("needs Helper 2.0.0, not 1.0.0. Add Helper with version 2.0.0")))
		_, err = run(psActionApply, app, helper)
		Expect(err).To(MatchError(ContainSubstring("needs Helper 2.0.0, not 1.0.0")))
		Expect(scripts("Install-Module")).To(BeEmpty())
		Expect(owned()).To(BeEmpty())
	})

	It("installs a dependency first and removes it last", func() {
		_, err := run(psActionApply, app, helper)
		Expect(err).NotTo(HaveOccurred())
		Expect(scripts("Install-Module")).To(Equal([]string{"Helper 2.0.0", "App 1.0.0"}))
		_, err = run(psActionApply)
		Expect(err).NotTo(HaveOccurred())
		Expect(scripts("Uninstall-Module")).To(Equal([]string{"App 1.0.0", "Helper 2.0.0"}))

		_, err = run(psActionApply, app, helper)
		Expect(err).NotTo(HaveOccurred())
		env.calls = nil
		_, err = run(psActionRemove)
		Expect(err).NotTo(HaveOccurred())
		Expect(scripts("Uninstall-Module")).To(Equal([]string{"App 1.0.0", "Helper 2.0.0"}))
		Expect(owned()).To(BeEmpty())
	})

	It("doesn't claim the user's module when the pin spells its version shorter", func() {
		env.installed[psEditionCoreKey] = []psLocalModule{local(helper, "2.0.0")}
		_, err := run(psActionApply, map[string]any{"name": helper, "version": "2.0"})
		Expect(err).NotTo(HaveOccurred())
		Expect(scripts("Install-Module")).To(BeEmpty())
		Expect(owned()).To(BeEmpty())
	})

	It("removes its own version once the user has the newly pinned one", func() {
		_, err := run(psActionApply, helper)
		Expect(err).NotTo(HaveOccurred())
		env.installed[psEditionCoreKey] = append(env.installed[psEditionCoreKey], local(helper, "3.0.0"))
		_, err = run(psActionApply, map[string]any{"name": helper, "version": "3.0.0"})
		Expect(err).NotTo(HaveOccurred())
		Expect(env.installed[psEditionCoreKey]).To(ConsistOf(local(helper, "3.0.0")))
		Expect(owned()).To(BeEmpty())
	})

	It("keeps the pending record when it can't tell whether an interrupted install finished", func() {
		lost := errors.New("PowerShell stopped")
		psRunScript = func(ctx context.Context, ed powershell.Edition, script string) ([]byte, error) {
			if strings.Contains(script, "\nInstall-Module") {
				_, err := env.run(ctx, ed, script)
				return nil, errors.Join(err, lost)
			}
			if strings.Contains(script, "Get-InstalledModule") {
				return nil, lost
			}
			return env.run(ctx, ed, script)
		}
		_, err := run(psActionApply, helper)
		Expect(err).To(MatchError(ContainSubstring(lost.Error())))
		Expect(owned()).To(HaveExactElements(HaveField("Status", psStatePending)))

		psRunScript = env.run
		_, err = run(psActionRemove)
		Expect(err).NotTo(HaveOccurred())
		Expect(env.installed[psEditionCoreKey]).To(HaveLen(1), "the user may have installed it since")
		Expect(owned()).To(BeEmpty())
	})

	It("never removes a copy outside the CurrentUser folder", func() {
		_, err := run(psActionApply, helper)
		Expect(err).NotTo(HaveOccurred())
		shared := psLocalModule{Name: helper, Version: "2.0.0", Location: `C:\Program Files\PowerShell\Modules\Helper\2.0.0`}
		env.installed[psEditionCoreKey] = append(env.installed[psEditionCoreKey], shared)
		_, err = run(psActionRemove)
		Expect(err).To(MatchError(ContainSubstring("the same version is also in " + shared.Location)))
		Expect(owned()).To(HaveLen(1))

		By("refusing it in the dry run too, and before it installs another version")
		Expect(preview(psActionRemove)).To(And(ContainSubstring("Would fail: "), ContainSubstring(shared.Location), Not(ContainSubstring("Would uninstall"))))
		env.gallery["helper"][0].Version = "3.0.0"
		pinned := map[string]any{"name": helper, "version": "3.0.0"}
		Expect(preview(psActionApply, pinned)).To(And(ContainSubstring("Would fail: "), Not(ContainSubstring("Would install"))))
		env.calls = nil
		_, err = run(psActionApply, pinned)
		Expect(err).To(MatchError(ContainSubstring("it replaces 2.0.0: the same version is also in")))
		Expect(scripts("Install-Module")).To(BeEmpty())

		env.installed[psEditionCoreKey] = []psLocalModule{shared}
		Expect(preview(psActionApply, pinned)).To(And(ContainSubstring("Would install"), Not(ContainSubstring("replaces"))))
		_, err = run(psActionApply, pinned)
		Expect(err).NotTo(HaveOccurred())
		Expect(env.installed[psEditionCoreKey]).To(ConsistOf(shared, local(helper, "3.0.0")))
		Expect(scripts("Uninstall-Module")).To(BeEmpty())
		Expect(owned()).To(HaveExactElements(HaveField("Version", "3.0.0")))
	})

	It("doesn't let a dependency bring back the version that a new pin replaces", func() {
		_, err := run(psActionApply, helper)
		Expect(err).NotTo(HaveOccurred())
		env.calls = nil
		env.gallery["helper"][0].Version = "3.0.0"
		_, err = run(psActionApply, map[string]any{"name": helper, "version": "3.0.0"}, app)
		Expect(err).To(MatchError(ContainSubstring("App because it needs Helper 2.0.0, not 3.0.0")))
		Expect(scripts("Install-Module")).To(Equal([]string{"Helper 3.0.0"}))
	})

	It("keeps the record when an uninstall leaves the files behind", func() {
		_, err := run(psActionApply, helper)
		Expect(err).NotTo(HaveOccurred())
		psRunScript = func(ctx context.Context, ed powershell.Edition, script string) ([]byte, error) {
			if strings.Contains(script, "\nUninstall-Module") {
				return nil, nil
			}
			return env.run(ctx, ed, script)
		}
		_, err = run(psActionRemove)
		Expect(err).To(MatchError(ContainSubstring("PowerShell still lists it in")))
		Expect(owned()).To(HaveLen(1))
	})

	It("keeps the record when an uninstall leaves files but no module", func() {
		env.userRoots[psEditionCoreKey] = filepath.Join(GinkgoT().TempDir(), "Modules")
		_, err := run(psActionApply, helper)
		Expect(err).NotTo(HaveOccurred())
		left := local(helper, "2.0.0").Location
		Expect(os.MkdirAll(left, 0o700)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(left, "payload.dll"), nil, 0o600)).To(Succeed())
		_, err = run(psActionRemove)
		Expect(err).To(MatchError(ContainSubstring("its files are still in " + left)))
		Expect(preview(psActionRemove)).To(ContainSubstring("Would fail: "))
		_, err = run(psActionRemove)
		Expect(err).To(MatchError(ContainSubstring("its files are still in "+left)), "a retry must not forget it")
		Expect(owned()).To(HaveLen(1))

		Expect(os.Remove(filepath.Join(left, "payload.dll"))).To(Succeed())
		_, err = run(psActionRemove)
		Expect(err).NotTo(HaveOccurred())
		Expect(owned()).To(BeEmpty())
	})

	It("manages no module in a folder that PowerShellGet reads as a pattern", func() {
		env.userRoots[psEditionCoreKey] = `C:\Docs [work]\PowerShell\Modules`
		_, err := run(psActionApply, helper)
		Expect(err).To(MatchError(ContainSubstring("as a pattern")))
		Expect(scripts("Install-Module")).To(BeEmpty())

		env.installed[psEditionCoreKey] = []psLocalModule{local(helper, "2.0.0")}
		state, err := loadPSModuleState()
		Expect(err).NotTo(HaveOccurred())
		state.set(psModuleRecord{Edition: psEditionCoreKey, Name: helper, Version: "2.0.0", Status: psStateInstalled})
		Expect(savePSModuleState(state)).To(Succeed())
		Expect(preview(psActionRemove)).To(ContainSubstring("Would fail: "))
		_, err = run(psActionRemove)
		Expect(err).To(MatchError(ContainSubstring("as a pattern")))
		Expect(scripts("Uninstall-Module")).To(BeEmpty())
		Expect(owned()).To(HaveLen(1))
	})

	It("cleans up after PowerShellGet only in a dry run", func() {
		cleaned := func() (found []bool) {
			for _, call := range env.calls {
				if strings.Contains(call.script, "PSRepositories.xml") || strings.Contains(call.script, "Find-Module") {
					found = append(found, strings.Contains(call.script, "InstalledScriptInfos"))
				}
			}
			return found
		}
		preview(psActionApply, helper)
		Expect(cleaned()).To(Equal([]bool{true, true}))
		env.calls = nil
		_, err := run(psActionApply, helper)
		Expect(err).NotTo(HaveOccurred())
		Expect(cleaned()).To(Equal([]bool{false, false}))
	})

	It("doesn't take a prerelease for the pinned release", func() {
		env.installed[psEditionCoreKey] = []psLocalModule{local(helper, "2.0.0-preview1")}
		_, err := run(psActionApply, map[string]any{"name": helper, "version": "2.0.0"})
		Expect(err).NotTo(HaveOccurred())
		Expect(scripts("Install-Module")).To(Equal([]string{"Helper 2.0.0"}))
	})

	It("refuses a blank module name instead of removing everything", func() {
		_, err := run(psActionApply, helper)
		Expect(err).NotTo(HaveOccurred())
		req := sdktest.NewRequest(psModulesCommand).Item(ShellItem{Packages: []string{psActionRemove, " "}}).Build()
		_, err = sdktest.RunProvider(context.Background(), NewShellPlugin(), req)
		Expect(err).To(MatchError(ContainSubstring("usage:")))
		Expect(owned()).To(HaveLen(1))
	})

	It("prints the whole plan of a dry run", func() {
		_, err := run(psActionApply, helper)
		Expect(err).NotTo(HaveOccurred())
		env.gallery["other"] = []psFoundModule{{Name: "Other", Version: "1.0.0", Dependencies: psJSONList[string]{"Missing"}}}
		req := sdktest.NewRequest(psModulesCommand).Item(ShellItem{ID: psActionApply}).Settings(map[string]any{"powershell_modules": []any{app, "Other"}}).DryRun(true).Build()
		output := capturedStdout(func() {
			_, err = sdktest.RunProvider(context.Background(), NewShellPlugin(), req)
		})
		Expect(err).To(HaveOccurred())
		Expect(output).To(And(
			ContainSubstring("Would fail: PowerShell 7: refusing to install App because"),
			ContainSubstring("dependency Missing is neither installed nor listed"),
			ContainSubstring("Would uninstall DevEx-managed PowerShell module Helper 2.0.0"),
		))
		Expect(scripts("Uninstall-Module")).To(BeEmpty())
	})

	It("reports no change for a module the user already removed", func() {
		_, err := run(psActionApply, helper)
		Expect(err).NotTo(HaveOccurred())
		env.installed[psEditionCoreKey] = nil
		resp, err := run(psActionRemove)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveExactElements(
			And(HaveField("Item", "PowerShell 7/Helper"), HaveField("Changes", BeEmpty())),
			sdk.Result{Item: psActionRemove, Status: sdk.StatusNotInstalled},
		))
		Expect(scripts("Uninstall-Module")).To(BeEmpty())
		Expect(owned()).To(BeEmpty())
	})
})

// capturedStdout returns what run prints for someone who runs the command by hand.
func capturedStdout(run func()) string {
	GinkgoHelper()
	path := filepath.Join(GinkgoT().TempDir(), "stdout")
	file, err := os.Create(path)
	Expect(err).NotTo(HaveOccurred())
	stdout := os.Stdout
	os.Stdout = file
	defer func() { os.Stdout = stdout }()
	run()
	Expect(file.Close()).To(Succeed())
	output, err := os.ReadFile(path)
	Expect(err).NotTo(HaveOccurred())
	return string(output)
}
