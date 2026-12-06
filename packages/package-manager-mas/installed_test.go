package main_test

import (
	"bytes"
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	main "github.com/jameswlane/devex/packages/package-manager-mas"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

const absentStderr = "Error: No installed apps with ADAM ID 409183694\nWarning: No installed apps found\n"

var _ = Describe("Mac App Store installed-app queries", func() {
	var (
		plugin   *main.MasPlugin
		recorder *sdktest.Recorder
	)

	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), "mas")
		plugin = main.NewMasPlugin()
	})

	It("reports an installed app", func() {
		recorder.Script("mas", []string{"list", "497799835"}, sdktest.Response{Stdout: "497799835  Xcode  (27.2)\n"})
		resp, err := sdktest.RunProvider(context.Background(), plugin, buildReq(sdk.CommandIsInstalled, appItems("497799835")...))
		Expect(err).To(Succeed())
		Expect(resp.Results).To(Equal([]sdk.Result{{Item: "497799835", Status: sdk.StatusInstalled}}))
	})

	It("reports mas's not-installed answer as not_installed with exit 0", func() {
		recorder.Script("mas", []string{"list", "409183694"}, sdktest.Response{ExitCode: 1, Stderr: absentStderr})
		var stdout, stderr bytes.Buffer
		resp, code, err := sdktest.RunProviderWithIO(context.Background(), plugin, buildReq(sdk.CommandIsInstalled, appItems("409183694")...), &stdout, &stderr)
		Expect(err).NotTo(HaveOccurred())
		Expect(code).To(Equal(0))
		Expect(resp.Results).To(Equal([]sdk.Result{{Item: "409183694", Status: sdk.StatusNotInstalled}}))
		Expect(resp.MissingItems()).To(Equal([]string{"409183694"}))
	})

	It("reports only the missing apps from separate native queries", func() {
		recorder.Script("mas", []string{"list", "497799835"}, sdktest.Response{Stdout: "497799835  Xcode  (27.2)\n"})
		recorder.Script("mas", []string{"list", "409183694"}, sdktest.Response{ExitCode: 1, Stderr: absentStderr})
		resp, err := sdktest.RunProvider(context.Background(), plugin, buildReq(sdk.CommandIsInstalled, appItems("497799835", "409183694")...))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(Equal([]sdk.Result{
			{Item: "497799835", Status: sdk.StatusInstalled},
			{Item: "409183694", Status: sdk.StatusNotInstalled},
		}))
		Expect(resp.MissingItems()).To(Equal([]string{"409183694"}))
		Expect(recorder.Calls("mas")).To(Equal([]sdktest.Call{
			{Args: []string{"list", "497799835"}},
			{Args: []string{"list", "409183694"}},
		}))
	})

	It("installs only missing apps in ensure-installed", func() {
		recorder.Script("mas", []string{"list", "497799835"}, sdktest.Response{Stdout: "497799835  Xcode  (27.2)\n"})
		recorder.Script("mas", []string{"list", "409183694"}, sdktest.Response{ExitCode: 1, Stderr: absentStderr})
		resp, err := sdktest.RunProvider(context.Background(), plugin, buildReq(sdk.CommandEnsureInstalled, appItems("497799835", "409183694")...))
		Expect(err).NotTo(HaveOccurred())
		res1, ok := resp.ResultFor("497799835")
		Expect(ok).To(BeTrue())
		Expect(res1.Status).To(Equal(sdk.StatusAlreadyInstalled))
		res2, ok := resp.ResultFor("409183694")
		Expect(ok).To(BeTrue())
		Expect(res2.Status).To(Equal(sdk.StatusInstalled))
		Expect(recorder.Calls("mas")).To(ContainElement(sdktest.Call{
			Args:               []string{"install", "409183694"},
			ElevationRequested: true,
		}))
	})

	It("does not treat another app's absence message as this app's", func() {
		recorder.Script("mas", []string{"list", "497799835"}, sdktest.Response{ExitCode: 1, Stderr: absentStderr})
		var stdout, stderr bytes.Buffer
		resp, code, err := sdktest.RunProviderWithIO(context.Background(), plugin, buildReq(sdk.CommandIsInstalled, appItems("497799835")...), &stdout, &stderr)
		Expect(err).NotTo(HaveOccurred())
		Expect(code).To(Equal(1))
		Expect(resp.MissingItems()).To(BeEmpty())
		Expect(resp.Err()).To(MatchError(ContainSubstring("failed to check installation status of App Store app 497799835")))
	})

	It("does not mistake a mas failure for absence", func() {
		recorder.Script("mas", []string{"list", "497799835"}, sdktest.Response{ExitCode: 1, Stderr: "Error: Unexpected argument '497799835'\n"})
		var stdout, stderr bytes.Buffer
		resp, code, err := sdktest.RunProviderWithIO(context.Background(), plugin, buildReq(sdk.CommandIsInstalled, appItems("497799835")...), &stdout, &stderr)
		Expect(err).NotTo(HaveOccurred())
		Expect(code).To(Equal(1))
		Expect(resp.MissingItems()).To(BeEmpty())
		Expect(resp.Err()).To(MatchError(And(
			ContainSubstring("failed to check installation status of App Store app 497799835"),
			ContainSubstring("exit status 1"),
		)))
	})
})
