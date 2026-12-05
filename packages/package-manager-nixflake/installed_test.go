package main_test

import (
	"bytes"
	"context"

	main "github.com/jameswlane/devex/packages/package-manager-nixflake"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Installed package query contract", func() {
	var recorder *sdktest.Recorder
	var plugin *main.NixflakePlugin
	argv := []string{"profile", "list", "--json"}
	BeforeEach(func() { recorder = sdktest.NewRecorder(GinkgoT(), "nix"); plugin = main.NewNixflakePlugin() })

	It("queries exact native argv without sudo", func() {
		recorder.Script("nix", argv, sdktest.Response{Stdout: "{\"version\":3,\"elements\":{\"git\":{\"attrPath\":\"legacyPackages.x86_64-linux.git\"}}}"})
		resp, err := sdktest.RunProvider(context.Background(), plugin, buildReq(sdk.CommandIsInstalled, pkgItems("git")...))
		Expect(err).To(Succeed())
		Expect(resp.Results).To(Equal([]sdk.Result{{Item: "git", Status: sdk.StatusInstalled}}))
		Expect(recorder.Calls("nix")).To(Equal([]sdktest.Call{{Args: argv}}))
		Expect(recorder.Calls("sudo")).To(BeEmpty())
	})

	It("reports absence as not_installed with exit 0", func() {
		recorder.Script("nix", argv, sdktest.Response{Stdout: "{\"version\":3,\"elements\":{}}"})
		var stdout, stderr bytes.Buffer
		resp, code, err := sdktest.RunProviderWithIO(context.Background(), plugin, buildReq(sdk.CommandIsInstalled, pkgItems("git")...), &stdout, &stderr)
		Expect(err).NotTo(HaveOccurred())
		Expect(code).To(Equal(0))
		Expect(resp.Results).To(Equal([]sdk.Result{{Item: "git", Status: sdk.StatusNotInstalled}}))
		Expect(resp.MissingItems()).To(Equal([]string{"git"}))
	})

	It("reports only missing packages from a multi-package query", func() {
		recorder.Script("nix", argv, sdktest.Response{Stdout: "{\"version\":3,\"elements\":{\"git\":{\"attrPath\":\"legacyPackages.x86_64-linux.git\"}}}"})
		resp, err := sdktest.RunProvider(context.Background(), plugin, buildReq(sdk.CommandIsInstalled, pkgItems("git", "missing")...))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(Equal([]sdk.Result{
			{Item: "git", Status: sdk.StatusInstalled},
			{Item: "missing", Status: sdk.StatusNotInstalled},
		}))
		Expect(resp.MissingItems()).To(Equal([]string{"missing"}))
	})

	It("installs only missing items in ensure-installed", func() {
		recorder.Script("nix", argv, sdktest.Response{Stdout: "{\"version\":3,\"elements\":{\"git\":{\"attrPath\":\"legacyPackages.x86_64-linux.git\"}}}"})
		resp, err := sdktest.RunProvider(context.Background(), plugin, buildReq(sdk.CommandEnsureInstalled, pkgItems("git", "vim")...))
		Expect(err).NotTo(HaveOccurred())
		resGit, ok := resp.ResultFor("git")
		Expect(ok).To(BeTrue())
		Expect(resGit.Status).To(Equal(sdk.StatusAlreadyInstalled))
		resVim, ok := resp.ResultFor("vim")
		Expect(ok).To(BeTrue())
		Expect(resVim.Status).To(Equal(sdk.StatusInstalled))
		Expect(operationCalls(recorder, "nix")).To(Equal([]sdktest.Call{{Args: []string{"profile", "install", "nixpkgs#vim"}}}))
	})

	It("runs unattended queries without input or sudo", func() {
		GinkgoT().Setenv("CI", "true")
		sdktest.CloseStdin(GinkgoT())
		recorder.Script("nix", argv, sdktest.Response{Stdout: "{\"version\":3,\"elements\":{\"git\":{\"attrPath\":\"legacyPackages.x86_64-linux.git\"}}}"})
		_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandIsInstalled).Item(sdk.PackagesItem{ID: "git", Packages: []string{"git"}}).Unattended(true).Build())
		Expect(err).To(Succeed())
		Expect(recorder.Calls("sudo")).To(BeEmpty())
	})

	It("rejects corrupt native JSON as an operational failure", func() {
		recorder.Script("nix", argv, sdktest.Response{Stdout: "invalid"})
		resp, err := sdktest.RunProvider(context.Background(), plugin, buildReq(sdk.CommandIsInstalled, pkgItems("git")...))
		Expect(err).To(HaveOccurred())
		Expect(resp.MissingItems()).To(BeEmpty())
	})

	It("preserves query failures rather than reporting absence", func() {
		recorder.Script("nix", argv, sdktest.Response{ExitCode: 42})
		var stdout, stderr bytes.Buffer
		resp, code, err := sdktest.RunProviderWithIO(context.Background(), plugin, buildReq(sdk.CommandIsInstalled, pkgItems("git")...), &stdout, &stderr)
		Expect(err).NotTo(HaveOccurred())
		Expect(code).To(Equal(42))
		Expect(resp.MissingItems()).To(BeEmpty())
	})

	It("rejects invalid queries before execution", func() {
		for _, items := range [][]sdk.PackagesItem{nil, pkgItems("--help"), pkgItems(" ")} {
			_, err := sdktest.RunProvider(context.Background(), plugin, buildReq(sdk.CommandIsInstalled, items...))
			Expect(err).To(HaveOccurred())
		}
		Expect(recorder.Calls("nix")).To(BeEmpty())
	})

	It("honors cancellation", func() {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := plugin.ExecuteRequest(ctx, buildReq(sdk.CommandIsInstalled, pkgItems("git")...), nil)
		Expect(err).To(MatchError(context.Canceled))
		Expect(recorder.Calls("nix")).To(BeEmpty())
	})

	It("upgrades legacy indexed profiles with the legacy selector", func() {
		recorder.Script("nix", []string{"profile", "list", "--json"}, sdktest.Response{Stdout: `{"version":2,"elements":[]}`})
		_, err := sdktest.RunProvider(context.Background(), plugin, buildReq(sdk.CommandUpgrade))
		Expect(err).To(Succeed())
		Expect(operationCalls(recorder, "nix")).To(Equal([]sdktest.Call{{Args: []string{"profile", "upgrade", ".*"}}}))
	})

	It("upgrades pre-JSON Nix with the legacy selector", func() {
		recorder.Script("nix", []string{"profile", "list", "--json"}, sdktest.Response{ExitCode: 1, Stderr: "error: unrecognised flag '--json'"})
		_, err := sdktest.RunProvider(context.Background(), plugin, buildReq(sdk.CommandUpgrade))
		Expect(err).To(Succeed())
		Expect(operationCalls(recorder, "nix")).To(Equal([]sdktest.Call{{Args: []string{"profile", "upgrade", ".*"}}}))
	})

	It("does not upgrade when profile inspection fails", func() {
		recorder.Script("nix", []string{"profile", "list", "--json"}, sdktest.Response{ExitCode: 42})
		var stdout, stderr bytes.Buffer
		_, code, err := sdktest.RunProviderWithIO(context.Background(), plugin, buildReq(sdk.CommandUpgrade), &stdout, &stderr)
		Expect(err).NotTo(HaveOccurred())
		Expect(code).To(Equal(42))
		Expect(operationCalls(recorder, "nix")).To(BeEmpty())
	})

	It("rejects incomplete JSON metadata", func() {
		recorder.Script("nix", argv, sdktest.Response{Stdout: `{"version":2,"elements":null}`})
		resp, err := sdktest.RunProvider(context.Background(), plugin, buildReq(sdk.CommandIsInstalled, pkgItems("git")...))
		Expect(err).To(HaveOccurred())
		Expect(resp.MissingItems()).To(BeEmpty())
	})
})
