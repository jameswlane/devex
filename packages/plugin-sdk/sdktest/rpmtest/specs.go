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
	ginkgo.DescribeTable("redacts removal changes and progress", func(dry bool) {
		rec := sdktest.NewRecorder(ginkgo.GinkgoT(), backend, "rpm")
		rec.Fallback(backend, sdktest.Response{Stdout: "tool-1-1.x86_64\n"})
		source := privateURL("/tool-1-1.x86_64.rpm")
		req := sdktest.NewRequest(sdk.CommandUninstall).DryRun(dry).Item(sdk.PackagesItem{ID: source}).Build()
		resp, err := sdktest.RunProvider(context.Background(), plugin(), req)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		shown := sdk.ShownURL(source)
		gomega.Expect(resp.Results[0].Changes[0].Name).To(gomega.Equal(shown))
		if !dry {
			gomega.Expect(resp.Progress).To(gomega.HaveExactElements(gomega.HaveField("Message", "Removing packages: "+shown)))
			gomega.Expect(rec.Calls(backend)).To(gomega.ContainElement(gomega.HaveField("Args", []string{"remove", "--assumeyes", "tool-1-1.x86_64"})))
		}
	}, ginkgo.Entry("dry run", true), ginkgo.Entry("real removal", false))
	ginkgo.DescribeTable("names the packages of a failed command", func(command, native string) {
		rec := sdktest.NewRecorder(ginkgo.GinkgoT(), backend, "rpm")
		rec.Fallback(backend, sdktest.Response{Stdout: "tool-1-1.x86_64\n"})
		rec.Script(backend, []string{native, "--assumeyes", "first-tool", "second-tool"}, sdktest.Response{ExitCode: 1})
		req := sdktest.NewRequest(command).Item(sdk.PackagesItem{ID: "My App", Packages: []string{"first-tool", "second-tool"}}).Build()
		_, err := sdktest.RunProvider(context.Background(), plugin(), req)
		gomega.Expect(err).To(gomega.MatchError(gomega.ContainSubstring(native + " first-tool, second-tool: exit status 1")))
		gomega.Expect(sdk.ExitStatus(err)).To(gomega.Equal(1))
	}, ginkgo.Entry("install", sdk.CommandInstall, "install"), ginkgo.Entry("upgrade", sdk.CommandUpgrade, "upgrade"), ginkgo.Entry("uninstall", sdk.CommandUninstall, "remove"))
	ginkgo.DescribeTable("redacts errors for unnamed downloads", func(command string) {
		rec := sdktest.NewRecorder(ginkgo.GinkgoT(), backend, "rpm")
		source := privateURL("/tool.rpm")
		req := sdktest.NewRequest(command).Item(sdk.PackagesItem{ID: source}).Build()
		_, err := sdktest.RunProvider(context.Background(), plugin(), req)
		gomega.Expect(err).To(gomega.MatchError(gomega.And(gomega.ContainSubstring(sdk.ShownURL(source)), gomega.Not(gomega.ContainSubstring("private")), gomega.Not(gomega.ContainSubstring("password")))))
		gomega.Expect(rec.Calls(backend)).To(gomega.BeEmpty())
	}, ginkgo.Entry("uninstall", sdk.CommandUninstall), ginkgo.Entry("repository status", sdk.CommandRepositoryStatus))
	ginkgo.It("redacts repository status IDs", func() {
		sdktest.NewRecorder(ginkgo.GinkgoT(), backend)
		source := privateURL("/tool-1-1.x86_64.rpm")
		req := sdktest.NewRequest(sdk.CommandRepositoryStatus).Item(sdk.PackagesItem{ID: source}).Build()
		resp, err := sdktest.RunProvider(context.Background(), plugin(), req)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		gomega.Expect(resp.Results[0].Item).To(gomega.Equal(sdk.ShownURL(source)))
	})
	ginkgo.It("redacts search terms and result IDs", func() {
		rec := sdktest.NewRecorder(ginkgo.GinkgoT(), backend)
		source := privateURL("/tool.rpm")
		req := sdktest.NewRequest("search").Item(sdk.PackagesItem{ID: source}).Build()
		resp, err := sdktest.RunProvider(context.Background(), plugin(), req)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		gomega.Expect(resp.Results[0].Item).To(gomega.Equal(sdk.ShownURL(source)))
		gomega.Expect(rec.Calls(backend)).To(gomega.ContainElement(gomega.HaveField("Args", []string{"search", sdk.ShownURL(source)})))
	})
	ginkgo.It("redacts repository previews and dry runs", func() {
		const source = "https://vendor.test/package.repo?token=private"
		req := sdktest.NewRequest("add-repository").DryRun(true).Item(map[string]string{"url": source}).Build()
		desc, err := sdktest.DescribeProvider(context.Background(), plugin(), req)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		gomega.Expect(desc.Actions[0].Target).To(gomega.Equal(sdk.ShownURL(source)))
		gomega.Expect(desc.Actions[0].Detail).NotTo(gomega.ContainSubstring("private"))
		resp, err := sdktest.RunProvider(context.Background(), plugin(), req)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		gomega.Expect(resp.Results[0].Item).To(gomega.Equal(sdk.ShownURL(source)))
	})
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

func privateURL(path string) string {
	return (&url.URL{Scheme: "https", User: url.UserPassword("user", "password"), Host: "vendor.test", Path: path, RawQuery: "token=private"}).String()
}

// ResultIDs covers both structured items and bare operands.
func ResultIDs(plugin func() sdk.RequestHandler) {
	source := privateURL("/tool.rpm")
	ginkgo.DescribeTable("redacts RPM descriptions", func(command string) {
		checks := sdk.ArtifactVerification{ChecksumURL: privateURL("/checksums"), SignatureURL: privateURL("/tool.sig")}
		req := sdktest.NewRequest(command).Item(map[string]any{"packages": []string{source}, "verification": checks}).Build()
		desc, err := sdktest.DescribeProvider(context.Background(), plugin(), req)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		gomega.Expect(desc.Actions[0].Target).To(gomega.Equal(sdk.ShownURL(source)))
		gomega.Expect(desc.Actions[0].Detail).To(gomega.ContainSubstring(sdk.ShownURL(source)))
		gomega.Expect(desc.Actions[0].Detail).NotTo(gomega.ContainSubstring("private"))
		if command != sdk.CommandUninstall {
			gomega.Expect(desc.Downloads[0].URL).To(gomega.Equal(sdk.ShownURL(source)))
			gomega.Expect(desc.Downloads[0].Verification.ChecksumURL).To(gomega.Equal(sdk.ShownURL(checks.ChecksumURL)))
			gomega.Expect(desc.Downloads[0].Verification.SignatureURL).To(gomega.Equal(sdk.ShownURL(checks.SignatureURL)))
		}
	}, ginkgo.Entry("install", sdk.CommandInstall), ginkgo.Entry("uninstall", sdk.CommandUninstall))
	ginkgo.DescribeTable("redacts result IDs", func(item map[string]any) {
		req := sdktest.NewRequest(sdk.CommandInstall).DryRun(true).Item(item).Build()
		resp, err := sdktest.RunProvider(context.Background(), plugin(), req)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		gomega.Expect(resp.Results[0].Item).To(gomega.Equal("https://vendor.test/tool.rpm"))
	}, ginkgo.Entry("id", map[string]any{"id": source}), ginkgo.Entry("url", map[string]any{"url": source}), ginkgo.Entry("packages", map[string]any{"packages": []string{source}}))
}
