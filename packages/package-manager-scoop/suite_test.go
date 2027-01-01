package main_test

import (
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestScoopPlugin(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Scoop Plugin Suite")
}
