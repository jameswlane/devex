package main

import (
	"testing"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestAppimagePlugin(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "AppImage Plugin Suite")
}

// No spec may touch the real artifact cache or pin records.
var _ = BeforeEach(func() {
	DeferCleanup(sdk.SetArtifactDirsForTesting(GinkgoT().TempDir(), GinkgoT().TempDir()))
})
