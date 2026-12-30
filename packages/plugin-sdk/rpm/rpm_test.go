package rpm_test

import (
	"testing"

	"github.com/jameswlane/devex/packages/plugin-sdk/rpm"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestRPM(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "RPM Suite")
}

var _ = DescribeTable("RPM files", func(request, name string, isFile bool) {
	Expect(rpm.PackageOf(request)).To(Equal(name))
	Expect(rpm.IsFile(request)).To(Equal(isFile))
},
	Entry("a package", "git", "git", false),
	Entry("a version", "git-2.47.3-1.el9.x86_64", "git-2.47.3-1.el9.x86_64", false),
	Entry("a URL", "https://example.com/p/git-2.47.3-1.el9.x86_64.rpm", "git-2.47.3-1.el9.x86_64", true),
	Entry("an encoded URL with a query", "https://example.com/gcc-c%2B%2B-15.1-1.fc44.x86_64.rpm?raw=1", "gcc-c++-15.1-1.fc44.x86_64", true),
	Entry("a path", "./time-1.9-18.el9.x86_64.rpm", "time-1.9-18.el9.x86_64", true),
	Entry("a URL without the package's version", "https://example.com/tool_x86_64.rpm", "https://example.com/tool_x86_64.rpm", true),
	Entry("a URL without a file name", "https://example.com/latest", "https://example.com/latest", true),
	Entry("an option", "--nogpgcheck.rpm", "--nogpgcheck.rpm", false),
)

var _ = DescribeTable("Repository of an installed package", func(info, issue string) {
	issues := rpm.RepositoryIssues("git", info)
	if issue == "" {
		Expect(issues).To(BeEmpty())
		return
	}
	Expect(issues).To(ConsistOf(ContainSubstring(issue)))
},
	Entry("official", "From repo : appstream\nSummary : epel tools\n", ""),
	Entry("EPEL", "From repository : epel\n", "EPEL"),
	Entry("another one", "From repo : copr:user:fedora\n", "non-official"),
	Entry("only available", "Repository : copr:user:fedora\n", ""),
)
