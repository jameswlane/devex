package main_test

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	main "github.com/jameswlane/devex/packages/package-manager-apt"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

var _ = Describe("is-installed result", func() {
	var recorder *sdktest.Recorder

	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), "apt", "dpkg-query")
	})

	query := []string{"-W", "-f=${Status}\t${Version}\n", "example"}
	req := sdktest.NewRequest(sdk.CommandIsInstalled).
		Item(sdk.PackagesItem{ID: "example", Packages: []string{"example"}}).
		Build()

	DescribeTable("distinguishes an installed package from residual dpkg state", func(status string, installed bool) {
		recorder.Script("dpkg-query", query, sdktest.Response{Stdout: status + "\t1.2.3\n"})
		resp, err := sdktest.RunProvider(context.Background(), main.NewAPTPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		result := resp.Results[0]
		if installed {
			Expect(result.Status).To(Equal(sdk.StatusInstalled))
			Expect(result.Version).To(Equal("1.2.3"))
		} else {
			Expect(result.Status).To(Equal(sdk.StatusNotInstalled))
			Expect(result.Version).To(BeEmpty())
			Expect(result.Data).To(MatchJSON(`{"residual":true}`))
		}
	}, Entry("held", "hold ok installed", true), Entry("residual state", "deinstall ok config-files", false), Entry("partial", "install ok half-installed", false), Entry("reinstall required", "install reinstreq installed", false))
	It("reports installed when dpkg reports the package installed", func() {
		recorder.Script("dpkg-query", query, sdktest.Response{Stdout: "install ok installed"})
		resp, err := sdktest.RunProvider(context.Background(), main.NewAPTPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(Equal([]sdk.Result{{Item: "example", Status: sdk.StatusInstalled}}))
		Expect(resp.MissingItems()).To(BeEmpty())
	})

	It("reads one record per architecture and reports the installed version", func() {
		recorder.Script("dpkg-query", query, sdktest.Response{Stdout: "deinstall ok config-files\t1.2.2\ninstall ok installed\t1.2.3\n"})
		resp, err := sdktest.RunProvider(context.Background(), main.NewAPTPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(Equal([]sdk.Result{{Item: "example", Status: sdk.StatusInstalled, Version: "1.2.3"}}))
	})

	It("reports dpkg-query's not-found exit status 1 as not_installed with exit 0", func() {
		recorder.Script("dpkg-query", query, sdktest.Response{ExitCode: 1, Stderr: "dpkg-query: no packages found matching example\n"})
		resp, err := sdktest.RunProvider(context.Background(), main.NewAPTPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(Equal([]sdk.Result{{Item: "example", Status: sdk.StatusNotInstalled}}))
		Expect(resp.MissingItems()).To(Equal([]string{"example"}))
	})

	It("returns a failed query as an error, not as absence", func() {
		recorder.Script("dpkg-query", query, sdktest.Response{ExitCode: 2, Stderr: "dpkg-query: error: database locked\n"})
		resp, err := sdktest.RunProvider(context.Background(), main.NewAPTPlugin(), req)
		Expect(err).To(MatchError(ContainSubstring("dpkg-query failed for example")))
		Expect(resp.MissingItems()).To(BeEmpty())
	})

	// bc on Ubuntu 24.04. APT installs name=version, name/release and name:arch.
	DescribeTable("compares a requested version with the installed one", func(request, name string, status sdk.ResultStatus) {
		recorder.Script("dpkg-query", []string{"-W", "-f=${Status}\t${Version}\n", name}, sdktest.Response{Stdout: "install ok installed\t1.07.1-3ubuntu4\n"})
		recorder.Fallback("dpkg-query", sdktest.Response{ExitCode: 1, Stderr: "dpkg-query: no packages found matching " + request + "\n"})
		req := sdktest.NewRequest(sdk.CommandIsInstalled).Item(sdk.PackagesItem{ID: "bc", Packages: []string{request}}).Build()
		resp, err := sdktest.RunProvider(context.Background(), main.NewAPTPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(1))
		Expect(resp.Results[0].Status).To(Equal(status))
	},
		Entry("the installed version", "bc=1.07.1-3ubuntu4", "bc", sdk.StatusInstalled),
		Entry("another version", "bc=1.07.1-3", "bc", sdk.StatusNotInstalled),
		Entry("a release", "bc/noble", "bc", sdk.StatusInstalled),
		Entry("an architecture", "bc:amd64", "bc:amd64", sdk.StatusInstalled),
		Entry("an architecture and a version", "bc:amd64=1.07.1-3ubuntu4", "bc:amd64", sdk.StatusInstalled),
	)
})
