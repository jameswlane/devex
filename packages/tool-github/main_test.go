package main

import (
	"testing"

	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/vcshosttest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestHost(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "tool-github Suite")
}

var _ = Describe("vcs-host github", func() {
	vcshosttest.Specs(newPlugin, "gh", "github.com")
})
