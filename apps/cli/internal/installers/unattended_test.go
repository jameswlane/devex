package installers

import (
	"context"
	"encoding/json"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"
)

type intentExecutor struct{}

func (intentExecutor) RunPlugin(ctx context.Context, _ string, req sdk.Request) (sdk.Response, error) {
	payload, err := json.Marshal(req)
	if err != nil {
		return sdk.Response{}, err
	}
	return sdk.Response{}, sdk.ExecCommandWithContext(ctx, false, "intent", req.Command, string(payload))
}

var _ = Describe("Installer unattended intent", func() {
	DescribeTable("passes non-interactive intent on installation and removal", func(ci bool) {
		recorder := sdktest.NewRecorder(GinkgoT(), "intent")
		viper.Reset()
		DeferCleanup(viper.Reset)
		if ci {
			GinkgoT().Setenv("CI", "true")
		} else {
			viper.Set("non-interactive", true)
		}
		installer := &PluginBasedInstaller{method: "dnf", pluginBootstrap: intentExecutor{}}
		Expect(installer.Install("git", nil)).To(Succeed())
		Expect(installer.Uninstall("git", nil)).To(Succeed())
		Expect(recorder.Environment("intent", "DEVEX_UNATTENDED")).To(Equal([]string{"1", "1"}))
		calls := recorder.Calls("intent")
		Expect(calls).To(HaveLen(2))
		Expect(calls[0].Args[0]).To(Equal(sdk.CommandInstall))
		Expect(calls[1].Args[0]).To(Equal(sdk.CommandUninstall))
	}, Entry("non-interactive configuration", false), Entry("CI environment", true))
})
