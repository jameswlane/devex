package main_test

import (
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	main "github.com/jameswlane/devex/packages/package-manager-mise"
)

func TestPackageManagerMise(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "PackageManagerMise Suite")
}

// Specs exercise the POSIX install path unless they pin another OS, and never
// see a mise the host installed with winget.
var _ = BeforeEach(func() {
	DeferCleanup(main.SetTargetOS("linux"))
	GinkgoT().Setenv("LOCALAPPDATA", GinkgoT().TempDir())
})
