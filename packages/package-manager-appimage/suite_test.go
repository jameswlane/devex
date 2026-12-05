package main

import (
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestAppimagePlugin(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "AppImage Plugin Suite")
}
