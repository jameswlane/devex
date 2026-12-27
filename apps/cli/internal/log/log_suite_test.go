package log_test

import (
	"testing"

	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestLog(t *testing.T) {
	t.Parallel()
	testhelper.GuardProfile(t)
	RegisterFailHandler(Fail)
	RunSpecs(t, "Log Suite")
}

// Set up test logging suppression for all tests in this suite
var _ = BeforeEach(func() {
	testhelper.SetProfileEnv(GinkgoT(), GinkgoT().TempDir())
	testhelper.SuppressLogs()
})
