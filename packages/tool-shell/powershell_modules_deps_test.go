package main

import (
	"context"
	"errors"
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
		oldRun, oldRepos := psRunScript, psReposFileExists
		psRunScript, psReposFileExists = env.run, func() bool { return true }
		DeferCleanup(func() { psRunScript, psReposFileExists = oldRun, oldRepos })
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
		Expect(env.installed[psEditionCoreKey]).To(BeEmpty())
		Expect(owned()).To(BeEmpty())
	})

	It("reports no change for a module the user already removed", func() {
		_, err := run(psActionApply, helper)
		Expect(err).NotTo(HaveOccurred())
		env.installed[psEditionCoreKey] = nil
		resp, err := run(psActionRemove)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveExactElements(HaveField("Changes", BeEmpty())))
		Expect(scripts("Uninstall-Module")).To(BeEmpty())
		Expect(owned()).To(BeEmpty())
	})
})
