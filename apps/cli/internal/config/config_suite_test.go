package config_test

import (
	"path/filepath"
	"testing"

	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestConfig(t *testing.T) {
	t.Parallel()
	testhelper.ResolveTempDir()
	testhelper.GuardProfile(t)
	RegisterFailHandler(Fail)
	RunSpecs(t, "Config Suite")
}

// Set up test logging suppression for all tests in this suite
var _ = BeforeEach(func() {
	testhelper.SuppressLogs()
	home := GinkgoT().TempDir()
	testhelper.SetProfileEnv(GinkgoT(), home)
	GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", filepath.Join(home, "team"))
	previous := security.SystemOrgPolicyPath
	security.SystemOrgPolicyPath = filepath.Join(home, "system-policy.yaml")
	DeferCleanup(func() { security.SystemOrgPolicyPath = previous })
})

// Providers come from plugin manifests; specs read the repository's own
// (packages/*/metadata.yaml), never a registry cache or the network.
var _ = BeforeEach(func() {
	DeferCleanup(testhelper.PinFirstPartyProviders())
})
