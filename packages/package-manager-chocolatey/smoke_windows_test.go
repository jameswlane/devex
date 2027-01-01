package main_test

import (
	"context"
	"os"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	plugin "github.com/jameswlane/devex/packages/package-manager-chocolatey"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

var _ = Describe("Chocolatey smoke test", func() {
	It("installs and removes the portable which package", func() {
		if os.Getenv("DEVEX_CHOCOLATEY_SMOKE") != "1" {
			Skip("set DEVEX_CHOCOLATEY_SMOKE=1 in a disposable administrator terminal")
		}
		p := plugin.NewPlugin()
		invoke := func(verb string) bool {
			GinkgoHelper()
			resp, err := sdktest.RunProvider(context.Background(), p, request(verb, "which"))
			Expect(err).NotTo(HaveOccurred())
			return len(resp.MissingItems()) == 0
		}
		if invoke("is-installed") {
			Skip("which is already installed")
		}
		DeferCleanup(func() {
			if invoke("is-installed") {
				invoke("uninstall")
			}
		})
		invoke("install")
		Expect(invoke("is-installed")).To(BeTrue())
		invoke("uninstall")
		Expect(invoke("is-installed")).To(BeFalse())
	})
})
