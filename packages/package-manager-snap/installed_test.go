package main

import (
	"bytes"
	"context"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Installed package query contract", func() {
	var recorder *sdktest.Recorder
	var plugin *SnapPlugin
	argv := []string{"list"}
	BeforeEach(func() { recorder = sdktest.NewRecorder(GinkgoT(), "snap"); plugin = NewSnapPlugin() })

	It("queries exact native argv without sudo", func() {
		recorder.Script("snap", argv, sdktest.Response{Stdout: "Name Version Rev Tracking Publisher Notes\ngit 1 1 latest/stable test -\n"})
		resp, err := sdktest.RunProvider(context.Background(), plugin, snapReq(sdk.CommandIsInstalled, nil, "git"))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(Equal([]sdk.Result{{Item: "git", Version: "1", Status: sdk.StatusInstalled}}))
		Expect(recorder.Calls("snap")).To(Equal([]sdktest.Call{{Args: argv}}))
		Expect(recorder.Calls("sudo")).To(BeEmpty())
	})

	It("reports absence with not_installed status and exit 0", func() {
		recorder.Script("snap", argv, sdktest.Response{Stdout: "Name Version Rev Tracking Publisher Notes\n"})
		resp, err := sdktest.RunProvider(context.Background(), plugin, snapReq(sdk.CommandIsInstalled, nil, "git"))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.MissingItems()).To(Equal([]string{"git"}))
		Expect(resp.Results).To(Equal([]sdk.Result{{Item: "git", Status: sdk.StatusNotInstalled}}))
	})

	It("reports only missing packages from a multi-package query", func() {
		recorder.Script("snap", argv, sdktest.Response{Stdout: "Name Version Rev Tracking Publisher Notes\ngit 1 1 latest/stable test -\n"})
		resp, err := sdktest.RunProvider(context.Background(), plugin, snapReq(sdk.CommandIsInstalled, nil, "git", "missing"))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.MissingItems()).To(Equal([]string{"missing"}))
		resGit, ok := resp.ResultFor("git")
		Expect(ok).To(BeTrue())
		Expect(resGit.Status).To(Equal(sdk.StatusInstalled))
		resMissing, ok := resp.ResultFor("missing")
		Expect(ok).To(BeTrue())
		Expect(resMissing.Status).To(Equal(sdk.StatusNotInstalled))
	})

	It("runs unattended queries without input or sudo", func() {
		GinkgoT().Setenv("CI", "true")
		sdktest.CloseStdin(GinkgoT())
		recorder.Script("snap", argv, sdktest.Response{Stdout: "Name Version Rev Tracking Publisher Notes\ngit 1 1 latest/stable test -\n"})
		resp, err := sdktest.RunProvider(context.Background(), plugin, snapReq(sdk.CommandIsInstalled, nil, "git"))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.MissingItems()).To(BeEmpty())
		Expect(recorder.Calls("sudo")).To(BeEmpty())
	})

	It("preserves query failures rather than reporting absence", func() {
		recorder.Script("snap", argv, sdktest.Response{ExitCode: 42})
		var stdout, stderr bytes.Buffer
		_, exitCode, err := sdktest.RunProviderWithIO(context.Background(), plugin, snapReq(sdk.CommandIsInstalled, nil, "git"), &stdout, &stderr)
		Expect(err).NotTo(HaveOccurred())
		Expect(exitCode).To(Equal(42))
	})

	It("rejects invalid queries before execution", func() {
		for _, req := range []sdk.Request{
			sdktest.NewRequest(sdk.CommandIsInstalled).Build(),
			snapReq(sdk.CommandIsInstalled, nil, "--help"),
			snapReq(sdk.CommandIsInstalled, nil, " "),
		} {
			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).To(HaveOccurred())
		}
		Expect(recorder.Calls("snap")).To(BeEmpty())
	})

	It("honors cancellation", func() {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := sdktest.RunProvider(ctx, plugin, snapReq(sdk.CommandIsInstalled, nil, "git"))
		Expect(err).To(MatchError(ContainSubstring("context canceled")))
		Expect(recorder.Calls("snap")).To(BeEmpty())
	})
})
