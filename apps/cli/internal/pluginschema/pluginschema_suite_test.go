package pluginschema_test

import (
	"testing"

	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestPluginSchema(t *testing.T) {
	t.Parallel()
	testhelper.GuardProfile(t)
	RegisterFailHandler(Fail)
	RunSpecs(t, "Plugin Schema Suite")
}

var _ = BeforeEach(func() {
	testhelper.SetProfileEnv(GinkgoT(), GinkgoT().TempDir())
})
