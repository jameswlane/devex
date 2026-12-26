package homeowner_test

import (
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
)

func TestHomeowner(t *testing.T) {
	testhelper.ResolveTempDir()
	RegisterFailHandler(Fail)
	RunSpecs(t, "Homeowner Suite")
}
