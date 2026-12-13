package main

import (
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestPackageManagerNPM(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "package-manager-npm Suite")
}
