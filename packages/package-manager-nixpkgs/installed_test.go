package main_test

import (
	"bytes"
	"context"

	main "github.com/jameswlane/devex/packages/package-manager-nixpkgs"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Installed package query contract", func() {
	var recorder *sdktest.Recorder
	var plugin *main.NixpkgsPlugin
	argv := []string{"--query", "--installed", "--json"}
	BeforeEach(func() { recorder = sdktest.NewRecorder(GinkgoT(), "nix-env"); plugin = main.NewNixpkgsPlugin() })

	It("queries exact native argv without sudo", func() {
		recorder.Script("nix-env", argv, sdktest.Response{Stdout: `{"git":{"name":"git-2.4"}}`})
		resp, err := sdktest.RunProvider(context.Background(), plugin, buildReq(sdk.CommandIsInstalled, pkgItems("git")...))
		Expect(err).To(Succeed())
		Expect(resp.Results).To(Equal([]sdk.Result{{Item: "git", Status: sdk.StatusInstalled}}))
		Expect(recorder.Calls("nix-env")).To(Equal([]sdktest.Call{{Args: argv}}))
		Expect(recorder.Calls("sudo")).To(BeEmpty())
	})

	It("reports absence as not_installed with exit 0", func() {
		recorder.Script("nix-env", argv, sdktest.Response{Stdout: "{}"})
		var stdout, stderr bytes.Buffer
		resp, code, err := sdktest.RunProviderWithIO(context.Background(), plugin, buildReq(sdk.CommandIsInstalled, pkgItems("git")...), &stdout, &stderr)
		Expect(err).NotTo(HaveOccurred())
		Expect(code).To(Equal(0))
		Expect(resp.Results).To(Equal([]sdk.Result{{Item: "git", Status: sdk.StatusNotInstalled}}))
		Expect(resp.MissingItems()).To(Equal([]string{"git"}))
	})

	It("reports only missing packages from a multi-package query", func() {
		recorder.Script("nix-env", argv, sdktest.Response{Stdout: `{"git":{"name":"git-2.4"}}`})
		resp, err := sdktest.RunProvider(context.Background(), plugin, buildReq(sdk.CommandIsInstalled, pkgItems("git", "missing")...))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(Equal([]sdk.Result{
			{Item: "git", Status: sdk.StatusInstalled},
			{Item: "missing", Status: sdk.StatusNotInstalled},
		}))
		Expect(resp.MissingItems()).To(Equal([]string{"missing"}))
	})

	It("installs only missing items in ensure-installed", func() {
		recorder.Script("nix-env", argv, sdktest.Response{Stdout: `{"git":{"name":"git-2.4"}}`})
		resp, err := sdktest.RunProvider(context.Background(), plugin, buildReq(sdk.CommandEnsureInstalled, pkgItems("git", "vim")...))
		Expect(err).NotTo(HaveOccurred())
		resGit, ok := resp.ResultFor("git")
		Expect(ok).To(BeTrue())
		Expect(resGit.Status).To(Equal(sdk.StatusAlreadyInstalled))
		resVim, ok := resp.ResultFor("vim")
		Expect(ok).To(BeTrue())
		Expect(resVim.Status).To(Equal(sdk.StatusInstalled))
		Expect(recorder.Calls("nix-env")).To(ContainElement(sdktest.Call{Args: []string{"--install", "vim"}}))
	})

	It("runs unattended queries without input or sudo", func() {
		GinkgoT().Setenv("CI", "true")
		sdktest.CloseStdin(GinkgoT())
		recorder.Script("nix-env", argv, sdktest.Response{Stdout: `{"git":{"name":"git-2.4"}}`})
		_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandIsInstalled).Item(sdk.PackagesItem{ID: "git", Packages: []string{"git"}}).Unattended(true).Build())
		Expect(err).To(Succeed())
		Expect(recorder.Calls("sudo")).To(BeEmpty())
	})

	It("rejects corrupt native JSON as an operational failure", func() {
		recorder.Script("nix-env", argv, sdktest.Response{Stdout: "invalid"})
		resp, err := sdktest.RunProvider(context.Background(), plugin, buildReq(sdk.CommandIsInstalled, pkgItems("git")...))
		Expect(err).To(HaveOccurred())
		Expect(resp.MissingItems()).To(BeEmpty())
	})

	It("preserves query failures rather than reporting absence", func() {
		recorder.Script("nix-env", argv, sdktest.Response{ExitCode: 42})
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
		Expect(recorder.Calls("nix-env")).To(BeEmpty())
	})

	It("honors cancellation", func() {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := plugin.ExecuteRequest(ctx, buildReq(sdk.CommandIsInstalled, pkgItems("git")...), nil)
		Expect(err).To(MatchError(context.Canceled))
		Expect(recorder.Calls("nix-env")).To(BeEmpty())
	})

	It("rejects incomplete JSON metadata", func() {
		recorder.Script("nix-env", argv, sdktest.Response{Stdout: `{"entry":{}}`})
		resp, err := sdktest.RunProvider(context.Background(), plugin, buildReq(sdk.CommandIsInstalled, pkgItems("git")...))
		Expect(err).To(HaveOccurred())
		Expect(resp.MissingItems()).To(BeEmpty())
	})
})
