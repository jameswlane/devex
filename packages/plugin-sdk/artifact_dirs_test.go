package sdk

import (
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Artifact store locations", func() {
	It("keeps a root command's artifacts and pins in system directories, ignoring user directory overrides", func() {
		previous := runningAsRoot
		DeferCleanup(func() { runningAsRoot = previous })
		cache, state := GinkgoT().TempDir(), GinkgoT().TempDir()
		GinkgoT().Setenv("DEVEX_CACHE_DIR", cache)
		GinkgoT().Setenv("DEVEX_STATE_DIR", state)
		GinkgoT().Setenv("SUDO_USER", "")

		runningAsRoot = func() bool { return true }
		Expect(artifactCacheDir()).To(Equal(systemArtifactCacheDir))
		Expect(artifactStateDir()).To(Equal(systemArtifactStateDir))

		runningAsRoot = func() bool { return false }
		Expect(artifactCacheDir()).To(Equal(filepath.Join(cache, "artifacts")))
		Expect(artifactStateDir()).To(Equal(filepath.Join(state, "artifacts")))
	})
})
