package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("RPM files as package requests", func() {
	request := func(command, file string) (sdk.Response, error) {
		req := sdktest.NewRequest(command).Item(sdk.PackagesItem{ID: file}).Build()
		return sdktest.RunProvider(context.Background(), NewYumPlugin(), req)
	}

	It("follows one from install to uninstall by the package it names", func() {
		const file, name = "https://example.com/tree-1.8.0-10.el9.noarch.rpm", "tree-1.8.0-10.el9.noarch"
		recorder := sdktest.NewRecorder(GinkgoT(), "yum", "rpm", "rpmkeys")
		recorder.Fallback("rpmkeys", sdktest.Response{Stdout: "tree.rpm: digests signatures OK"})
		sdktest.Artifacts{file: "\xed\xab\xee\xdbfixture"}.Serve(GinkgoT())
		status := func(command string) sdk.ResultStatus {
			resp, err := request(command, file)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(1))
			return resp.Results[0].Status
		}
		recorder.Script("rpm", []string{"-q", "--", name}, sdktest.Response{ExitCode: 1})
		Expect(status(sdk.CommandIsInstalled)).To(Equal(sdk.StatusNotInstalled))
		Expect(status(sdk.CommandEnsureInstalled)).To(Equal(sdk.StatusInstalled))
		recorder.Script("rpm", []string{"-q", "--", name}, sdktest.Response{})
		Expect(status(sdk.CommandIsInstalled)).To(Equal(sdk.StatusInstalled))
		Expect(status(sdk.CommandEnsureInstalled)).To(Equal(sdk.StatusAlreadyInstalled))
		Expect(status(sdk.CommandUninstall)).To(Equal(sdk.StatusRemoved))
		Expect(recorder.Calls("rpmkeys")).To(HaveLen(1))
		staged := recorder.Calls("rpmkeys")[0].Args[1]
		Expect(staged).NotTo(Equal(file))
		Expect(staged).NotTo(BeAnExistingFile())
		Expect(recorder.Calls("yum")).To(HaveExactElements(
			HaveField("Args", []string{"install", "--assumeyes", staged}),
			HaveField("Args", []string{"remove", "--assumeyes", name}),
		))
	})

	// YUM removes nothing for a file and still exits 0.
	DescribeTable("refuses to uninstall a file that does not name its package", func(file string) {
		recorder := sdktest.NewRecorder(GinkgoT(), "yum", "rpm")
		_, err := request(sdk.CommandUninstall, file)
		Expect(err).To(MatchError(ContainSubstring("use the name of the package in this file")))
		Expect(append(recorder.Calls("yum"), recorder.Calls("rpm")...)).To(BeEmpty())
	}, Entry("URL", "https://example.com/tool.rpm"), Entry("path", "/srv/tool.rpm"))

	It("does not download a file to check it", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "rpm")
		Expect(rpmIsInstalled(context.Background(), "https://example.com/tool.rpm")).To(BeFalse())
		Expect(recorder.Calls("rpm")).To(BeEmpty())
	})
})

var _ = DescribeTable("Rejecting direct RPMs before elevation", func(command string) {
	recorder := sdktest.NewRecorder(GinkgoT(), "yum", "rpm", "rpmkeys")
	path := filepath.Join(GinkgoT().TempDir(), "unsigned.rpm")
	Expect(os.WriteFile(path, []byte("\xed\xab\xee\xdbfixture"), 0o600)).To(Succeed())
	recorder.Fallback("rpmkeys", sdktest.Response{Stdout: "unsigned.rpm: digests OK"})
	req := sdktest.NewRequest(command).Item(sdk.PackagesItem{ID: "tool", Packages: []string{"git", path}}).Build()
	_, err := sdktest.RunProvider(context.Background(), NewYumPlugin(), req)
	Expect(err).To(MatchError(ContainSubstring("trusted RPM signature")))
	Expect(recorder.Calls("sudo")).To(BeEmpty())
	Expect(recorder.Calls("yum")).To(BeEmpty())
}, Entry("install", sdk.CommandInstall), Entry("upgrade", sdk.CommandUpgrade))

var _ = Describe("Direct RPM metadata", func() {
	It("checks the catalog URL instead of installing the package name", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "yum", "rpm", "rpmkeys")
		const source = "https://vendor.test/tool.rpm"
		sdktest.Artifacts{source: "changed"}.Serve(GinkgoT())
		req := sdktest.NewRequest(sdk.CommandInstall).Item(map[string]any{"id": "tool", "packages": []string{"tool"}, "url": source, "verification": sdk.ArtifactVerification{SHA256: strings.Repeat("0", 64)}}).Build()
		_, err := sdktest.RunProvider(context.Background(), NewYumPlugin(), req)
		Expect(err).To(MatchError(ContainSubstring("checksum mismatch")))
		Expect(recorder.Calls("sudo")).To(BeEmpty())
		Expect(recorder.Calls("rpmkeys")).To(BeEmpty())
	})
})
