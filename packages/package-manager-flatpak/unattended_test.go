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

		recorder.Script("flatpak", []string{"list", "--app"}, sdktest.Response{Stdout: "org.example.App\n"})
		_, err = sdktest.RunProvider(context.Background(), plugin, flatpakPkgReq(sdk.CommandUninstall, "org.example.App"))
		Expect(err).To(Succeed())

		_, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("update").Build())
		Expect(err).To(Succeed())

		_, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("remote-add").Settings(map[string]any{
			"name": "example",
			"url":  "https://example.com/repo.flatpakrepo",
		}).Build())
		Expect(err).To(Succeed())

		recorder.Script("flatpak", []string{"remote-list"}, sdktest.Response{Stdout: "example\n"})
		_, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("remote-remove").Settings(map[string]any{
			"name": "example",
		}).Build())
		Expect(err).To(Succeed())

		Expect(recorder.Calls("flatpak")).To(Equal([]sdktest.Call{
			{Args: []string{"list", "--app"}},
			{Args: []string{"remote-list", "--system", "--columns=name"}},
			{Args: []string{"remote-list", "--user", "--columns=name"}},
			{Args: []string{"install", "--noninteractive", "--system", "-y", "org.example.App"}, ElevationRequested: true},
			{Args: []string{"list", "--app"}},
			{Args: []string{"uninstall", "--noninteractive", "-y", "org.example.App"}},
			{Args: []string{"update", "--noninteractive", "-y"}},
			{Args: []string{"remote-add", "--if-not-exists", "example", "https://example.com/repo.flatpakrepo"}},
			{Args: []string{"remote-list"}},
			{Args: []string{"remote-delete", "example"}},
		}))
	})

	It("keeps the regular output mode for interactive mutations", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "flatpak")
		GinkgoT().Setenv("DEVEX_UNATTENDED", "")
		GinkgoT().Setenv("CI", "")
		_, err := sdktest.RunProvider(context.Background(), main.NewFlatpakPlugin(), sdktest.NewRequest("update").Build())
		Expect(err).To(Succeed())
		Expect(recorder.Calls("flatpak")).To(Equal([]sdktest.Call{{Args: []string{"update", "-y"}}}))
	})
})
