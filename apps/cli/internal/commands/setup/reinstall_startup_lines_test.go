package setup

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/shellrc"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

type failingDefRepo struct {
	*mocks.MockRepository
	failSet bool
}

func (r *failingDefRepo) Set(key, value string) error {
	if r.failSet && strings.HasPrefix(key, "installed-app-definition:") {
		return errors.New("def save failed")
	}
	return r.MockRepository.Set(key, value)
}

var _ = Describe("Automated setup removes old startup lines on reinstall", func() {
	const (
		bashrcRel  = ".bashrc"
		userBashrc = "# user bashrc\n"
		appStay    = "stay"
		v1Line     = "export AUTO_STAY=v1"
		v2Line     = "export AUTO_STAY=v2"
		v1Dir      = "~/auto-stay-v1"
		v2Dir      = "~/auto-stay-v2"
	)

	var (
		home     string
		repo     *failingDefRepo
		settings config.CrossPlatformSettings
	)

	readBashrc := func() string {
		GinkgoHelper()
		data, err := fs.ReadFile(os.DirFS(home), bashrcRel)
		Expect(err).NotTo(HaveOccurred())
		return string(data)
	}

	scriptApp := func(line, dir string) types.CrossPlatformApp {
		return types.CrossPlatformApp{
			Name: appStay, Description: "automated setup app", Category: "Utilities",
			Install: []types.InstallOption{{
				Provider: "script",
				Config:   map[string]any{"options": map[string]any{"command": "true", "uninstall_command": "true"}},
				Hooks:    types.Hooks{PostInstall: []types.InstallCommand{{ShellInit: map[string]string{"bash": line}, Path: []string{dir}}}},
			}},
		}
	}

	BeforeEach(func() {
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		var err error
		home, err = filepath.EvalSymlinks(GinkgoT().TempDir())
		Expect(err).NotTo(HaveOccurred())
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv("SHELL", "/bin/bash")
		Expect(os.WriteFile(filepath.Join(home, bashrcRel), []byte(userBashrc), 0o600)).To(Succeed())

		repo = &failingDefRepo{MockRepository: mocks.NewMockRepository()}
		settings = config.CrossPlatformSettings{HomeDir: home}

		oldBatch := preparePackageBatch
		DeferCleanup(func() { preparePackageBatch = oldBatch })
		preparePackageBatch = func(context.Context, []types.CrossPlatformApp, types.Repository, config.CrossPlatformSettings) (tui.PackageBatch, error) {
			return tui.PackageBatch{}, nil
		}
	})

	Describe("with an installed app", func() {
		var app types.CrossPlatformApp
		BeforeEach(func(ctx SpecContext) {
			if runtime.GOOS == "windows" {
				Skip("requires POSIX shell for script provider")
			}
			app = scriptApp(v1Line, v1Dir)
			failures, err := installAutomatedApps(ctx, []types.CrossPlatformApp{app}, nil, nil, settings, repo)
			Expect(err).NotTo(HaveOccurred())
			Expect(failures).To(BeEmpty())
			app.Verify.Binary = "sh"
		})
		It("keeps unchanged setup out of the terminal handoff report", func(ctx SpecContext) {
			m := SetupModel{repo: repo, settings: settings, step: StepComplete}
			var remaining strings.Builder
			c := tui.WithOutcomeRecorder(ctx, m.installation.outcomeRecorder())
			Expect(runAppInstallation(c, []types.CrossPlatformApp{app}, repo, settings, &remaining, nil, nil)).To(Succeed())
			m.installation.terminalReport = remaining.String()
			Expect(m.CompletionReport()).To(ContainSubstring("Setup Complete"))
			Expect(runAppInstallation(c, []types.CrossPlatformApp{app}, repo, settings, nil, nil, nil)).To(Succeed())
		})
		It("lists the changes when the confirmation is checked in the background", func(ctx SpecContext) {
			split, check := splitsByTerminal, installedAppsCheck
			DeferCleanup(func() { splitsByTerminal, installedAppsCheck = split, check })
			splitsByTerminal = true
			installedAppsCheck = func(context.Context, []types.CrossPlatformApp) map[string]bool { return map[string]bool{appStay: true} }
			changed := scriptApp(v2Line, v2Dir)
			changed.Default = true
			settings.ApplicationOverrides = []types.CrossPlatformApp{changed}
			settings.Catalog = nil
			m := &SetupModel{ctx: ctx, repo: repo, settings: settings, step: StepConfirmation, system: SystemInfo{detectedPlatform: platform.DetectionResult{OS: "windows"}}}
			updated, _ := m.Update(m.refreshConfirmation()())
			Expect(updated.(*SetupModel).selections.installedChanges[appStay]).To(ContainElements(ContainSubstring(v2Line), ContainSubstring("Would remove from")))
		})
		DescribeTable("ignores unavailable apps sharing a startup line", func(ctx SpecContext, reason string) {
			m := SetupModel{repo: repo, settings: settings}
			m.selections.alreadyInstalled = map[string]bool{appStay: true}
			other := planItem{app: scriptApp(v1Line, v1Dir)}
			other.app.Name = "another"
			switch reason {
			case "deferred":
				m.installation.deferredApps = map[string]bool{other.app.Name: true}
			case "refused":
				m.installation.refused = []tui.AppResult{{Name: other.app.Name, Err: errors.New(reason)}}
			case "channel":
				other.channelErr = errors.New(reason)
			}
			m.refreshPluginPreviews(ctx, []planItem{{app: scriptApp(v2Line, v2Dir)}, other})
			Expect(m.selections.installedChanges[appStay]).To(ContainElement(ContainSubstring("Would remove from")))
		}, Entry("deferred", "deferred"), Entry("refused", "refused"), Entry("channel", "channel"))
	})

	It("previews and applies installed declarative updates without rerunning the script", func(ctx SpecContext) {
		if runtime.GOOS == "windows" {
			Skip("requires POSIX shell for script provider")
		}
		original := scriptApp(v1Line, v1Dir)
		failures, err := installAutomatedApps(ctx, []types.CrossPlatformApp{original}, nil, nil, settings, repo)
		Expect(err).NotTo(HaveOccurred())
		Expect(failures).To(BeEmpty())
		changed := scriptApp(v2Line, v2Dir)
		changed.Install[0].Config = map[string]any{"options": map[string]any{"command": "false"}}
		installed := map[string]bool{appStay: true}
		model := SetupModel{repo: repo, settings: settings}
		model.selections.alreadyInstalled = installed
		model.refreshPluginPreviews(ctx, []planItem{{app: changed}})
		Expect(strings.Join(model.selections.installedChanges[appStay], "\n")).To(And(ContainSubstring(v2Line), ContainSubstring("Would remove from")))
		Expect(readBashrc()).NotTo(ContainSubstring(v2Line))
		outcomes := tui.NewOutcomeRecorder()
		failures, err = installAutomatedApps(ctx, []types.CrossPlatformApp{changed}, installed, outcomes, settings, repo)
		Expect(err).NotTo(HaveOccurred())
		Expect(failures).To(BeEmpty())
		Expect(outcomes.Results()[0].Outcome).To(Equal(tui.OutcomeUpdated))
		Expect(readBashrc()).To(And(ContainSubstring(v2Line), Not(ContainSubstring(v1Line))))
	})

	It("removes old startup lines after reinstall succeeds, and keeps them when registration fails", func(ctx SpecContext) {
		if runtime.GOOS == "windows" {
			Skip("requires POSIX shell for script provider")
		}
		v1 := scriptApp(v1Line, v1Dir)
		failures, err := installAutomatedApps(ctx, []types.CrossPlatformApp{v1}, nil, nil, settings, repo)
		Expect(err).NotTo(HaveOccurred())
		Expect(failures).To(BeEmpty())
		Expect(readBashrc()).To(And(ContainSubstring(v1Line), ContainSubstring("auto-stay-v1")))

		// Registration fails: old lines stay.
		repo.failSet = true
		v2 := scriptApp(v2Line, v2Dir)
		failures, err = installAutomatedApps(ctx, []types.CrossPlatformApp{v2}, nil, nil, settings, repo)
		Expect(err).NotTo(HaveOccurred())
		Expect(failures).To(ContainElement(ContainSubstring("failed to register " + appStay)))
		Expect(readBashrc()).To(And(ContainSubstring(v1Line), ContainSubstring(v2Line)))

		// Successful retry removes old lines and keeps them in the record.
		repo.failSet = false
		failures, err = installAutomatedApps(ctx, []types.CrossPlatformApp{v2}, nil, nil, settings, repo)
		Expect(err).NotTo(HaveOccurred())
		Expect(failures).To(BeEmpty())
		Expect(readBashrc()).To(And(
			ContainSubstring(v2Line),
			ContainSubstring("auto-stay-v2"),
			Not(ContainSubstring(v1Line)),
			Not(ContainSubstring("auto-stay-v1")),
		))
		rec, err := shellrc.Recorded(appStay)
		Expect(err).NotTo(HaveOccurred())
		Expect(rec.Init["bash"]).To(ContainElements(v1Line, v2Line))
	})
})
