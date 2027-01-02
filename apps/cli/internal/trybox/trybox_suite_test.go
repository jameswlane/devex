package trybox

import (
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestTrybox(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Trybox Suite")
}
