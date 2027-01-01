package main

import (
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestWindowsFeaturePlugin(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Windows Feature Plugin Suite")
}
