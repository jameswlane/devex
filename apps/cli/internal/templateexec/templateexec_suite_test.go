package templateexec_test

import (
	"path/filepath"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/homebrew"
	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
)

func TestTemplateExec(t *testing.T) {
	testhelper.ResolveTempDir()
	// Exercise inherited input isolation even on a clean CI runner.
	t.Setenv("DEVEX_INPUT_KUBECTL_VERSION", "x")
	RegisterFailHandler(Fail)
	RunSpecs(t, "Template Execution Runtime Suite")
}

var _ = BeforeEach(func() {
	testhelper.ClearTemplateInputs(GinkgoT())
	testhelper.SetProfileEnv(GinkgoT(), GinkgoT().TempDir())
	GinkgoT().Setenv("XDG_STATE_HOME", GinkgoT().TempDir())
	GinkgoT().Setenv("DEVEX_STATE_DIR", "")
	GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", filepath.Join(GinkgoT().TempDir(), "team"))
	previous := security.SystemOrgPolicyPath
	security.SystemOrgPolicyPath = filepath.Join(GinkgoT().TempDir(), "system-policy.yaml")
	DeferCleanup(func() { security.SystemOrgPolicyPath = previous })
})

var _ = BeforeSuite(func() {
	DeferCleanup(testhelper.PinFirstPartyProviders())
	DeferCleanup(homebrew.SetForTesting("/homebrew-of-the-specs/bin", ""))
})
