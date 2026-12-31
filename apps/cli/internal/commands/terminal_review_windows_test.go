package commands

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"
)

var _ = Describe("Windows install preflight (#1563)", func() {
	var out bytes.Buffer
	var ctx context.Context
	var apps []types.CrossPlatformApp

	BeforeEach(func() {
		out.Reset()
		ctx = context.Background()
		sdktest.NewRecorder(GinkgoT(), "bash")
		sdk.DefaultPrivilegeAdapter = sdk.NewWindowsPrivilegeAdapter(func() (bool, error) { return false, nil })
		apps = []types.CrossPlatformApp{{Name: "Ready"}, {Name: "Conflict"}, {Name: "Machine"}, {Name: "Child", DependsOn: []string{"Machine"}}}
		for i := range apps {
			apps[i].Install = []types.InstallOption{{Provider: "winget", Scope: "user", Config: types.ProviderConfig([]string{"Example." + apps[i].Name}, nil)}}
		}
		apps[1].Install[0].Scope = "system"
		apps[1].Hooks.PostInstall = []types.InstallCommand{{Shell: "echo ready"}}
		apps[2].Install[0].Scope = "system"
	})
	DescribeTable("refuses the entire rollback batch", func(preview bool) {
		oldPrepare, oldInstall := prepareApplicationInstallers, installApplication
		DeferCleanup(func() { prepareApplicationInstallers, installApplication = oldPrepare, oldInstall })
		viper.Set(state.DBPathConfigKey, filepath.Join(GinkgoT().TempDir(), "state.db"))
		DeferCleanup(viper.Reset)
		prepareApplicationInstallers = func(context.Context, pluginBootstrapProvider) error { return nil }
		called := false
		installApplication = func(context.Context, types.CrossPlatformApp, config.CrossPlatformSettings, types.Repository) error {
			called = true
			return errors.New("unexpected install")
		}
		repo := mocks.NewMockRepository()
		if preview {
			ctx = context.WithValue(ctx, rollbackPreviewKey{}, true)
			Expect(previewInstallationWithSettings(ctx, apps, nil, config.CrossPlatformSettings{}, nil, &out, nil)).To(Succeed())
			Expect(out.String()).NotTo(ContainSubstring("Would install"))
			Expect(out.String()).To(ContainSubstring("would fail"))
		} else {
			err := runRollbackBatch(ctx, &out, apps, repo, config.CrossPlatformSettings{}, nil)
			Expect(called).To(BeFalse())
			Expect(err).To(HaveOccurred())
			out.WriteString(err.Error())
		}
		Expect(out.String()).To(And(ContainSubstring("Conflict: the system package"), ContainSubstring("Machine: Run as administrator"), ContainSubstring("Child: blocked")))
	}, Entry("live", false), Entry("preview", true))

	DescribeTable("shows the terminal required by the hook", func(provider string) {
		app := apps[0]
		app.Install[0] = types.InstallOption{Provider: provider}
		if provider == "script" {
			app.Install[0].Config = map[string]any{"options": map[string]any{"command": "echo ok"}}
		}
		app.Hooks.PreInstall = []types.InstallCommand{{Scope: "system", Shell: "echo hi"}}
		Expect(previewInstallationWithSettings(ctx, []types.CrossPlatformApp{app}, nil, config.CrossPlatformSettings{}, nil, &out, nil)).To(MatchError(tui.ErrPendingInstalls))
		Expect(out.String()).To(MatchRegexp("Would install Ready.*needs an elevated terminal"))
		Expect(out.String()).NotTo(ContainSubstring("needs a regular terminal"))
	}, Entry("script", "script"), Entry("hook-driven curlpipe", "curlpipe"))
})
