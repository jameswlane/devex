package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("latest items and what counts as a pin (#448)", func() {
	const latestSignature = "https://github.com/jdx/mise/releases/latest/download/install.ps1.sig"

	DescribeTable("classifies resolvedCurlpipe.fixed()",
		func(latest bool, verification sdk.ArtifactVerification, want bool) {
			r := resolvedCurlpipe{
				id:           "mise",
				url:          "https://mise.run/powershell",
				verification: verification,
				latest:       latest,
			}
			Expect(r.fixed()).To(Equal(want))
		},
		Entry("unpinned script", false, sdk.ArtifactVerification{}, false),
		Entry("latest unpinned script", true, sdk.ArtifactVerification{}, false),
		Entry("signature", false, sdk.ArtifactVerification{SignatureURL: latestSignature}, true),
		Entry("signature of a latest item", true, sdk.ArtifactVerification{SignatureURL: latestSignature}, false),
		Entry("sha256", false, sdk.ArtifactVerification{SHA256: strings.Repeat("a", 64)}, true),
		Entry("checksum_url of a latest item", true, sdk.ArtifactVerification{
			ChecksumURL:  "https://github.com/jdx/mise/releases/latest/download/SHASUMS256.txt",
			SignatureURL: latestSignature,
		}, true),
	)

	It("reports an uninstalled release archive that sets latest as not installed on upgrade", func() {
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
			Latest:           true,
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

	cachedDigest := fmt.Sprintf("%x", sha256.Sum256([]byte("cached")))

	DescribeTable("refuses in a dry run what an offline install refuses",
		func(offline bool, verification sdk.ArtifactVerification, refused bool) {
			cacheDir := GinkgoT().TempDir()
			DeferCleanup(sdk.SetArtifactDirsForTesting(cacheDir, GinkgoT().TempDir()))
			Expect(os.WriteFile(filepath.Join(cacheDir, cachedDigest), []byte("cached"), 0o600)).To(Succeed())
			req := sdktest.NewRequest(sdk.CommandInstall).DryRun(true).Item(CurlpipeItem{
				DownloadItemBase: sdk.DownloadItemBase{ID: "tool"},
				URL:              "https://mise.run/install",
				Verification:     verification,
			}).Build()
			req.Options.Offline = offline
			DeferCleanup(SetTargetOS("linux"))
			resp, err := sdktest.RunProvider(context.Background(), NewCurlpipePlugin(), req)
			if refused {
				Expect(err).To(MatchError(ContainSubstring("tool can't be installed offline")))
				return
			}
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{{Item: "tool", Status: sdk.StatusPlanned}}))
		},
		Entry("signature", true, sdk.ArtifactVerification{SignatureURL: latestSignature}, true),
		Entry("checksum file", true, sdk.ArtifactVerification{SHA256: cachedDigest, ChecksumURL: "https://mise.run/SHASUMS256.txt"}, true),
		Entry("no check", true, sdk.ArtifactVerification{}, true),
		Entry("sha256 that isn't cached", true, sdk.ArtifactVerification{SHA256: strings.Repeat("a", 64)}, true),
		Entry("cached sha256", true, sdk.ArtifactVerification{SHA256: cachedDigest}, false),
		Entry("signature while online", false, sdk.ArtifactVerification{SignatureURL: latestSignature}, false),
	)

	It("refuses --offline with --no-cache in a dry run, even when the script is cached", func() {
		cacheDir := GinkgoT().TempDir()
		DeferCleanup(sdk.SetArtifactDirsForTesting(cacheDir, GinkgoT().TempDir()))
		Expect(os.WriteFile(filepath.Join(cacheDir, cachedDigest), []byte("cached"), 0o600)).To(Succeed())
		req := sdktest.NewRequest(sdk.CommandInstall).DryRun(true).Item(CurlpipeItem{
			DownloadItemBase: sdk.DownloadItemBase{ID: "tool"},
			URL:              "https://mise.run/install",
			Verification:     sdk.ArtifactVerification{SHA256: cachedDigest},
		}).Build()
		req.Options.Offline, req.Options.NoCache = true, true
		_, err := sdktest.RunProvider(context.Background(), NewCurlpipePlugin(), req)
		Expect(err).To(MatchError(ContainSubstring("tool can't be installed offline")))
	})

	It("refuses latest together with a fixed checksum", func() {
		req := sdktest.NewRequest(sdk.CommandUpgrade).Item(CurlpipeItem{
			DownloadItemBase: sdk.DownloadItemBase{ID: "both"},
			URL:              "https://mise.run/install",
			Latest:           true,
			Verification:     sdk.ArtifactVerification{SHA256: strings.Repeat("a", 64)},
		}).Build()
		_, err := sdktest.RunProvider(context.Background(), NewCurlpipePlugin(), req)
		Expect(err).To(MatchError(ContainSubstring("item both sets both latest and verification.sha256")))
	})
})
