//go:build !windows

package main_test

import (
	"bytes"
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	main "github.com/jameswlane/devex/packages/package-manager-winget"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

var _ = Describe("winget installed-package queries", func() {
	var (
		plugin   *main.WingetPlugin
		recorder *sdktest.Recorder
		query    = func(id string) []string { return argv([]string{"list", "--id", id, "--exact"}, agree) }
	)

	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), "winget")
		DeferCleanup(main.UseFakeExitCodes(fakeHResults))
		plugin = main.NewWingetPlugin()
	})

	It("reports an installed package", func() {
		recorder.Script("winget", query("Git.Git"), sdktest.Response{Stdout: "Name Id      Version\nGit  Git.Git 2.47.0\n"})
		resp, err := sdktest.RunProvider(context.Background(), plugin, buildReq(sdk.CommandIsInstalled, "", pkgItems("Git.Git")...))
		Expect(err).To(Succeed())
		Expect(resp.Results).To(Equal([]sdk.Result{{Item: "Git.Git", Status: sdk.StatusInstalled}}))
	})

	It("queries machine-scope packages at system scope and reports not_installed with exit 0", func() {
		machineQuery := argv([]string{"list", "--id", "Docker.DockerDesktop", "--exact", "--scope", "machine"}, agree)
		recorder.Script("winget", machineQuery, sdktest.Response{ExitCode: exitNotFound})
		var stdout, stderr bytes.Buffer
		resp, code, err := sdktest.RunProviderWithIO(context.Background(), plugin, buildReq(sdk.CommandIsInstalled, "machine", pkgItems("Docker.DockerDesktop")...), &stdout, &stderr)
		Expect(err).NotTo(HaveOccurred())
		Expect(code).To(Equal(0))
		Expect(resp.Results).To(Equal([]sdk.Result{{Item: "Docker.DockerDesktop", Status: sdk.StatusNotInstalled}}))
		Expect(resp.MissingItems()).To(Equal([]string{"Docker.DockerDesktop"}))
		Expect(recorder.Calls("winget")).To(Equal([]sdktest.Call{{Args: machineQuery, ElevationRequested: true}}))
	})

	It("reports winget's no-installed-package answer as not_installed with exit 0", func() {
		recorder.Script("winget", query("sharkdp.bat"), sdktest.Response{ExitCode: exitNotFound, Stdout: "No installed package found matching input criteria.\n"})
		var stdout, stderr bytes.Buffer
		resp, code, err := sdktest.RunProviderWithIO(context.Background(), plugin, buildReq(sdk.CommandIsInstalled, "", pkgItems("sharkdp.bat")...), &stdout, &stderr)
		Expect(err).NotTo(HaveOccurred())
		Expect(code).To(Equal(0))
		Expect(resp.Results).To(Equal([]sdk.Result{{Item: "sharkdp.bat", Status: sdk.StatusNotInstalled}}))
		Expect(resp.MissingItems()).To(Equal([]string{"sharkdp.bat"}))
	})

	It("reports only the missing packages from separate native queries", func() {
		recorder.Script("winget", query("sharkdp.bat"), sdktest.Response{ExitCode: exitNotFound})
		resp, err := sdktest.RunProvider(context.Background(), plugin, buildReq(sdk.CommandIsInstalled, "", pkgItems("Git.Git", "sharkdp.bat")...))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(Equal([]sdk.Result{
			{Item: "Git.Git", Status: sdk.StatusInstalled},
			{Item: "sharkdp.bat", Status: sdk.StatusNotInstalled},
		}))
		Expect(resp.MissingItems()).To(Equal([]string{"sharkdp.bat"}))
		Expect(recorder.Calls("winget")).To(Equal([]sdktest.Call{{Args: query("Git.Git")}, {Args: query("sharkdp.bat")}}))
	})

	It("installs only missing items in ensure-installed", func() {
		recorder.Script("winget", query("sharkdp.bat"), sdktest.Response{ExitCode: exitNotFound})
		resp, err := sdktest.RunProvider(context.Background(), plugin, buildReq(sdk.CommandEnsureInstalled, "", pkgItems("Git.Git", "sharkdp.bat")...))
		Expect(err).NotTo(HaveOccurred())
		resGit, ok := resp.ResultFor("Git.Git")
		Expect(ok).To(BeTrue())
		Expect(resGit.Status).To(Equal(sdk.StatusAlreadyInstalled))
		resBat, ok := resp.ResultFor("sharkdp.bat")
		Expect(ok).To(BeTrue())
		Expect(resBat.Status).To(Equal(sdk.StatusInstalled))
	})

	It("does not mistake a winget failure for absence", func() {
		recorder.Script("winget", query("Git.Git"), sdktest.Response{ExitCode: 42, Stderr: "Failed when opening source(s)\n"})
		var stdout, stderr bytes.Buffer
		resp, code, err := sdktest.RunProviderWithIO(context.Background(), plugin, buildReq(sdk.CommandIsInstalled, "", pkgItems("Git.Git")...), &stdout, &stderr)
		Expect(err).NotTo(HaveOccurred())
		Expect(code).To(Equal(42))
		Expect(resp.MissingItems()).To(BeEmpty())
		Expect(resp.Err()).To(MatchError(And(
			ContainSubstring("failed to check installation status of winget package Git.Git"),
			ContainSubstring("exit status 42"),
		)))
	})

	It("does not read a low exit status as an HRESULT without the fake mapping", func() {
		DeferCleanup(main.UseFakeExitCodes(nil))
		recorder.Script("winget", query("Git.Git"), sdktest.Response{ExitCode: exitNotFound})
		var stdout, stderr bytes.Buffer
		resp, code, err := sdktest.RunProviderWithIO(context.Background(), plugin, buildReq(sdk.CommandIsInstalled, "", pkgItems("Git.Git")...), &stdout, &stderr)
		Expect(err).NotTo(HaveOccurred())
		Expect(code).To(Equal(exitNotFound))
		Expect(resp.MissingItems()).To(BeEmpty(), "exit 20 is not NO_APPLICATIONS_FOUND")
	})
})
