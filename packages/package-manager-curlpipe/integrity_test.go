package main_test

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"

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

	It("executes a verified private handoff without downloading", func() {
		file, err := os.CreateTemp(GinkgoT().TempDir(), "cached-*")
		Expect(err).NotTo(HaveOccurred())
		_, err = file.WriteString("echo fixture\n")
		Expect(err).NotTo(HaveOccurred())
		Expect(file.Close()).To(Succeed())
		req := sdktest.NewRequest(sdk.CommandInstall).
			Item(sdk.PackagesItem{
				ID:       "https://get.docker.com",
				Packages: []string{"https://get.docker.com"},
				Options: map[string]any{
					"artifact_path": file.Name(),
					"sha256":        fmt.Sprintf("%x", sha256.Sum256([]byte("echo fixture\n"))),
				},
			}).Build()
		_, err = sdktest.RunProvider(context.Background(), main.NewCurlpipePlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("curl")).To(BeEmpty())
		Expect(recorder.Calls("bash")).To(HaveLen(1))
	})

	It("rejects corrupt handoffs before execution without downloading", func() {
		file, err := os.CreateTemp(GinkgoT().TempDir(), "cached-*")
		Expect(err).NotTo(HaveOccurred())
		_, err = file.WriteString("corrupt")
		Expect(err).NotTo(HaveOccurred())
		Expect(file.Close()).To(Succeed())
		req := sdktest.NewRequest(sdk.CommandInstall).
			Item(sdk.PackagesItem{
				ID:       "https://get.docker.com",
				Packages: []string{"https://get.docker.com"},
				Options: map[string]any{
					"artifact_path": file.Name(),
					"sha256":        fmt.Sprintf("%x", sha256.Sum256([]byte("expected"))),
				},
			}).Build()
		_, err = sdktest.RunProvider(context.Background(), main.NewCurlpipePlugin(), req)
		Expect(err).To(MatchError(ContainSubstring("checksum mismatch")))
		Expect(recorder.Calls("curl")).To(BeEmpty())
		Expect(recorder.Calls("bash")).To(BeEmpty())
	})

	It("rejects a mismatched digest before requesting script execution", func() {
		req := sdktest.NewRequest(sdk.CommandInstall).
			Item(sdk.PackagesItem{
				ID:       "https://get.docker.com",
				Packages: []string{"https://get.docker.com"},
				Options: map[string]any{
					"sha256": fmt.Sprintf("%x", sha256.Sum256([]byte("other"))),
				},
			}).Build()
		_, err := sdktest.RunProvider(context.Background(), main.NewCurlpipePlugin(), req)
		Expect(err).To(MatchError(ContainSubstring("checksum mismatch")))
		Expect(recorder.Calls("bash")).To(BeEmpty())
	})

	It("accepts a matching digest", func() {
		req := sdktest.NewRequest(sdk.CommandInstall).
			Item(sdk.PackagesItem{
				ID:       "https://get.docker.com",
				Packages: []string{"https://get.docker.com"},
				Options: map[string]any{
					"sha256": fmt.Sprintf("%x", sha256.Sum256([]byte("echo fixture\n"))),
				},
			}).Build()
		_, err := sdktest.RunProvider(context.Background(), main.NewCurlpipePlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("bash")).To(HaveLen(1))
	})
})
