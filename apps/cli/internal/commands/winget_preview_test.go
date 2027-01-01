package commands

import (
	"bytes"
	"context"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var _ = Describe("The scope a dry run shows for winget (#957)", func() {
	app := func(name string, flags ...string) types.CrossPlatformApp {
		return types.CrossPlatformApp{Name: name, Install: []types.InstallOption{{
			Provider: "winget",
			Config:   map[string]any{"packages": []string{"Example." + name}, "options": map[string]any{"flags": flags}},
		}}}
	}

	It("names the scope and terminal of every application, without the winget plugin on disk", func() {
		testhelper.SetProfileEnv(GinkgoT(), GinkgoT().TempDir())
		DeferCleanup(types.PinCatalogOSForTesting("windows"))
		// The split between terminals only happens on Windows, so give its result.
		original := planTerminalInstalls
		DeferCleanup(func() { planTerminalInstalls = original })
		planTerminalInstalls = func(_ context.Context, apps []types.CrossPlatformApp, _ types.Repository, _ *sdk.ExecutableManager, preview bool) tui.TerminalPlan {
			Expect(preview).To(BeTrue())
			return tui.TerminalPlan{Ready: apps[1:3], Other: []string{"Chrome"}, Present: []string{"Installed"}}
		}
		var out bytes.Buffer
		apps := []types.CrossPlatformApp{app("Chrome", "--scope=machine"), app("Editor", "--scope", "user"), app("Shell"), app("Installed", "--scope=user")}
		Expect(previewInstallationWithSettings(context.Background(), apps, nil, config.CrossPlatformSettings{}, nil, &out, nil)).To(MatchError(tui.ErrPendingInstalls))
		text := out.String()
		Expect(text).To(MatchRegexp(`Would install Chrome.*\(scope: machine, needs an elevated terminal; its plugin can't describe its work\)`))
		Expect(text).To(MatchRegexp(`Would install Editor.*\(scope: user, intended user: .*elevation required: false; its plugin can't describe its work\)`))
		Expect(text).To(MatchRegexp(`Would install Shell.*\(scope: user, intended user: .*elevation required: false; its plugin can't describe its work\)`))
		Expect(text).To(ContainSubstring("Already installed: Installed"))
		Expect(text).NotTo(ContainSubstring("Would install Installed"))
	})

	It("says when an application needs a regular terminal", func() {
		testhelper.SetProfileEnv(GinkgoT(), GinkgoT().TempDir())
		original := planTerminalInstalls
		DeferCleanup(func() { planTerminalInstalls = original })
		planTerminalInstalls = func(context.Context, []types.CrossPlatformApp, types.Repository, *sdk.ExecutableManager, bool) tui.TerminalPlan {
			return tui.TerminalPlan{Other: []string{"Editor"}}
		}
		var out bytes.Buffer
		Expect(previewInstallationWithSettings(context.Background(), []types.CrossPlatformApp{app("Editor", "--scope=user")}, nil, config.CrossPlatformSettings{}, nil, &out, nil)).To(MatchError(tui.ErrPendingInstalls))
		Expect(out.String()).To(MatchRegexp(`Would install Editor.*\(scope: user, needs a regular terminal; its plugin can't describe its work\)`))
	})
})
