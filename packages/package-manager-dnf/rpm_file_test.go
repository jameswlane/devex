package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Requests that name an RPM file", func() {
	const treeURL = "https://example.com/t/tree-2.2.1-4.fc44.x86_64.rpm"
	var recorder *sdktest.Recorder
	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), "dnf", "rpm", "rpmkeys")
		recorder.Fallback("rpmkeys", sdktest.Response{Stdout: "tree.rpm: digests signatures OK"})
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
		resp, err := run(sdk.CommandEnsureInstalled, treeURL)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveExactElements(HaveField("Status", sdk.StatusAlreadyInstalled)))
		Expect(recorder.Calls("dnf")).To(BeEmpty())
		recorder.Script("rpm", []string{"-q", "--", "tree-2.2.1-4.fc44.x86_64"}, sdktest.Response{ExitCode: 1})
		_, err = run(sdk.CommandEnsureInstalled, treeURL)
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("rpmkeys")).To(HaveLen(1))
		file := recorder.Calls("rpmkeys")[0].Args[1]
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

var _ = DescribeTable("Rejecting direct RPMs before elevation", func(command string) {
	recorder := sdktest.NewRecorder(GinkgoT(), "dnf", "rpm", "rpmkeys")
	path := filepath.Join(GinkgoT().TempDir(), "unsigned.rpm")
	Expect(os.WriteFile(path, []byte("\xed\xab\xee\xdbfixture"), 0o600)).To(Succeed())
	recorder.Fallback("rpmkeys", sdktest.Response{Stdout: "unsigned.rpm: digests OK"})
	req := sdktest.NewRequest(command).Item(sdk.PackagesItem{ID: "tool", Packages: []string{"git", path}}).Build()
	_, err := sdktest.RunProvider(context.Background(), NewDnfPlugin(), req)
	Expect(err).To(MatchError(ContainSubstring("trusted RPM signature")))
	Expect(recorder.Calls("sudo")).To(BeEmpty())
	Expect(recorder.Calls("dnf")).To(BeEmpty())
}, Entry("install", sdk.CommandInstall), Entry("upgrade", sdk.CommandUpgrade))

var _ = Describe("Direct RPM metadata", func() {
	It("checks the catalog URL instead of installing the package name", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "dnf", "rpm", "rpmkeys")
		const source = "https://vendor.test/tool.rpm"
		sdktest.Artifacts{source: "changed"}.Serve(GinkgoT())
		req := sdktest.NewRequest(sdk.CommandInstall).Item(map[string]any{"id": "tool", "packages": []string{"tool"}, "url": source, "verification": sdk.ArtifactVerification{SHA256: strings.Repeat("0", 64)}}).Build()
		_, err := sdktest.RunProvider(context.Background(), NewDnfPlugin(), req)
		Expect(err).To(MatchError(ContainSubstring("checksum mismatch")))
		Expect(recorder.Calls("sudo")).To(BeEmpty())
		Expect(recorder.Calls("rpmkeys")).To(BeEmpty())
	})
})
