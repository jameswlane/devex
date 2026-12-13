package main

import (
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestPackageManagerPNPM(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "package-manager-pnpm Suite")
}
