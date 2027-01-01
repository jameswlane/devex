package systemduser_test

import (
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestSystemdUser(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "systemd user units")
}
