package main

import (
	"context"
	"path/filepath"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("moving signature URL pinning rules (#448)", func() {
	DescribeTable("classifies resolvedCurlpipe.fixed()",
		func(verification sdk.ArtifactVerification, want bool) {
			r := resolvedCurlpipe{
				id:           "mise",
				url:          "https://mise.run/powershell",
				verification: verification,
			}
			Expect(r.fixed()).To(Equal(want))
		},
		Entry("unpinned script", sdk.ArtifactVerification{}, false),
		Entry("moving GitHub latest signature only", sdk.ArtifactVerification{
			Policy:       "required",
			SignatureURL: "https://github.com/jdx/mise/releases/latest/download/install.ps1.sig",
			Fingerprint:  sdk.MiseReleaseKeyFingerprint,
		}, false),
		Entry("fixed tag signature URL", sdk.ArtifactVerification{
			Policy:       "required",
			SignatureURL: "https://github.com/jdx/mise/releases/download/v2026.1.0/install.ps1.sig",
		}, true),
		Entry("moving path only in query string", sdk.ArtifactVerification{
			Policy:       "required",
			SignatureURL: "https://vendor.example/install.ps1.sig?next=/releases/latest/download/install.ps1.sig",
		}, true),
		Entry("moving path only in fragment", sdk.ArtifactVerification{
			Policy:       "required",
			SignatureURL: "https://vendor.example/install.ps1.sig#/releases/latest/download/install.ps1.sig",
		}, true),
		Entry("sha256 with moving latest signature", sdk.ArtifactVerification{
			Policy:       "required",
			SHA256:       strings.Repeat("a", 64),
			SignatureURL: "https://github.com/jdx/mise/releases/latest/download/install.ps1.sig",
		}, true),
		Entry("checksum_url with moving latest signature", sdk.ArtifactVerification{
			Policy:       "required",
			ChecksumURL:  "https://github.com/jdx/mise/releases/latest/download/SHASUMS256.txt",
			SignatureURL: "https://github.com/jdx/mise/releases/latest/download/install.ps1.sig",
		}, true),
	)

	It("reports an uninstalled release archive with a moving signature URL as not installed on upgrade", func() {
		DeferCleanup(sdk.SetArtifactDirsForTesting(GinkgoT().TempDir(), GinkgoT().TempDir()))
		dest := filepath.Join(GinkgoT().TempDir(), "bin")
		downloaded := false
		oldDownload := downloadArtifact
		DeferCleanup(func() { downloadArtifact = oldDownload })
		downloadArtifact = func(_ context.Context, _, _ string) error {
			downloaded = true
			return nil
		}

		req := sdktest.NewRequest(sdk.CommandUpgrade).Item(CurlpipeItem{
			DownloadItemBase: sdk.DownloadItemBase{ID: "moving-archive"},
			URL:              "https://github.com/example/tool/releases/latest/download/tool.tar.gz",
			Destination:      dest,
			InstalledBinary:  "devex-missing-archive-tool",
			Verification: sdk.ArtifactVerification{
				Policy:       "required",
				SignatureURL: "https://github.com/example/tool/releases/latest/download/tool.tar.gz.sig",
			},
		}).Build()

		resp, err := sdktest.RunProvider(context.Background(), NewCurlpipePlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(Equal([]sdk.Result{{Item: "moving-archive", Status: sdk.StatusNotInstalled}}))
		Expect(downloaded).To(BeFalse())
	})
})
