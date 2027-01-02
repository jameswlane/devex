package main

import (
	"context"
	"os"
	"path/filepath"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// Only the OS calls are fake. The SDK fetches and verifies a real signature.
type testInstaller struct {
	system
	installed bool
	opened    string
}

func (h *testInstaller) find(context.Context, VendorItem) (*installation, error) {
	if h.installed {
		return &installation{version: "1"}, nil
	}
	return nil, nil
}
func (h *testInstaller) ready(context.Context, VendorItem, *installation, sdk.OperationScope) error {
	return nil
}
func (h *testInstaller) scope(VendorItem, sdk.OperationScope) (sdk.OperationScope, string) {
	return sdk.ScopeUser, ""
}
func (h *testInstaller) open(_ context.Context, _ VendorItem, path, checksum string) (*artifact, error) {
	h.opened = path
	return &artifact{path: path, close: func() {}}, unchanged(path, checksum)
}
func (h *testInstaller) install(context.Context, VendorItem, *artifact, sdk.OperationScope) (bool, error) {
	h.installed = true
	return false, nil
}

var _ = Describe("Installer verification", func() {
	for _, ext := range []string{".dmg", ".pkg", ".exe", ".msi"} {
		Context(ext, func() {
			var site *vendorSite
			var host *testInstaller
			var plugin *vendorPlugin
			var item VendorItem
			BeforeEach(func() {
				sdktest.NewRecorder(GinkgoT())
				site = newVendorSite()
				item = VendorItem{ItemBase: sdk.ItemBase{ID: "tool"}, URL: "https://vendor.test/tool" + ext, Publisher: "ABCDE12345"}
				goos := "darwin"
				host = &testInstaller{system: macOS{}}
				switch ext {
				case ".dmg":
					item.App = "Tool.app"
				case ".pkg":
					item.PkgID = "org.example.tool"
				default:
					goos = "windows"
					host.system = windowsOS{}
					item.Product = "Tool"
					item.Publisher = "Tool Inc"
				}
				plugin = newPlugin(goos, host)
				site.publish(item.URL, "installer")
				item.Verification, site.files[item.URL+".sig"] = sdktest.SignArtifact(GinkgoT(), "installer", item.URL+".sig")
			})
			It("checks a detached signature before opening the download", func() {
				_, err := send(plugin, sdk.CommandInstall, "", item)
				Expect(err).NotTo(HaveOccurred())
				Expect(site.requested).To(Equal([]string{item.URL, item.Verification.SignatureURL}))
				Expect(host.installed).To(BeTrue())
				Expect(host.opened).NotTo(BeEmpty())
				Expect(host.opened).NotTo(BeAnExistingFile())
			})
			DescribeTable("rejects a bad download", func(missing bool, message string) {
				if missing {
					delete(site.files, item.Verification.SignatureURL)
				} else {
					site.files[item.URL] = "changed"
				}
				_, err := send(plugin, sdk.CommandInstall, "", item)
				Expect(err).To(MatchError(ContainSubstring(message)))
				Expect(host.opened).To(BeEmpty())
				Expect(host.installed).To(BeFalse())
				Expect(filepath.Glob(filepath.Join(os.TempDir(), "devex-vendor-*"))).To(BeEmpty())
			}, Entry("changed bytes", false, "signature verification failed"), Entry("missing signature", true, "signature unavailable"))
			It("previews both signatures without fetching the installer", func() {
				resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).DryRun(true).Item(item).Build())
				Expect(err).NotTo(HaveOccurred())
				Expect(resp.Results[0].Changes[0].Detail).To(HaveKeyWithValue("verification", And(ContainSubstring(item.Publisher), ContainSubstring("OpenPGP"))))
				Expect(site.requested).To(BeEmpty())
			})
		})
	}
})
