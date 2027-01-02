package main

import (
	"context"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Version relations", func() {
	const evrFormat = `%{EPOCHNUM}:%{VERSION}-%{RELEASE}\n`

	var recorder *sdktest.Recorder

	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), "yum", "rpm")
	})

	run := func(command, pkg string) (sdk.Response, error) {
		req := sdktest.NewRequest(command).Item(sdk.PackagesItem{ID: pkg, Packages: []string{pkg}}).Build()
		return sdktest.RunProvider(context.Background(), NewYumPlugin(), req)
	}
	installed := func(name, evr string) {
		recorder.Script("rpm", []string{"-q", "--queryformat", evrFormat, "--", name}, sdktest.Response{Stdout: evr + "\n"})
	}
	// compares scripts the answer RPM gives for two versions and two releases.
	compares := func(version, wanted, release, wantedRelease, answer string) {
		recorder.Script("rpm", []string{"--eval", `%{lua:print(rpm.vercmp("` + version + `","` + wanted + `").." "..rpm.vercmp("` + release + `","` + wantedRelease + `"))}`}, sdktest.Response{Stdout: answer + "\n"})
	}

	// The versions and the verdicts are those of tree and bind-license on CentOS 7.
	DescribeTable("compares the installed version", func(pkg, name, evr string, script []string, satisfied bool) {
		installed(name, evr)
		if script != nil {
			compares(script[0], script[1], script[2], script[3], script[4])
		}
		resp, err := run(sdk.CommandIsInstalled, pkg)
		Expect(err).NotTo(HaveOccurred())
		status := sdk.StatusNotInstalled
		if satisfied {
			status = sdk.StatusInstalled
		}
		Expect(resp.Results).To(HaveLen(1))
		Expect(resp.Results[0].Status).To(Equal(status))
	},
		Entry("newer than the minimum", "tree>=1.0", "tree", "0:1.6.0-10.el7", []string{"1.6.0", "1.0", "10.el7", "10.el7", "1 0"}, true),
		Entry("older than the minimum", "tree>=2.0", "tree", "0:1.6.0-10.el7", []string{"1.6.0", "2.0", "10.el7", "10.el7", "-1 0"}, false),
		Entry("equal without a release", "tree=1.6.0", "tree", "0:1.6.0-10.el7", []string{"1.6.0", "1.6.0", "10.el7", "10.el7", "0 0"}, true),
		Entry("not greater than its own version", "tree>1.6.0", "tree", "0:1.6.0-10.el7", []string{"1.6.0", "1.6.0", "10.el7", "10.el7", "0 0"}, false),
		Entry("an installed epoch is above none", "bind-license>=10.0", "bind-license", "32:9.11.4-26.P2.el7_9.16", nil, true),
		Entry("the same epoch compares versions", "bind-license>=32:10.0", "bind-license", "32:9.11.4-26.P2.el7_9.16", []string{"9.11.4", "10.0", "26.P2.el7_9.16", "26.P2.el7_9.16", "-1 0"}, false),
	)

	It("reports a relation on a missing package as not installed", func() {
		recorder.Script("rpm", []string{"-q", "--queryformat", evrFormat, "--", "nosuch"}, sdktest.Response{ExitCode: 1, Stdout: "package nosuch is not installed\n"})
		resp, err := run(sdk.CommandIsInstalled, "nosuch>=1.0")
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusNotInstalled))
	})

	It("returns a failed comparison as an error, not as absence", func() {
		installed("tree", "0:1.8.0-10.el9")
		recorder.Fallback("rpm", sdktest.Response{ExitCode: 1, Stderr: "error: lua script failed\n"})
		_, err := run(sdk.CommandIsInstalled, "tree>=1.0")
		Expect(err).To(MatchError(ContainSubstring("compare RPM versions")))
	})

	It("rejects an unsafe version before running rpm", func() {
		_, err := run(sdk.CommandIsInstalled, `tree>=1.0")..os.execute("id`)
		Expect(err).To(MatchError(ContainSubstring("invalid RPM package name")))
		Expect(recorder.Calls("rpm")).To(BeEmpty())
	})

	It("skips the install when the installed version is new enough", func() {
		installed("tree", "0:1.8.0-10.el9")
		compares("1.8.0", "1.0", "10.el9", "10.el9", "1 0")
		resp, err := run(sdk.CommandEnsureInstalled, "tree>=1.0")
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusAlreadyInstalled))
		Expect(recorder.Calls("yum")).To(BeEmpty())
	})

	DescribeTable("passes the relation to the install as one argument with spaces", func(pkg, spec string) {
		resp, err := run(sdk.CommandInstall, pkg)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
		Expect(recorder.Calls("yum")).To(ContainElement(And(
			HaveField("Args", ContainElements("install", spec)),
			HaveField("ElevationRequested", true),
		)))
	},
		Entry("without spaces", "tree>=1.0", "tree >= 1.0"),
		Entry("with spaces", "tree >= 1.0", "tree >= 1.0"),
		Entry("with ==", "tree==1.8.0", "tree = 1.8.0"),
	)

	It("removes the package by name, because DNF 5 ignores a relation and exits 0", func() {
		installed("tree", "0:2.2.1-4.fc44")
		compares("2.2.1", "1.0", "4.fc44", "4.fc44", "1 0")
		_, err := run(sdk.CommandUninstall, "tree>=1.0")
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("yum")).To(Equal([]sdktest.Call{{Args: []string{"remove", "--assumeyes", "tree"}, ElevationRequested: true}}))
	})

	It("does not remove a package whose version does not match", func() {
		installed("tree", "0:1.8.0-10.el9")
		compares("1.8.0", "2.0", "10.el9", "10.el9", "-1 0")
		_, err := run(sdk.CommandUninstall, "tree>=2.0")
		Expect(err).To(MatchError(ContainSubstring("no installed package matches")))
		Expect(recorder.Calls("yum")).To(BeEmpty())
	})

	It("asks for the repository of the bare name", func() {
		_, err := run(sdk.CommandRepositoryStatus, "tree>=1.0")
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("yum")).To(ContainElement(HaveField("Args", []string{"--cacheonly", "info", "tree"})))
	})
})
