package sdk

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Artifact ownership under sudo", func() {
	It("gives pins, cached artifacts and the directories created for them to the invoking user", func() {
		home := GinkgoT().TempDir()
		restore := SetArtifactDirsForTesting(filepath.Join(home, ".cache", "devex", "artifacts"), filepath.Join(home, ".local", "state", "devex", "artifacts"))
		DeferCleanup(restore)
		oldOwner, oldChown := artifactOwner, artifactChown
		DeferCleanup(func() { artifactOwner, artifactChown = oldOwner, oldChown })
		artifactOwner = func() (UserIdentity, bool) {
			return UserIdentity{Username: "dev", UID: "1000", GID: "1000", HomeDir: home}, true
		}
		var chowned []string
		artifactChown = func(path string, uid, gid int) error {
			Expect(uid).To(Equal(1000))
			Expect(gid).To(Equal(1000))
			chowned = append(chowned, path)
			return nil
		}

		Expect(RecordArtifactPin("package-manager-curlpipe", "tool", ArtifactPin{URL: "https://example.test/a", SHA256: "aa"})).To(Succeed())
		Expect(chowned).To(ContainElements(
			filepath.Join(home, ".local", "state", "devex", "artifacts", "package-manager-curlpipe", "tool.json"),
			filepath.Join(home, ".local", "state", "devex", "artifacts", "package-manager-curlpipe"),
			filepath.Join(home, ".local"),
		))
		Expect(chowned).NotTo(ContainElement(home))

		chowned = nil
		payload := []byte("bytes")
		source := filepath.Join(GinkgoT().TempDir(), "src")
		Expect(os.WriteFile(source, payload, 0o600)).To(Succeed())
		destination := filepath.Join(GinkgoT().TempDir(), "dest")
		Expect(os.WriteFile(destination, nil, 0o600)).To(Succeed())
		sum := sha256.Sum256(payload)
		digest := hex.EncodeToString(sum[:])
		_, err := FetchArtifact(context.Background(), "https://example.test/a", destination,
			ArtifactVerification{SHA256: digest}, ArtifactFetchOptions{},
			func(_ context.Context, _, dest string) error { return os.WriteFile(dest, payload, 0o600) })
		Expect(err).NotTo(HaveOccurred())
		Expect(chowned).To(ContainElements(
			filepath.Join(home, ".cache", "devex", "artifacts", digest),
			filepath.Join(home, ".cache"),
		))
	})
})
