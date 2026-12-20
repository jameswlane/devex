package devcontainer_test

import (
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
)

func TestDevcontainer(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Devcontainer Suite")
}

var _ = BeforeSuite(func() { DeferCleanup(testhelper.PinFirstPartyProviders()) })
