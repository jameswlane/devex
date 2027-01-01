//go:build !windows

package main_test

import (
	"context"
	"errors"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	main "github.com/jameswlane/devex/packages/package-manager-scoop"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

var _ = Describe("Scoop Unix recorder contracts", func() {
	var (
		recorder *sdktest.Recorder
		plugin   *main.ScoopPlugin
	)

	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), "scoop")
		plugin = main.NewScoopPlugin()
	})

	It("records exact scoop argv for list, search, update, and is-installed", func() {
		recorder.Script("scoop", []string{"export"}, sdktest.Response{
			Stdout: exportJSON(nil, []map[string]any{{"Name": "jq", "Version": "1.7.1", "Source": "main", "Info": ""}}),
		})
		resp, err := sdktest.RunProvider(context.Background(), plugin, scoopReq(sdk.CommandIsInstalled, nil, scoopItems("jq", "missing")...))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.MissingItems()).To(Equal([]string{"missing"}))

		_, err = sdktest.RunProvider(context.Background(), plugin, scoopReq("update", nil))
		Expect(err).NotTo(HaveOccurred())

		_, err = sdktest.RunProvider(context.Background(), plugin, scoopReq("search", nil, scoopItems("node.js")...))
		Expect(err).NotTo(HaveOccurred())

		_, err = sdktest.RunProvider(context.Background(), plugin, scoopReq(sdk.CommandList, nil))
		Expect(err).NotTo(HaveOccurred())

		Expect(recorder.Calls("scoop")).To(Equal([]sdktest.Call{
			{Args: []string{"export"}},
			{Args: []string{"update"}},
			{Args: []string{"search", `node\.js`}},
			{Args: []string{"list"}},
		}))
	})

	It("wraps elevated Windows privilege errors with the Scoop reason on non-Windows hosts too", func() {
		sdk.DefaultPrivilegeAdapter = sdk.NewWindowsPrivilegeAdapter(func() (bool, error) { return true, nil })
		_, err := plugin.ExecuteRequest(context.Background(), scoopReq("list", nil), nil)
		var auth *sdk.AuthorizationError
		Expect(errors.As(err, &auth)).To(BeTrue())
		Expect(auth.Kind).To(Equal(sdk.AuthorizationRequired))
		Expect(err).To(MatchError(ContainSubstring("current user's profile")))
		Expect(recorder.Calls("scoop")).To(BeEmpty())
	})
})
