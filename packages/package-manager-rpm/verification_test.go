package main_test

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/url"
	"os"
	"path/filepath"

	main "github.com/jameswlane/devex/packages/package-manager-rpm"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/rpmtest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Direct RPM verification", func() {
	const source = "https://vendor.test/tool.rpm"
	const body = "\xed\xab\xee\xdbtest rpm"
	var recorder *sdktest.Recorder
	var files sdktest.Artifacts
	var verification sdk.ArtifactVerification
	var cache string
	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), "rpm", "rpmkeys")
		recorder.Fallback("rpmkeys", sdktest.Response{Stdout: "./package.rpm:\n    Header V4 RSA/SHA256 Signature, key ID e6420c42: OK\n"})
		cache = GinkgoT().TempDir()
		DeferCleanup(sdk.SetArtifactDirsForTesting(cache, GinkgoT().TempDir()))
		files = sdktest.Artifacts{source: body}
		files.Serve(GinkgoT())
		verification, files[source+".sig"] = sdktest.SignArtifact(GinkgoT(), body, source+".sig")
	})
	request := func(command string, dry bool) sdk.Request {
		return sdktest.NewRequest(command).DryRun(dry).Item(map[string]any{"id": "tool", "url": source, "verification": verification}).Build()
	}
	DescribeTable("installs only the checked private copy", func(command, flag string) {
		checkedPath := rpmtest.TrackCheckedPath()
		verification.SHA256 = fmt.Sprintf("%x", sha256.Sum256([]byte(body)))
		resp, err := sdktest.RunProvider(context.Background(), main.NewRpmPlugin(), request(command, false))
		Expect(err).NotTo(HaveOccurred())
		Expect(sdk.InstalledChecksum(resp.Results[0])).To(Equal("sha256:" + verification.SHA256))
		Expect(recorder.Calls("rpmkeys")).To(HaveLen(1))
		check := recorder.Calls("rpmkeys")[0]
		Expect(check.ElevationRequested).To(BeFalse())
		file := checkedPath()
		Expect(file).NotTo(Equal(source))
		Expect(recorder.Calls("rpm")).To(ContainElement(sdktest.Call{Args: []string{flag, "--nomanifest", file}, ElevationRequested: true}))
		Expect(file).NotTo(BeAnExistingFile())
	}, Entry("install", sdk.CommandInstall, "--install"), Entry("upgrade", sdk.CommandUpgrade, "--upgrade"))
	DescribeTable("rejects the download before elevation", func(prepare func(), reason string) {
		prepare()
		_, err := sdktest.RunProvider(context.Background(), main.NewRpmPlugin(), request(sdk.CommandEnsureInstalled, false))
		Expect(err).To(MatchError(ContainSubstring(reason)))
		Expect(recorder.Calls("rpm")).To(BeEmpty())
		Expect(recorder.Calls("sudo")).To(BeEmpty())
		Expect(filepath.Glob(filepath.Join(os.TempDir(), "devex-rpm-*"))).To(BeEmpty())
		Expect(os.ReadDir(cache)).To(BeEmpty())
	}, Entry("tampering", func() { files[source] += "changed" }, "signature verification failed"),
		Entry("missing detached signature", func() { delete(files, source+".sig") }, "signature unavailable"),
		Entry("missing required metadata", func() { verification = sdk.ArtifactVerification{Policy: "required"} }, "required verification metadata"),
		Entry("unsigned package with good digests", func() {
			verification.SHA256 = fmt.Sprintf("%x", sha256.Sum256([]byte(body)))
			recorder.Fallback("rpmkeys", sdktest.Response{Stdout: "./package.rpm:\n    Header SHA256 digest: OK\n"})
		}, "trusted RPM signature"),
		Entry("damaged package", func() {
			recorder.Fallback("rpmkeys", sdktest.Response{ExitCode: 1, Stdout: "./package.rpm:\n    Header V4 RSA/SHA256 Signature, key ID e6420c42: BAD"})
		}, "RPM signature"))
	It("checks RPM trust again on an offline cache hit", func() {
		verification = sdk.ArtifactVerification{SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(body)))}
		req := request(sdk.CommandInstall, false)
		_, err := sdktest.RunProvider(context.Background(), main.NewRpmPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		clear(files)
		req.Options.Offline = true
		recorder.Fallback("rpmkeys", sdktest.Response{ExitCode: 1, Stdout: "./package.rpm:\n    Header V4 RSA/SHA256 Signature, key ID e6420c42: NOKEY"})
		_, err = sdktest.RunProvider(context.Background(), main.NewRpmPlugin(), req)
		Expect(err).To(MatchError(ContainSubstring("NOKEY")))
		Expect(recorder.Calls("rpmkeys")).To(HaveLen(2))
		Expect(recorder.Calls("rpm")).To(HaveLen(1))
	})

	It("checks the source basename in a checksum list before installing the fixed private name", func() {
		checkedPath := rpmtest.TrackCheckedPath()
		path := filepath.Join(GinkgoT().TempDir(), "tool.rpm")
		Expect(os.WriteFile(path, []byte(body), 0o600)).To(Succeed())
		files[source+".sums"] = fmt.Sprintf("%x  tool.rpm\n", sha256.Sum256([]byte(body)))
		req := sdktest.NewRequest(sdk.CommandInstall).Item(map[string]any{"id": "tool", "packages": []string{path}, "verification": sdk.ArtifactVerification{ChecksumURL: source + ".sums"}}).Build()
		_, err := sdktest.RunProvider(context.Background(), main.NewRpmPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("rpm")).To(HaveExactElements(HaveField("Args", []string{"--install", "--nomanifest", checkedPath()})))
		Expect(path).To(BeAnExistingFile())
	})
	It("applies option checks to local files and keeps the original on failure", func() {
		path := filepath.Join(GinkgoT().TempDir(), "local.rpm")
		Expect(os.WriteFile(path, []byte(body), 0o600)).To(Succeed())
		req := sdktest.NewRequest(sdk.CommandUpgrade).Item(sdk.PackagesItem{ID: "tool", Packages: []string{path}, Options: map[string]any{"sha256": fmt.Sprintf("%064d", 0)}}).Build()
		_, err := sdktest.RunProvider(context.Background(), main.NewRpmPlugin(), req)
		Expect(err).To(MatchError(ContainSubstring("checksum mismatch")))
		Expect(path).To(BeAnExistingFile())
		Expect(recorder.Calls("rpmkeys")).To(BeEmpty())
		Expect(recorder.Calls("sudo")).To(BeEmpty())
	})

	It("does not give a manifest to rpmkeys", func() {
		verification = sdk.ArtifactVerification{}
		files[source] = "https://vendor.test/other.rpm"
		_, err := sdktest.RunProvider(context.Background(), main.NewRpmPlugin(), request(sdk.CommandInstall, false))
		Expect(err).To(MatchError(ContainSubstring("invalid RPM file header")))
		Expect(recorder.Calls("rpmkeys")).To(BeEmpty())
		Expect(recorder.Calls("sudo")).To(BeEmpty())
	})

	It("describes both checks without fetching anything", func() {
		req := request(sdk.CommandInstall, true)
		clear(files)
		resp, err := sdktest.RunProvider(context.Background(), main.NewRpmPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Changes[0].Detail).To(HaveKeyWithValue("verification", And(ContainSubstring("RPM signature"), ContainSubstring("OpenPGP"))))
		desc, err := sdktest.DescribeProvider(context.Background(), main.NewRpmPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.Downloads).To(HaveExactElements(HaveField("Verification", verification)))
		Expect(recorder.Calls("rpmkeys")).To(BeEmpty())
	})
})

var _ = DescribeTable("Redacting offline errors", func(digest string) {
	sdktest.NewRecorder(GinkgoT(), "rpm")
	DeferCleanup(sdk.SetArtifactDirsForTesting(GinkgoT().TempDir(), GinkgoT().TempDir()))
	source := (&url.URL{Scheme: "https", User: url.UserPassword("user", "password"), Host: "vendor.test", Path: "/tool.rpm", RawQuery: "token=private"}).String()
	req := sdktest.NewRequest(sdk.CommandInstall).Item(map[string]any{"id": source, "verification": sdk.ArtifactVerification{SHA256: digest}}).Build()
	req.Options.Offline = true
	resp, err := sdktest.RunProvider(context.Background(), main.NewRpmPlugin(), req)
	Expect(err).To(MatchError(ContainSubstring("offline")))
	Expect(resp.Results[0].Error).To(ContainSubstring("https://vendor.test/tool.rpm"))
	Expect(resp.Results[0].Error).NotTo(Or(ContainSubstring("password"), ContainSubstring("private")))
	Expect(resp.Results[0].Item).To(Equal("https://vendor.test/tool.rpm"))
}, Entry("unpinned", ""), Entry("missing cached copy", fmt.Sprintf("%064d", 1)))
