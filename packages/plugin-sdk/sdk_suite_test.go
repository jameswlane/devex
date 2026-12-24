package sdk_test

import (
	"os"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestSDK(t *testing.T) {
	if kind := os.Getenv(signalFixtureEnv); kind != "" {
		runSignalFixture(kind)
	}
	RegisterFailHandler(Fail)
	RunSpecs(t, "Plugin SDK Suite")
}

var _ = BeforeEach(func() {
	GinkgoT().Setenv("CI", "")
	GinkgoT().Setenv("DEVEX_UNATTENDED", "")
	// Inherited directory overrides would point PathsForHome outside a spec's temporary home.
	for _, kind := range []string{"CONFIG", "DATA", "STATE", "CACHE"} {
		GinkgoT().Setenv("XDG_"+kind+"_HOME", "")
		GinkgoT().Setenv("DEVEX_"+kind+"_DIR", "")
	}
})
