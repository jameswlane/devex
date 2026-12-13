package main_test

import (
	main "github.com/jameswlane/devex/packages/package-manager-flatpak"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Flatpak manifest", func() {
	It("declares batch installs of package names without the item schema", func() {
		info := main.NewFlatpakPlugin().Info()
		Expect(info.Capabilities).To(ContainElement(sdk.CapabilityBatchInstall))
		Expect(info.Schemas).NotTo(ContainElement("item"))
	})
})
