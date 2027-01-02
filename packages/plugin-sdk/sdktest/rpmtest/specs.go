// Package rpmtest checks the shared DNF and YUM direct RPM contract.
package rpmtest

import (
	"context"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/onsi/ginkgo/v2"
	"github.com/onsi/gomega"
)

func Specs(backend string, plugin func() sdk.RequestHandler) {
	ResultIDs(plugin)
	ginkgo.DescribeTable("Rejecting direct RPMs before elevation", func(command string) {
		recorder := sdktest.NewRecorder(ginkgo.GinkgoT(), backend, "rpm", "rpmkeys")
		path := filepath.Join(ginkgo.GinkgoT().TempDir(), "unsigned.rpm")
		gomega.Expect(os.WriteFile(path, []byte("\xed\xab\xee\xdbfixture"), 0o600)).To(gomega.Succeed())
		recorder.Fallback("rpmkeys", sdktest.Response{Stdout: "./package.rpm:\n    Header SHA256 digest: OK"})
		req := sdktest.NewRequest(command).Item(sdk.PackagesItem{ID: "tool", Packages: []string{"git", path}}).Build()
		_, err := sdktest.RunProvider(context.Background(), plugin(), req)
		gomega.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("trusted RPM signature")))
		gomega.Expect(recorder.Calls("sudo")).To(gomega.BeEmpty())
		gomega.Expect(recorder.Calls(backend)).To(gomega.BeEmpty())
	}, ginkgo.Entry("install", sdk.CommandInstall), ginkgo.Entry("upgrade", sdk.CommandUpgrade))

	ginkgo.Describe("Direct RPM metadata", func() {
		ginkgo.It("checks the catalog URL instead of installing the package name", func() {
			recorder := sdktest.NewRecorder(ginkgo.GinkgoT(), backend, "rpm", "rpmkeys")
			const source = "https://vendor.test/tool.rpm"
			sdktest.Artifacts{source: "changed"}.Serve(ginkgo.GinkgoT())
			req := sdktest.NewRequest(sdk.CommandInstall).Item(map[string]any{"id": "tool", "packages": []string{"tool"}, "url": source, "verification": sdk.ArtifactVerification{SHA256: strings.Repeat("0", 64)}}).Build()
			_, err := sdktest.RunProvider(context.Background(), plugin(), req)
			gomega.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("checksum mismatch")))
			gomega.Expect(recorder.Calls("sudo")).To(gomega.BeEmpty())
			gomega.Expect(recorder.Calls("rpmkeys")).To(gomega.BeEmpty())
		})
	})

	ginkgo.Describe("RPM download names", func() {
		const source = "https://vendor.test/latest"
		ginkgo.It("checks the named package offline without downloading again", func() {
			recorder := sdktest.NewRecorder(ginkgo.GinkgoT(), backend, "rpm")
			req := sdktest.NewRequest(sdk.CommandEnsureInstalled).Item(map[string]any{"id": "catalog-id", "packages": []string{"tool"}, "url": source}).Build()
			req.Options.Offline = true
			resp, err := sdktest.RunProvider(context.Background(), plugin(), req)
			gomega.Expect(err).NotTo(gomega.HaveOccurred())
			gomega.Expect(resp.Results[0].Status).To(gomega.Equal(sdk.StatusAlreadyInstalled))
			gomega.Expect(recorder.Calls("rpm")).To(gomega.HaveExactElements(gomega.HaveField("Args", []string{"-q", "--", "tool"})))
			gomega.Expect(recorder.Calls(backend)).To(gomega.BeEmpty())
		})
		ginkgo.DescribeTable("rejects ambiguous package lists", func(command string) {
			sdktest.NewRecorder(ginkgo.GinkgoT(), backend, "rpm")
			req := sdktest.NewRequest(command).DryRun(true).Item(map[string]any{"packages": []string{"one", "two"}, "url": source}).Build()
			_, err := sdktest.RunProvider(context.Background(), plugin(), req)
			gomega.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("at most one package")))
		}, ginkgo.Entry("install", sdk.CommandInstall), ginkgo.Entry("ensure", sdk.CommandEnsureInstalled), ginkgo.Entry("upgrade", sdk.CommandUpgrade))
	})
}

// ResultIDs covers both structured items and bare operands.
func ResultIDs(plugin func() sdk.RequestHandler) {
	source := (&url.URL{Scheme: "https", User: url.UserPassword("user", "password"), Host: "vendor.test", Path: "/tool.rpm", RawQuery: "token=private"}).String()
	ginkgo.DescribeTable("redacts result IDs", func(item map[string]any) {
		req := sdktest.NewRequest(sdk.CommandInstall).DryRun(true).Item(item).Build()
		resp, err := sdktest.RunProvider(context.Background(), plugin(), req)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		gomega.Expect(resp.Results[0].Item).To(gomega.Equal("https://vendor.test/tool.rpm"))
	}, ginkgo.Entry("id", map[string]any{"id": source}), ginkgo.Entry("url", map[string]any{"url": source}), ginkgo.Entry("packages", map[string]any{"packages": []string{source}}))
}
