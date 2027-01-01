package commands

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"
)

var _ = Describe("Visual Studio plain results", func() {
	var app types.CrossPlatformApp
	var result sdk.Result
	var repo *mocks.MockRepository
	var settings config.CrossPlatformSettings
	BeforeEach(func() {
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv("PATH", home)
		viper.Reset()
		DeferCleanup(viper.Reset)
		viper.Set(state.DBPathConfigKey, filepath.Join(home, "state.db"))
		DeferCleanup(types.PinCatalogOSForTesting("windows"))
		app = types.CrossPlatformApp{Name: "IDE", Install: []types.InstallOption{{Provider: "winget", Scope: "system", Config: map[string]any{
			"packages": []string{"Microsoft.VisualStudio.Community"}, "visual_studio": map[string]any{"components": []string{"android"}},
		}}}}
		repo = mocks.NewMockRepository()
		settings = config.CrossPlatformSettings{HomeDir: home, ApplicationOverrides: []types.CrossPlatformApp{app}}
		oldPrepare, oldBatch, oldInstall, oldTerminal, oldAuth := prepareApplicationInstallers, preparePackageBatch, installApplication, planTerminalInstalls, authorizeApplicationInstall
		DeferCleanup(func() {
			prepareApplicationInstallers, preparePackageBatch, installApplication, planTerminalInstalls, authorizeApplicationInstall = oldPrepare, oldBatch, oldInstall, oldTerminal, oldAuth
		})
		prepareApplicationInstallers = func(context.Context, pluginBootstrapProvider) error { return nil }
		authorizeApplicationInstall = func(context.Context, []types.CrossPlatformApp, bool) error { return nil }
		preparePackageBatch = func(context.Context, []types.CrossPlatformApp, types.Repository, config.CrossPlatformSettings) (tui.PackageBatch, error) {
			return tui.PackageBatch{}, nil
		}
		planTerminalInstalls = func(_ context.Context, apps []types.CrossPlatformApp, _ types.Repository, _ *sdk.ExecutableManager, _ bool) tui.TerminalPlan {
			return tui.TerminalPlan{Ready: apps}
		}
		installApplication = func(ctx context.Context, app types.CrossPlatformApp, _ config.CrossPlatformSettings, _ types.Repository) error {
			if app.Name != "IDE" {
				return nil
			}
			req, err := installers.BuildProviderRequest(sdk.CommandInstall, []types.CrossPlatformApp{app})
			if err != nil {
				return err
			}
			_, err = installers.RunProviderRequest(ctx, "winget", req)
			return err
		}
		result = sdk.Result{Item: "IDE", Status: sdk.StatusInstalled}
		DeferCleanup(installers.SetProviderRequestRunnerForTesting(func(context.Context, string, sdk.Request) (sdk.Response, error) {
			resp := sdk.Response{Results: []sdk.Result{result}}
			return resp, resp.Err()
		}))
	})
	DescribeTable("registers only successful changes and continues past installer cancellations", func(data, expected, status string, sentinel error) {
		result.Data = []byte(data)
		if sentinel != nil {
			result.Status = sdk.StatusFailed
			result.Error = "installer stopped"
		}
		next := types.CrossPlatformApp{Name: "Other", Install: []types.InstallOption{{Provider: "winget", Config: types.ProviderConfig([]string{"Other.Tool"}, nil)}}}
		var out bytes.Buffer
		observed := map[string]string{}
		err := runPlainInstallObserved(context.Background(), &out, []types.CrossPlatformApp{app, next}, repo, settings, nil, func(name, status string, _ error) { observed[name] = status }, true)
		Expect(out.String()).To(ContainSubstring(expected), "%v", err)
		Expect(observed).To(Equal(map[string]string{"IDE": status, "Other": "installed"}))
		_, lookupErr := repo.GetApp("IDE")
		Expect(lookupErr == nil).To(Equal(sentinel == nil))
		if sentinel != nil {
			Expect(errors.Is(err, sentinel)).To(BeTrue(), "%v", err)
			Expect(errors.Is(err, context.Canceled)).To(BeFalse())
		} else {
			Expect(err).NotTo(HaveOccurred())
		}
		if status == "restart_needed" {
			Expect(out.String()).To(ContainSubstring("installed 2 of 2 applications, 1 needs a restart"))
			Expect(out.String()).NotTo(ContainSubstring("installed IDE"))
		}
	}, Entry("restart", `{"restart_required":true}`, "restart needed IDE: restart Windows to finish", "restart_needed", nil),
		Entry("old plugin", "", "installed IDE\n", "installed", nil),
		Entry("cancelled", `{"reason":"cancelled"}`, "cancelled IDE:", "cancelled", installers.ErrInstallCancelled),
		Entry("admin", `{"reason":"administrator_rights"}`, "administrator rights needed IDE:", "administrator_required", installers.ErrAdministratorRights))

	It("reports an existing pending restart even if the batch skips installation", func() {
		preparePackageBatch = func(context.Context, []types.CrossPlatformApp, types.Repository, config.CrossPlatformSettings) (tui.PackageBatch, error) {
			result.Data = []byte(`{"restart_required":true}`)
			installers.NoteStudioCheck(app.Name, sdk.Response{Results: []sdk.Result{result}})
			return tui.PackageBatch{Preinstalled: map[string]bool{app.Name: true}}, nil
		}
		var out bytes.Buffer
		var observed string
		err := runPlainInstallObserved(context.Background(), &out, []types.CrossPlatformApp{app}, repo, settings, nil, func(_, status string, _ error) { observed = status }, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(observed).To(Equal("restart_needed"))
		Expect(out.String()).To(ContainSubstring(tui.RestartMessage(app.Name)))
	})

	It("names only the app that needs administrator rights when a rollback batch is refused", func() {
		other := app
		other.Name = "Other IDE"
		refusal := errors.Join(errors.New("IDE: blocked by policy"), tui.AdministratorRightsError("Other IDE"))
		var out bytes.Buffer
		observed := map[string]string{}
		reportBatchResults(&out, []types.CrossPlatformApp{app, other}, tui.NewOutcomeRecorder(), fmt.Errorf("cannot install the batch: %w", refusal), func(name, status string, _ error) { observed[name] = status })
		Expect(observed).To(Equal(map[string]string{"IDE": "failed", "Other IDE": "administrator_required"}))
		Expect(out.String()).NotTo(ContainSubstring("administrator rights needed IDE:"))
	})

	It("does not blame administrator rights for an app that never ran", func() {
		other := app
		other.Name = "Other IDE"
		outcomes := tui.NewOutcomeRecorder()
		outcomes.Record("IDE", tui.OutcomeAdministratorRequired, installers.ErrAdministratorRights)
		observed := map[string]string{}
		reportBatchResults(&bytes.Buffer{}, []types.CrossPlatformApp{app, other}, outcomes, installers.ErrAdministratorRights, func(name, status string, _ error) { observed[name] = status })
		Expect(observed).To(Equal(map[string]string{"IDE": "administrator_required", "Other IDE": "failed"}))
	})

	It("reports a restart in rollback mode after registration", func() {
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		result.Data = []byte(`{"restart_required":true}`)
		var out bytes.Buffer
		var observed string
		err := runObservedRollback(context.Background(), &out, []types.CrossPlatformApp{app}, repo, settings, nil, func(_, status string, _ error) { observed = status })
		Expect(err).NotTo(HaveOccurred())
		Expect(observed).To(Equal("restart_needed"))
		Expect(out.String()).To(ContainSubstring(tui.RestartMessage(app.Name)))
	})
})
