package main_test

import (
	"context"

	main "github.com/jameswlane/devex/packages/package-manager-apt"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Unattended APT execution", func() {
	It("retains -y for every package mutation and disables debconf with stdin closed", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "apt", "apt-get", "apt-cache", "dpkg-query")
		sdktest.CloseStdin(GinkgoT())
		GinkgoT().Setenv("DEVEX_UNATTENDED", "1")
		recorder.Script("apt", []string{"--version"}, sdktest.Response{Stdout: "apt 2.8.0 (amd64)\n"})
		recorder.Script("apt-cache", []string{"policy", "git"}, sdktest.Response{Stdout: "Candidate: 1.0\n"})
		recorder.Script("dpkg-query", []string{"-W", "-f=${Status}\t${Version}\n", "git"}, sdktest.Response{Stdout: "install ok installed\t1:2.43.0-1"})
		plugin := main.NewAPTPlugin()
		plugin.SetListsDir(GinkgoT().TempDir())

		gitItem := sdk.PackagesItem{ID: "git", Packages: []string{"git"}}
		resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).Item(gitItem).Unattended(true).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(1))
		Expect(resp.Results[0].Version).To(Equal("1:2.43.0-1"))
		Expect(resp.Results[0].Changes).To(Equal([]sdk.Change{{Kind: "package", Action: "installed", Name: "git", Version: "1:2.43.0-1"}}))
		_, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandUninstall).Item(gitItem).Unattended(true).Build())
		Expect(err).NotTo(HaveOccurred())
		_, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("update").Unattended(true).Build())
		Expect(err).NotTo(HaveOccurred())
		_, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandUpgrade).Unattended(true).Build())
		Expect(err).NotTo(HaveOccurred())

		Expect(recorder.Calls("apt-get")).To(Equal([]sdktest.Call{
			{Args: []string{"update"}, ElevationRequested: true},
			{Args: []string{"install", "-y", "git"}, ElevationRequested: true},
			{Args: []string{"remove", "-y", "git"}, ElevationRequested: true},
			{Args: []string{"update"}, ElevationRequested: true},
			{Args: []string{"update"}, ElevationRequested: true},
			{Args: []string{"upgrade", "-y"}, ElevationRequested: true},
		}))
		Expect(recorder.Environment("apt-get", "DEBIAN_FRONTEND")).To(Equal([]string{"noninteractive", "noninteractive", "noninteractive", "noninteractive", "noninteractive", "noninteractive"}))
	})
})

var _ = Describe("Elevated APT environment", func() {
	It("passes DEBIAN_FRONTEND to sudo before --, so sudo doesn't run it as the command", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "apt", "apt-get")
		sdktest.CloseStdin(GinkgoT())
		GinkgoT().Setenv("DEVEX_UNATTENDED", "1")
		plugin := main.NewAPTPlugin()
		plugin.SetListsDir(GinkgoT().TempDir())

		_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("update").Unattended(true).Build())
		Expect(err).NotTo(HaveOccurred())

		Expect(recorder.Calls("sudo")).To(ContainElement(sdktest.Call{Args: []string{"-n", "DEBIAN_FRONTEND=noninteractive", "--", "apt-get", "update"}}))
		Expect(recorder.Environment("apt-get", "DEBIAN_FRONTEND")).To(Equal([]string{"noninteractive"}))
	})
})
