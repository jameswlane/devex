package main_test

import (
	"context"

	main "github.com/jameswlane/devex/packages/package-manager-flatpak"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Unattended Flatpak execution", func() {
	It("confirms mutations with exact argv and stdin closed", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "flatpak")
		sdktest.CloseStdin(GinkgoT())
		GinkgoT().Setenv("DEVEX_UNATTENDED", "1")
		plugin := main.NewFlatpakPlugin()

		_, err := sdktest.RunProvider(context.Background(), plugin, flatpakPkgReq(sdk.CommandInstall, "org.example.App"))
		Expect(err).To(Succeed())

		recorder.Script("flatpak", []string{"list", "--app", "--system", "--columns=application,version"}, sdktest.Response{Stdout: "org.example.App\n"})
		_, err = sdktest.RunProvider(context.Background(), plugin, flatpakPkgReq(sdk.CommandUninstall, "org.example.App"))
		Expect(err).To(Succeed())

		_, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("update").Scope("system").Build())
		Expect(err).To(Succeed())

		_, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("remote-add").Settings(map[string]any{
			"name": "example",
			"url":  "https://example.com/repo.flatpakrepo",
		}).Build())
		Expect(err).To(Succeed())

		recorder.Script("flatpak", []string{"remote-list", "--system", "--show-disabled", "--columns=name,url,options"}, sdktest.Response{Stdout: "example\n"})
		_, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("remote-remove").Settings(map[string]any{
			"name": "example",
		}).Build())
		Expect(err).To(Succeed())

		Expect(recorder.Calls("flatpak")).To(Equal([]sdktest.Call{
			{Args: []string{"remote-list", "--system", "--show-disabled", "--columns=name,url,options"}},
			{Args: []string{"remote-list", "--user", "--show-disabled", "--columns=name,url,options"}},
			{Args: []string{"list", "--app", "--system", "--columns=application,version"}},
			{Args: []string{"list", "--app", "--user", "--columns=application,version"}},
			{Args: []string{"install", "--noninteractive", "--system", "-y", "org.example.App"}, ElevationRequested: true},
			{Args: []string{"remote-list", "--system", "--show-disabled", "--columns=name,url,options"}},
			{Args: []string{"remote-list", "--user", "--show-disabled", "--columns=name,url,options"}},
			{Args: []string{"list", "--app", "--system", "--columns=application,version"}},
			{Args: []string{"uninstall", "--noninteractive", "--system", "-y", "org.example.App"}, ElevationRequested: true},
			{Args: []string{"update", "--noninteractive", "--system", "-y"}, ElevationRequested: true},
			{Args: []string{"remote-list", "--system", "--show-disabled", "--columns=name,url,options"}},
			{Args: []string{"remote-list", "--user", "--show-disabled", "--columns=name,url,options"}},
			{Args: []string{"remote-add", "--system", "example", "https://example.com/repo.flatpakrepo"}, ElevationRequested: true},
			{Args: []string{"remote-list", "--system", "--show-disabled", "--columns=name,url,options"}},
			{Args: []string{"remote-list", "--user", "--show-disabled", "--columns=name,url,options"}},
			{Args: []string{"remote-delete", "--system", "example"}, ElevationRequested: true},
		}))
	})

	It("keeps the regular output mode for interactive mutations", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "flatpak")
		GinkgoT().Setenv("DEVEX_UNATTENDED", "")
		GinkgoT().Setenv("CI", "")
		_, err := sdktest.RunProvider(context.Background(), main.NewFlatpakPlugin(), sdktest.NewRequest("update").Scope("user").Build())
		Expect(err).To(Succeed())
		Expect(recorder.Calls("flatpak")).To(Equal([]sdktest.Call{{Args: []string{"update", "--user", "-y"}}}))
	})
})
