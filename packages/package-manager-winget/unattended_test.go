//go:build !windows

package main_test

import (
	"context"
	"errors"

	main "github.com/jameswlane/devex/packages/package-manager-winget"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Unattended winget execution", func() {
	It("requires an explicit scope for unattended changes so winget cannot raise a UAC prompt", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "winget")
		sdktest.CloseStdin(GinkgoT())
		GinkgoT().Setenv("DEVEX_UNATTENDED", "1")
		plugin := main.NewWingetPlugin()

		for _, command := range []string{sdk.CommandInstall, sdk.CommandUpgrade, sdk.CommandUninstall} {
			req := buildReq(command, "", pkgItems("Git.Git")...)
			req.Options.Unattended = true
			_, err := plugin.ExecuteRequest(context.Background(), req, nil)
			var auth *sdk.AuthorizationError
			Expect(errors.As(err, &auth)).To(BeTrue(), "%s: expected authorization error, got %v", command, err)
			Expect(auth.Kind).To(Equal(sdk.AuthorizationRequired), command)
			Expect(err).To(MatchError(ContainSubstring("explicit --scope")), command)
		}
		Expect(recorder.Calls("winget")).To(BeEmpty())
	})

	It("honors unattended context for default-scope changes without relying on stdin", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "winget")
		plugin := main.NewWingetPlugin()

		_, err := plugin.ExecuteRequest(sdk.WithUnattended(context.Background()), buildReq(sdk.CommandInstall, "", pkgItems("Git.Git")...), nil)
		var auth *sdk.AuthorizationError
		Expect(errors.As(err, &auth)).To(BeTrue(), "expected authorization error, got %v", err)
		Expect(auth.Kind).To(Equal(sdk.AuthorizationRequired))
		Expect(recorder.Calls("winget")).To(BeEmpty())
	})

	It("completes explicitly scoped changes and read-only operations unattended", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "winget")
		sdktest.CloseStdin(GinkgoT())
		GinkgoT().Setenv("DEVEX_UNATTENDED", "1")
		plugin := main.NewWingetPlugin()

		for _, req := range []sdk.Request{
			sdktest.NewRequest(sdk.CommandInstall).Scope("user").Item(sdk.PackagesItem{ID: "Git.Git", Packages: []string{"Git.Git"}}).Unattended(true).Build(),
			sdktest.NewRequest(sdk.CommandUpgrade).Scope("user").Item(sdk.PackagesItem{ID: "Git.Git", Packages: []string{"Git.Git"}}).Unattended(true).Build(),
			sdktest.NewRequest(sdk.CommandUninstall).Scope("user").Item(sdk.PackagesItem{ID: "Git.Git", Packages: []string{"Git.Git"}}).Unattended(true).Build(),
			sdktest.NewRequest(sdk.CommandInstall).Scope("machine").Item(sdk.PackagesItem{ID: "Docker.DockerDesktop", Packages: []string{"Docker.DockerDesktop"}}).Unattended(true).Build(),
			sdktest.NewRequest(sdk.CommandIsInstalled).Item(sdk.PackagesItem{ID: "Git.Git", Packages: []string{"Git.Git"}}).Unattended(true).Build(),
			sdktest.NewRequest("update").Unattended(true).Build(),
		} {
			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).To(Succeed())
		}
		Expect(recorder.Calls("winget")).To(HaveLen(6))
	})
})
