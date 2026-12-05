package sdk

import (
	"context"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"os"
	"path/filepath"
)

var _ = Describe("Cached artifact handoff", func() {
	It("preserves the private path in a plugin request and copies bytes without network", func() {
		source := filepath.Join(GinkgoT().TempDir(), "source")
		destination := filepath.Join(GinkgoT().TempDir(), "destination")
		Expect(os.WriteFile(source, []byte("fixture"), 0600)).To(Succeed())
		Expect(os.WriteFile(destination, []byte("previous longer bytes"), 0600)).To(Succeed())
		metadata := ArtifactVerification{CachedPath: source, SHA256: "pinned"}
		options, args, _ := ParseFlagArgs(append(metadata.Arguments(), "https://example.test/tool"))
		parsed, err := VerificationFromOptions(ArtifactVerification{}, options)
		Expect(err).NotTo(HaveOccurred())
		Expect(args).To(Equal([]string{"https://example.test/tool"}))
		Expect(parsed).To(Equal(metadata))
		Expect(CopyCachedArtifact(context.Background(), source, destination)).To(Succeed())
		Expect(os.Remove(source)).To(Succeed())
		Expect(os.ReadFile(destination)).To(Equal([]byte("fixture")))
	})
	It("requires a pinned checksum for a local handoff", func() {
		_, err := VerificationFromOptions(ArtifactVerification{}, map[string]any{"artifact_path": "/tmp/artifact"})
		Expect(err).To(MatchError(ContainSubstring("requires a pinned sha256")))
	})

	It("propagates missing files and cancellation", func() {
		Expect(CopyCachedArtifact(context.Background(), "/missing-artifact", "/unused")).To(HaveOccurred())
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		Expect(CopyCachedArtifact(ctx, "/unused", "/unused")).To(MatchError(context.Canceled))
	})
})
