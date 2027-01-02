package main

import (
	"context"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/rpmtest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Requests that name an RPM file", func() {
	const treeURL = "https://example.com/t/tree-2.2.1-4.fc44.x86_64.rpm"
	var recorder *sdktest.Recorder
	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), "dnf", "rpm", "rpmkeys")
		recorder.Fallback("rpmkeys", sdktest.Response{Stdout: "./package.rpm:\n    Header V4 RSA/SHA256 Signature, key ID e6420c42: OK"})
		sdktest.Artifacts{treeURL: "\xed\xab\xee\xdbfixture"}.Serve(GinkgoT())
	})
	run := func(command, file string) (sdk.Response, error) {
		return sdktest.RunProvider(context.Background(), NewDnfPlugin(), sdktest.NewRequest(command).Item(sdk.PackagesItem{ID: "app", Packages: []string{file}}).Build())
	}

	DescribeTable("asks rpm for the package that the file name gives", func(file, name string) {
		query := []string{"-q", "--", name}
		resp, err := run(sdk.CommandIsInstalled, file)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveExactElements(HaveField("Status", sdk.StatusInstalled)))
		recorder.Script("rpm", query, sdktest.Response{ExitCode: 1})
		resp, err = run(sdk.CommandIsInstalled, file)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveExactElements(HaveField("Status", sdk.StatusNotInstalled)))
		Expect(recorder.Calls("rpm")).To(HaveEach(sdktest.Call{Args: query}))
	},
		Entry("URL", treeURL, "tree-2.2.1-4.fc44.x86_64"),
		Entry("encoded URL with a query", "https://example.com/gcc-c%2B%2B-15.1-1.fc44.x86_64.rpm?raw=1", "gcc-c++-15.1-1.fc44.x86_64"),
		Entry("local file", "/srv/tree-2.2.1-4.fc44.x86_64.rpm", "tree-2.2.1-4.fc44.x86_64"),
		Entry("local file with another name, which rpm reads", "/srv/tool.rpm", "/srv/tool.rpm"),
	)

	It("does not let rpm download a file to find its package", func() {
		resp, err := run(sdk.CommandIsInstalled, "https://example.com/tool.rpm")
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveExactElements(HaveField("Status", sdk.StatusNotInstalled)))
		Expect(recorder.Calls("rpm")).To(BeEmpty())
	})

	It("installs a missing file and skips one that is installed", func() {
		checkedPath := rpmtest.TrackCheckedPath()
		resp, err := run(sdk.CommandEnsureInstalled, treeURL)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveExactElements(HaveField("Status", sdk.StatusAlreadyInstalled)))
		Expect(recorder.Calls("dnf")).To(BeEmpty())
		recorder.Script("rpm", []string{"-q", "--", "tree-2.2.1-4.fc44.x86_64"}, sdktest.Response{ExitCode: 1})
		_, err = run(sdk.CommandEnsureInstalled, treeURL)
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("rpmkeys")).To(HaveLen(1))
		file := checkedPath()
		Expect(file).NotTo(Equal(treeURL))
		Expect(file).NotTo(BeAnExistingFile())
		Expect(recorder.Calls("dnf")).To(ContainElement(sdktest.Call{Args: []string{"install", "--assumeyes", file}, ElevationRequested: true}))
	})

	It("removes the package that the file name gives", func() {
		recorder.Script("dnf", []string{"repoquery", "--installed", "--quiet", "--cacheonly", "tree-2.2.1-4.fc44.x86_64"}, sdktest.Response{Stdout: "tree-0:2.2.1-4.fc44.x86_64\n"})
		_, err := run(sdk.CommandUninstall, treeURL)
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("dnf")).To(ContainElement(sdktest.Call{Args: []string{"remove", "--assumeyes", "tree-2.2.1-4.fc44.x86_64"}, ElevationRequested: true}))
	})
})

var _ = Describe("Direct RPMs", func() {
	rpmtest.Specs("dnf", func() sdk.RequestHandler { return NewDnfPlugin() })

	It("refuses to check the source of a web address, which RPM would download", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "dnf", "rpm")
		_, err := repositoryStatus(context.Background(), nil, "https://user:pass@example.com/tool.rpm", DnfItem{}, DnfSettings{})
		Expect(err).To(MatchError(And(ContainSubstring("use the package name"), Not(ContainSubstring("pass")))))
		Expect(recorder.Calls("dnf")).To(BeEmpty())
		Expect(recorder.Calls("rpm")).To(BeEmpty())
	})
})
