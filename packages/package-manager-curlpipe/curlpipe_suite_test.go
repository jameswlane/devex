package main_test

import (
	"testing"

	main "github.com/jameswlane/devex/packages/package-manager-curlpipe"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestCurlpipe(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Curlpipe Plugin Suite")
}

// Specs exercise the POSIX path unless they pin another OS, and never touch
// the real artifact cache or pin records.
var _ = BeforeEach(func() {
	DeferCleanup(main.SetTargetOS("linux"))
	// Specs never read the PATH saved for the account that runs them.
	DeferCleanup(main.SetUserPath(func() (string, error) { return "", nil }))
	DeferCleanup(sdk.SetArtifactDirsForTesting(GinkgoT().TempDir(), GinkgoT().TempDir()))
})
