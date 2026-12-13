package main

import (
	"testing"

	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/vcshosttest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestHost(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "tool-gitlab Suite")
}

var _ = Describe("vcs-host gitlab", func() {
	vcshosttest.Specs(newPlugin, "glab", "gitlab.com")
})
