package sdk

import (
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Artifact store locations", func() {
	It("keeps a root command's artifacts and pins out of the invoking user's home", func() {
		previous := runningAsRoot
		DeferCleanup(func() { runningAsRoot = previous })
		home := GinkgoT().TempDir()
		GinkgoT().Setenv("HOME", home)
		GinkgoT().Setenv("SUDO_USER", "")

		runningAsRoot = func() bool { return true }
		Expect(artifactCacheDir()).To(Equal(systemArtifactCacheDir))
		Expect(artifactStateDir()).To(Equal(systemArtifactStateDir))

		runningAsRoot = func() bool { return false }
		Expect(artifactCacheDir()).To(HavePrefix(home + string(filepath.Separator)))
		Expect(artifactStateDir()).To(HavePrefix(home + string(filepath.Separator)))
	})
})
