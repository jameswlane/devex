package keepawake

import (
	"os"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// installHelper runs the install process that a spec kills; only Unix has one.
var installHelper func()

func TestKeepawake(t *testing.T) {
	if os.Getenv(helperEnv) != "" {
		installHelper()
		return
	}
	RegisterFailHandler(Fail)
	RunSpecs(t, "Keepawake Suite")
}

// helperEnv names the caffeinate that the install process uses.
const helperEnv = "DEVEX_TEST_CAFFEINATE"
