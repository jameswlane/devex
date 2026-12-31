package sdk

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Artifact cache and pins", func() {
	var (
		restore     func()
		cacheDir    string
		destination string
		payload     = []byte("artifact bytes")
		digest      string
		downloads   int
		download    ArtifactDownloader
	)

	BeforeEach(func() {
		sum := sha256.Sum256(payload)
		digest = hex.EncodeToString(sum[:])
		cacheDir = filepath.Join(GinkgoT().TempDir(), "cache")
		restore = SetArtifactDirsForTesting(cacheDir, filepath.Join(GinkgoT().TempDir(), "state"))
		destination = filepath.Join(GinkgoT().TempDir(), "artifact")
		Expect(os.WriteFile(destination, nil, 0o600)).To(Succeed())
		downloads = 0
		download = func(_ context.Context, _, dest string) error {
			downloads++
			return os.WriteFile(dest, payload, 0o600)
		}
	})
	AfterEach(func() { restore() })

	It("downloads, verifies and caches an artifact pinned by SHA256, then serves it from the cache", func() {
		verification := ArtifactVerification{SHA256: digest}
		Expect(ArtifactAvailableOffline(context.Background(), verification)).To(BeFalse())
		result, err := FetchArtifact(context.Background(), "https://example.test/a", destination, verification, ArtifactFetchOptions{}, download)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.ChecksumVerified).To(BeTrue())
		Expect(filepath.Join(cacheDir, digest)).To(BeAnExistingFile())
		Expect(ArtifactAvailableOffline(context.Background(), verification)).To(BeTrue())

		Expect(os.WriteFile(destination, nil, 0o600)).To(Succeed())
		_, err = FetchArtifact(context.Background(), "https://example.test/a", destination, verification, ArtifactFetchOptions{Offline: true}, download)
		Expect(err).NotTo(HaveOccurred())
		Expect(downloads).To(Equal(1))
		Expect(os.ReadFile(destination)).To(Equal(payload))
	})

	It("keeps an artifact by digest until it is dropped", func() {
		source := filepath.Join(GinkgoT().TempDir(), "installed")
		Expect(os.WriteFile(source, payload, 0o600)).To(Succeed())
		fetch := func() error {
			_, err := FetchArtifact(context.Background(), "https://example.test/a", destination, ArtifactVerification{SHA256: digest}, ArtifactFetchOptions{Offline: true}, download)
			return err
		}
		KeepArtifact(source, digest)
		Expect(fetch()).To(Succeed())
		Expect(os.ReadFile(destination)).To(Equal(payload))
		DropArtifact(digest)
		Expect(fetch()).To(MatchError(ContainSubstring("offline artifact cache miss")))

		// Only a digest names a cache entry.
		KeepArtifact(source, "../escape")
		Expect(filepath.Join(filepath.Dir(cacheDir), "escape")).NotTo(BeAnExistingFile())
		DropArtifact("../installed")
		Expect(source).To(BeAnExistingFile())
	})

	It("refuses a checksum mismatch and caches nothing", func() {
		verification := ArtifactVerification{SHA256: hex.EncodeToString(make([]byte, 32))}
		_, err := FetchArtifact(context.Background(), "https://example.test/a", destination, verification, ArtifactFetchOptions{}, download)
		Expect(err).To(MatchError(ContainSubstring("checksum mismatch")))
		Expect(filepath.Join(cacheDir, verification.SHA256)).NotTo(BeAnExistingFile())
	})

	It("replaces a corrupt cache entry with a fresh download", func() {
		Expect(os.MkdirAll(cacheDir, 0o750)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(cacheDir, digest), []byte("tampered"), 0o600)).To(Succeed())
		_, err := FetchArtifact(context.Background(), "https://example.test/a", destination, ArtifactVerification{SHA256: digest}, ArtifactFetchOptions{}, download)
		Expect(err).NotTo(HaveOccurred())
		Expect(downloads).To(Equal(1))
		Expect(os.ReadFile(filepath.Join(cacheDir, digest))).To(Equal(payload))
	})

	It("bypasses the cache with --no-cache", func() {
		verification := ArtifactVerification{SHA256: digest}
		_, err := FetchArtifact(context.Background(), "https://example.test/a", destination, verification, ArtifactFetchOptions{NoCache: true}, download)
		Expect(err).NotTo(HaveOccurred())
		Expect(filepath.Join(cacheDir, digest)).NotTo(BeAnExistingFile())
	})

	It("refuses offline installs it cannot serve from the cache", func() {
		_, err := FetchArtifact(context.Background(), "https://example.test/a", destination, ArtifactVerification{SHA256: digest}, ArtifactFetchOptions{Offline: true}, download)
		Expect(err).To(MatchError(ContainSubstring("offline artifact cache miss")))
		_, err = FetchArtifact(context.Background(), "https://example.test/a", destination, ArtifactVerification{}, ArtifactFetchOptions{Offline: true}, download)
		Expect(err).To(MatchError(ContainSubstring("pinned by SHA256")))
		_, err = FetchArtifact(context.Background(), "https://example.test/a", destination, ArtifactVerification{SignatureURL: "https://example.test/a.sig"}, ArtifactFetchOptions{Offline: true}, download)
		Expect(err).To(MatchError(ContainSubstring("offline signature verification")))
		_, err = FetchArtifact(context.Background(), "https://example.test/a", destination, ArtifactVerification{}, ArtifactFetchOptions{Offline: true, NoCache: true}, download)
		Expect(err).To(MatchError(ContainSubstring("cannot be combined")))
		Expect(downloads).To(BeZero())
	})

	It("reports download failures", func() {
		failing := func(context.Context, string, string) error { return errors.New("boom") }
		_, err := FetchArtifact(context.Background(), "https://example.test/a", destination, ArtifactVerification{}, ArtifactFetchOptions{}, failing)
		Expect(err).To(MatchError("boom"))
	})

	It("records pins and decides upgrades from them", func() {
		oldPin := PinOf("https://example.test/v1", ArtifactVerification{SHA256: "SHA256:" + digest})
		Expect(oldPin.SHA256).To(Equal(digest))
		Expect(oldPin.IsPinned()).To(BeTrue())

		decision, err := DecideArtifactUpgrade("p", "tool", oldPin, false)
		Expect(err).NotTo(HaveOccurred())
		Expect(decision).To(Equal(UpgradeNotInstalled))
		decision, _ = DecideArtifactUpgrade("p", "tool", oldPin, true)
		Expect(decision).To(Equal(UpgradeReinstall), "an install without a record is reinstalled once")

		Expect(RecordArtifactPin("p", "tool", oldPin)).To(Succeed())
		decision, _ = DecideArtifactUpgrade("p", "tool", oldPin, true)
		Expect(decision).To(Equal(UpgradeSkip))
		decision, _ = DecideArtifactUpgrade("p", "tool", PinOf("https://example.test/v2", ArtifactVerification{SHA256: digest}), true)
		Expect(decision).To(Equal(UpgradeReinstall))

		Expect(ForgetArtifactPin("p", "tool")).To(Succeed())
		_, ok, err := InstalledArtifactPin("p", "tool")
		Expect(err).NotTo(HaveOccurred())
		Expect(ok).To(BeFalse())
		Expect(ForgetArtifactPin("p", "tool")).To(Succeed())
	})

	It("keeps pin record names inside the state directory", func() {
		Expect(RecordArtifactPin("p", "../../escape", ArtifactPin{URL: "u"})).To(Succeed())
		_, ok, err := InstalledArtifactPin("p", "../../escape")
		Expect(err).NotTo(HaveOccurred())
		Expect(ok).To(BeTrue())
		Expect(RecordArtifactPin("p", "..", ArtifactPin{})).To(HaveOccurred())
	})

	It("copies cached bytes and propagates missing files and cancellation", func() {
		Expect(CopyCachedArtifact(context.Background(), "/missing-artifact", "/unused")).To(HaveOccurred())
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		Expect(CopyCachedArtifact(ctx, "/unused", "/unused")).To(MatchError(context.Canceled))
	})
})
