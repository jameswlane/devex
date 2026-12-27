//go:build integration

package main_test

import (
	"context"
	"os"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	main "github.com/jameswlane/devex/packages/package-manager-apt"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

// These specs run the real apt-get and dpkg. scripts/ci/test-plugin.sh runs
// them in a throwaway container.
var _ = Describe("APT Package Manager Integration Tests", Label("integration"), func() {
	It("installs and removes several packages", func() {
		if os.Getenv("DEVEX_E2E_SANDBOX") != "1" {
			Skip("installs system packages: run it in a container with DEVEX_E2E_SANDBOX=1")
		}
		plugin := main.NewAPTPlugin()
		packages := []string{"hello", "tree"}
		run := func(command string) []sdk.Result {
			GinkgoHelper()
			builder := sdktest.NewRequest(command)
			for _, pkg := range packages {
				builder.Item(sdk.PackagesItem{ID: pkg, Packages: []string{pkg}})
			}
			resp, err := sdktest.RunProvider(context.Background(), plugin, builder.Build())
			Expect(err).NotTo(HaveOccurred())
			return resp.Results
		}
		each := func(status sdk.ResultStatus) OmegaMatcher {
			return HaveExactElements(
				And(HaveField("Item", "hello"), HaveField("Status", status)),
				And(HaveField("Item", "tree"), HaveField("Status", status)),
			)
		}

		Expect(run(sdk.CommandIsInstalled)).To(each(sdk.StatusNotInstalled))
		Expect(run(sdk.CommandInstall)).To(each(sdk.StatusInstalled))
		Expect("/usr/bin/hello").To(BeAnExistingFile())
		Expect("/usr/bin/tree").To(BeAnExistingFile())
		Expect(run(sdk.CommandIsInstalled)).To(each(sdk.StatusInstalled))
		Expect(run(sdk.CommandUninstall)).To(each(sdk.StatusRemoved))
		Expect("/usr/bin/hello").NotTo(BeAnExistingFile())
		Expect(run(sdk.CommandIsInstalled)).To(each(sdk.StatusNotInstalled))
	})
})
