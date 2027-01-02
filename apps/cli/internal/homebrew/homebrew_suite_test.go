package homebrew

import (
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestHomebrew(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Homebrew Suite")
}
