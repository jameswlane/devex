package main

import (
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestVendorPlugin(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Vendor Plugin Suite")
}
