package main

import (
	"bytes"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Vendor items", func() {
	mac := VendorItem{ItemBase: sdk.ItemBase{ID: "tool"}, URL: "https://vendor.test/Tool.dmg", Publisher: "ABCDE12345", App: "Tool.app"}
	windows := VendorItem{ItemBase: sdk.ItemBase{ID: "tool"}, URL: "https://vendor.test/Tool%20Setup.EXE?x=1", Publisher: "Tool Inc", Product: "Tool"}

	It("accepts a file for this system", func() {
		Expect(mac.validate("darwin")).To(Succeed())
		Expect(windows.validate("windows")).To(Succeed())
	})

	DescribeTable("refuses an item it can't install safely", func(goos, message string, change func(*VendorItem)) {
		item := mac
		if goos == "windows" {
			item = windows
		}
		change(&item)
		Expect(item.validate(goos)).To(MatchError(ContainSubstring(message)))
	},
		Entry("no name", "darwin", "no application", func(i *VendorItem) { i.ID = "" }),
		Entry("no address", "darwin", "url is missing", func(i *VendorItem) { i.URL = "" }),
		Entry("plain http", "darwin", "https address", func(i *VendorItem) { i.URL = "http://vendor.test/Tool.dmg" }),
		Entry("a format overriding a suffix", "windows", "format", func(i *VendorItem) { i.Format = "msi" }),
		Entry("an unsupported format", "windows", "format", func(i *VendorItem) { i.URL, i.Format = "https://vendor.test/latest", "bat" }),
		Entry("a version instead of a file type", "windows", "must name a", func(i *VendorItem) { i.URL = "https://vendor.test/tool-1.2" }),
		Entry("another file type", "darwin", "must name a .dmg", func(i *VendorItem) { i.URL = "https://vendor.test/Tool.zip" }),
		Entry("a file for Windows", "darwin", "another system", func(i *VendorItem) { i.URL = "https://vendor.test/Tool.msi" }),
		Entry("a file for macOS", "windows", "another system", func(i *VendorItem) { i.URL = "https://vendor.test/Tool.pkg" }),
		Entry("no publisher", "windows", "publisher is missing", func(i *VendorItem) { i.Publisher = " " }),
		Entry("a name instead of a team", "darwin", "Apple Team ID", func(i *VendorItem) { i.Publisher = "Tool Inc" }),
		Entry("an image without app", "darwin", "needs app", func(i *VendorItem) { i.App = "" }),
		Entry("an application outside the folder", "darwin", "name of an application", func(i *VendorItem) { i.App = "../Tool.app" }),
		Entry("a package without pkg_id", "darwin", "needs pkg_id", func(i *VendorItem) { i.URL = "https://vendor.test/Tool.pkg" }),
		Entry("a package with app", "darwin", "takes pkg_id, not app", func(i *VendorItem) { i.URL, i.PkgID = "https://vendor.test/Tool.pkg", "com.tool" }),
		Entry("an account_file for an application", "darwin", "account_file is a file in /var/tmp that a .pkg reads", func(i *VendorItem) { i.AccountFile = "/var/tmp/choice" }),
		Entry("an account_file in another folder", "darwin", "account_file is a file in /var/tmp", func(i *VendorItem) {
			i.URL, i.App, i.PkgID, i.AccountFile = "https://example.com/Tool.pkg", "", "com.tool.pkg", "/var/tmp/../../Users/ada/choice"
		}),
		Entry("an account_file without its key", "darwin", "account_file and account_key belong together", func(i *VendorItem) {
			i.URL, i.App, i.PkgID, i.AccountFile = "https://example.com/Tool.pkg", "", "com.tool.pkg", "/var/tmp/choice"
		}),
		Entry("an option as pkg_id", "darwin", "invalid pkg_id", func(i *VendorItem) { i.PkgID = "--volume" }),
		Entry("an installer without product", "windows", "needs product", func(i *VendorItem) { i.Product = "" }),
		Entry("quotation marks", "windows", "quotation marks", func(i *VendorItem) { i.InstallArgs = []string{`/D="x"`} }),
		Entry("a space for msiexec", "windows", "can't contain spaces", func(i *VendorItem) {
			i.URL, i.InstallArgs = "https://vendor.test/Tool.msi", []string{`INSTALLDIR=C:\Program Files\Tool`}
		}),
		Entry("accepting a license", "windows", "never accepts", func(i *VendorItem) { i.InstallArgs = []string{"--accept-license"} }),
		Entry("accepting a license in an upgrade", "windows", "never accepts", func(i *VendorItem) { i.UpgradeArgs = []string{"--accept-license"} }),
		Entry("accepting a license, as a property", "windows", "never accepts", func(i *VendorItem) { i.InstallArgs = []string{"ACCEPT_EULA=1"} }),
		Entry("accepting a license on removal", "windows", "never accepts", func(i *VendorItem) { i.UninstallArgs = []string{"/AcceptLicence"} }),
	)

	DescribeTable("compares versions by number", func(a, b string, order int, known bool) {
		got, ok := compareVersions(a, b)
		Expect(ok).To(Equal(known))
		Expect(got).To(Equal(order))
	},
		Entry("newer", "4.10.0", "4.9.9", 1, true),
		Entry("older", "4.103.0", "4.104", -1, true),
		Entry("trailing zeros", "4.103.0", "4.103.0.0", 0, true),
		Entry("a build number on one side", "4.103.0.249122", "4.103.0", 0, true),
		Entry("a build number on the other side", "4.103.0", "4.103.0.249122", 0, true),
		Entry("a build number and a short version", "2.0", "2.0.0.123", 0, true),
		Entry("newer with a build number", "4.103.0.249122", "4.101.0", 1, true),
		Entry("build numbers on both sides", "4.103.0.249122", "4.103.0.249000", 1, true),
		Entry("leading zeros", "2027.01", "2027.1", 0, true),
		Entry("only the text differs", "4.103-beta", "4.103", 0, false),
		Entry("the same text", "4.103 (249122)", "4.103 (249122)", 0, true),
		Entry("newer numbers before the text", "2.5.0-beta.2", "2.4.0", 1, true),
		Entry("the same text before the numbers", "go1.27.5", "go1.26.9", 1, true),
		Entry("another text before the numbers", "go1.27.5", "v1.26.9", 0, false),
		Entry("words", "beta", "4.103", 0, false),
		Entry("nothing", "", "4.103", 0, false),
	)

	It("reports each tenth of a download once", func() {
		var reported []int
		writer := &progressWriter{file: &bytes.Buffer{}, total: 100, report: func(percent int) { reported = append(reported, percent) }}
		for range 50 {
			_, err := writer.Write([]byte("ab"))
			Expect(err).NotTo(HaveOccurred())
		}
		Expect(reported).To(Equal([]int{10, 20, 30, 40, 50, 60, 70, 80, 90, 100}))
	})

	It("has nothing to do on another system", func() {
		_, err := send(newPlugin("linux", nil), sdk.CommandInstall, "", mac)
		Expect(err).To(MatchError(ContainSubstring("macOS and Windows")))
	})
})
