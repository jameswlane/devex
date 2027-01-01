package main

import (
	"context"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Vendor downloads", func() {
	DescribeTable("keep a refused redirect's address, which can carry credentials, out of the error", func(location, reason string) {
		site := newVendorSite()
		const source = "https://vendor.test/app/Tool.dmg"
		site.redirects[source] = location
		err := downloadTo(&sdk.CommandContext{}, "Tool")(context.Background(), source, GinkgoT().TempDir())
		Expect(err).To(MatchError(And(ContainSubstring(reason), Not(ContainSubstring("SECRET")))))
	},
		Entry("an invalid address", "https://cdn.vendor.test/%zz/Tool.dmg?token=SECRET", "the server sent an invalid redirect"),
		Entry("plain http", "http://cdn.vendor.test/Tool.dmg?token=SECRET", "need an https address"))
})
