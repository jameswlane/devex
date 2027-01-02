package setup_test

import (
	"path/filepath"
	"testing"

	"github.com/jameswlane/devex/apps/cli/internal/homebrew"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestSetup(t *testing.T) {
	testhelper.ResolveTempDir()
	testhelper.GuardProfile(t)
	RegisterFailHandler(Fail)
	RunSpecs(t, "Setup Suite")
}

var _ = BeforeEach(func() {
	home := GinkgoT().TempDir()
	testhelper.SetProfileEnv(GinkgoT(), home)
	GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", filepath.Join(home, "team"))
	previous := security.SystemOrgPolicyPath
	security.SystemOrgPolicyPath = filepath.Join(home, "system-policy.yaml")
	DeferCleanup(func() { security.SystemOrgPolicyPath = previous })
	// Automated setup registers the plugins on disk; keep the host's out.
	GinkgoT().Setenv("DEVEX_DATA_DIR", filepath.Join(home, "data"))
	DeferCleanup(installers.SetPluginBootstrapForTesting(nil))
})

// Providers come from plugin manifests; specs read the repository's own
// (packages/*/metadata.yaml), never a registry cache or the network.
var _ = BeforeEach(func() {
	DeferCleanup(testhelper.PinFirstPartyProviders())
	DeferCleanup(homebrew.SetForTesting("/homebrew-of-the-specs/bin", ""))
	DeferCleanup(installers.SetProviderPluginInfoForTesting(testhelper.FirstPartyBatchManifests()))
})
