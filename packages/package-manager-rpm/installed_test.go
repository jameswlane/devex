package main_test

import (
	"bytes"
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	main "github.com/jameswlane/devex/packages/package-manager-rpm"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

var _ = Describe("RPM installed-package queries", func() {
	var (
		plugin   *main.RpmPlugin
		recorder *sdktest.Recorder
	)

	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), "rpm")
		plugin = main.NewRpmPlugin()
	})

	It("reports an installed package", func() {
		recorder.Script("rpm", []string{"--query", "git"}, sdktest.Response{Stdout: "git-2.51.0-1.fc44.x86_64\n"})
		resp, err := sdktest.RunProvider(context.Background(), plugin, rpmReq(sdk.CommandIsInstalled, "git"))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(Equal([]sdk.Result{{Item: "git", Status: sdk.StatusInstalled}}))
	})

	It("reports rpm's not-installed notice on stdout as not_installed with exit 0", func() {
		recorder.Script("rpm", []string{"--query", "git"}, sdktest.Response{ExitCode: 1, Stdout: "package git is not installed\n"})
		resp, err := sdktest.RunProvider(context.Background(), plugin, rpmReq(sdk.CommandIsInstalled, "git"))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.MissingItems()).To(Equal([]string{"git"}))
		Expect(resp.Results).To(Equal([]sdk.Result{{Item: "git", Status: sdk.StatusNotInstalled}}))
	})

	It("reports only the missing packages from separate native queries", func() {
		recorder.Script("rpm", []string{"--query", "git"}, sdktest.Response{Stdout: "git-2.51.0-1.fc44.x86_64\n"})
		recorder.Script("rpm", []string{"--query", "missing"}, sdktest.Response{ExitCode: 1, Stdout: "package missing is not installed\n"})
		resp, err := sdktest.RunProvider(context.Background(), plugin, rpmReq(sdk.CommandIsInstalled, "git", "missing"))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.MissingItems()).To(Equal([]string{"missing"}))
		Expect(recorder.Calls("rpm")).To(Equal([]sdktest.Call{
			{Args: []string{"--query", "git"}},
			{Args: []string{"--query", "missing"}},
		}))
	})

	It("does not mistake a database failure that also prints the notice for absence", func() {
		recorder.Script("rpm", []string{"--query", "git"}, sdktest.Response{ExitCode: 1, Stdout: "package git is not installed\n", Stderr: "error: cannot open Packages database in /var/lib/rpm\n"})
		_, err := sdktest.RunProvider(context.Background(), plugin, rpmReq(sdk.CommandIsInstalled, "git"))
		Expect(err).To(MatchError(ContainSubstring("failed to check installation status of git")))
	})

	It("does not mistake an RPM database failure for absence", func() {
		recorder.Script("rpm", []string{"--query", "git"}, sdktest.Response{ExitCode: 1, Stderr: "error: rpmdb open failed\n"})
		var stdout, stderr bytes.Buffer
		resp, exitCode, err := sdktest.RunProviderWithIO(context.Background(), plugin, rpmReq(sdk.CommandIsInstalled, "git"), &stdout, &stderr)
		Expect(err).NotTo(HaveOccurred())
		Expect(exitCode).To(Equal(1))
		Expect(resp.Err()).To(MatchError(And(
			ContainSubstring("failed to check installation status of git"),
			ContainSubstring("exit status 1"),
		)))
	})
})
