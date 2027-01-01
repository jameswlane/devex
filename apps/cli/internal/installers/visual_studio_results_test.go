package installers

import (
	"context"
	"encoding/json"
	"errors"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Visual Studio provider results", func() {
	var req sdk.Request
	var resp sdk.Response
	BeforeEach(func() {
		req = sdk.NewRequest(sdk.CommandInstall)
		req.Items = []json.RawMessage{[]byte(`{"id":"Studio","visual_studio":{"components":["abc"]}}`)}
		resp = sdk.Response{Results: []sdk.Result{{Item: "Studio", Status: sdk.StatusInstalled, Data: []byte(`{"restart_required":true}`)}}}
	})
	It("scopes a restart to one app and consumes it only once", func() {
		Expect(noteStudioChanges(wingetPluginName, req, resp, nil)).To(Succeed())
		Expect(TakeRestartRequired("other")).To(BeFalse())
		Expect(TakeRestartRequired("studio")).To(BeTrue())
		Expect(TakeRestartRequired("studio")).To(BeFalse())
	})
	DescribeTable("reads a restart from the plugins that change Windows", func(plugin string, command string, want bool) {
		req.Command = command
		Expect(noteChanges(plugin, req, resp, nil)).To(Succeed())
		Expect(TakeRestartRequired("Studio")).To(Equal(want))
	},
		Entry("features", "package-manager-windows-feature", sdk.CommandInstall, true),
		Entry("downloads", "package-manager-vendor", sdk.CommandUpgrade, true),
		Entry("a removal", "package-manager-vendor", sdk.CommandUninstall, false),
		Entry("another plugin", "package-manager-other", sdk.CommandInstall, false))
	It("ignores other providers and ordinary winget items", func() {
		Expect(noteStudioChanges("package-manager-other", req, resp, nil)).To(Succeed())
		req.Items = []json.RawMessage{[]byte(`{"id":"Studio"}`)}
		Expect(noteStudioChanges(wingetPluginName, req, resp, nil)).To(Succeed())
		Expect(TakeRestartRequired("Studio")).To(BeFalse())
	})
	It("keeps the restart of one item when another item of the request failed", func() {
		req.Items = append(req.Items, []byte(`{"id":"Other","visual_studio":{"components":["abc"]}}`))
		resp.Results = append(resp.Results, sdk.Result{Item: "Other", Status: sdk.StatusFailed, Error: "stopped", Data: []byte(`{"reason":"cancelled"}`)})
		err := noteStudioChanges(wingetPluginName, req, resp, resp.Err())
		Expect(errors.Is(err, ErrInstallCancelled)).To(BeTrue())
		Expect(TakeRestartRequired("Studio")).To(BeTrue())
		Expect(TakeRestartRequired("Other")).To(BeFalse())
	})
	It("preserves the original message and authorization chain if launch was denied", func() {
		original := sdk.NewAuthorizationDeniedError("declined", 740, nil)
		err := noteStudioChanges(wingetPluginName, req, sdk.Response{}, original)
		Expect(err.Error()).To(Equal(original.Error()))
		Expect(errors.Is(err, original)).To(BeTrue())
		Expect(errors.Is(err, ErrAdministratorRights)).To(BeTrue())
		Expect(errors.Is(err, context.Canceled)).To(BeFalse())
	})
})
