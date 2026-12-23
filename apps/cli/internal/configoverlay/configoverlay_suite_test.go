package configoverlay_test

import (
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestConfigOverlay(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "ConfigOverlay Suite")
}
