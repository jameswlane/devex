package main_test

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"

	main "github.com/jameswlane/devex/packages/package-manager-curlpipe"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Script integrity before execution", func() {
	var recorder *sdktest.Recorder
	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), "bash", "curl")
		recorder.Fallback("curl", sdktest.Response{Stdout: "200 "})
		GinkgoT().Setenv("DEVEX_UNATTENDED", "1")
		original := sdk.NewCommandContext
		DeferCleanup(func() { sdk.NewCommandContext = original })
		sdk.NewCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
			if name == "curl" {
				Expect(os.WriteFile(args[2], []byte("echo fixture\n"), 0600)).To(Succeed())
			}
			return original(ctx, name, args...)
		}
	})

	It("runs a script pinned by SHA256 from the artifact cache without downloading", func() {
		script := []byte("echo fixture\n")
		digest := fmt.Sprintf("%x", sha256.Sum256(script))
		cacheDir := GinkgoT().TempDir()
		DeferCleanup(sdk.SetArtifactDirsForTesting(cacheDir, GinkgoT().TempDir()))
		Expect(os.WriteFile(filepath.Join(cacheDir, digest), script, 0o600)).To(Succeed())
		req := sdktest.NewRequest(sdk.CommandInstall).
			Item(main.CurlpipeItem{
				DownloadItemBase: sdk.DownloadItemBase{ID: "docker"},
				URL:              "https://get.docker.com",
				Verification:     sdk.ArtifactVerification{SHA256: digest},
			}).Build()
		_, err := sdktest.RunProvider(context.Background(), main.NewCurlpipePlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("curl")).To(BeEmpty())
		Expect(recorder.Calls("bash")).To(HaveLen(1))
	})

	It("downloads again when the cached script no longer matches its pin", func() {
		script := []byte("echo fixture\n")
		digest := fmt.Sprintf("%x", sha256.Sum256(script))
		cacheDir := GinkgoT().TempDir()
		DeferCleanup(sdk.SetArtifactDirsForTesting(cacheDir, GinkgoT().TempDir()))
		Expect(os.WriteFile(filepath.Join(cacheDir, digest), []byte("corrupt"), 0o600)).To(Succeed())
		req := sdktest.NewRequest(sdk.CommandInstall).
			Item(main.CurlpipeItem{
				DownloadItemBase: sdk.DownloadItemBase{ID: "docker"},
				URL:              "https://get.docker.com",
				Verification:     sdk.ArtifactVerification{SHA256: digest},
			}).Build()
		_, err := sdktest.RunProvider(context.Background(), main.NewCurlpipePlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("curl")).To(HaveLen(1))
		Expect(os.ReadFile(filepath.Join(cacheDir, digest))).To(Equal(script))
	})

	It("refuses an offline install it cannot serve from the cache", func() {
		req := sdktest.NewRequest(sdk.CommandInstall).
			Item(main.CurlpipeItem{
				DownloadItemBase: sdk.DownloadItemBase{ID: "docker"},
				URL:              "https://get.docker.com",
				Verification:     sdk.ArtifactVerification{SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte("x")))},
			}).Build()
		req.Options.Offline = true
		_, err := sdktest.RunProvider(context.Background(), main.NewCurlpipePlugin(), req)
		Expect(err).To(MatchError(ContainSubstring("offline artifact cache miss")))
		Expect(recorder.Calls("curl")).To(BeEmpty())
		Expect(recorder.Calls("bash")).To(BeEmpty())
	})

	It("refuses a signature that does not verify before running the script", func() {
		req := sdktest.NewRequest(sdk.CommandInstall).
			Item(main.CurlpipeItem{
				DownloadItemBase: sdk.DownloadItemBase{ID: "docker"},
				URL:              "https://get.docker.com",
				Verification:     sdk.ArtifactVerification{SignatureURL: "https://get.docker.com/install.sig"},
			}).Build()
		_, err := sdktest.RunProvider(context.Background(), main.NewCurlpipePlugin(), req)
		Expect(err).To(MatchError(ContainSubstring("download integrity verification failed")))
		Expect(recorder.Calls("bash")).To(BeEmpty())
	})

	It("rejects a mismatched digest before requesting script execution", func() {
		req := sdktest.NewRequest(sdk.CommandInstall).
			Item(main.CurlpipeItem{
				DownloadItemBase: sdk.DownloadItemBase{ID: "docker"},
				URL:              "https://get.docker.com",
				Verification:     sdk.ArtifactVerification{SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte("other")))},
			}).Build()
		_, err := sdktest.RunProvider(context.Background(), main.NewCurlpipePlugin(), req)
		Expect(err).To(MatchError(ContainSubstring("checksum mismatch")))
		Expect(recorder.Calls("bash")).To(BeEmpty())
	})

	It("accepts a matching digest", func() {
		req := sdktest.NewRequest(sdk.CommandInstall).
			Item(main.CurlpipeItem{
				DownloadItemBase: sdk.DownloadItemBase{ID: "docker"},
				URL:              "https://get.docker.com",
				Verification:     sdk.ArtifactVerification{SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte("echo fixture\n")))},
			}).Build()
		_, err := sdktest.RunProvider(context.Background(), main.NewCurlpipePlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("bash")).To(HaveLen(1))
	})
})
