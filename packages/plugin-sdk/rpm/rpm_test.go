package rpm_test

import (
	"context"
	"testing"

	"github.com/jameswlane/devex/packages/plugin-sdk/rpm"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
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
	Entry("a URL with an RPM only in the query", "https://example.com/latest?path=/other-1-2.noarch.rpm", "https://example.com/latest?path=/other-1-2.noarch.rpm", true),
	Entry("a URL without a file name", "https://example.com/latest", "https://example.com/latest", true),
	Entry("an option", "--nogpgcheck.rpm", "--nogpgcheck.rpm", false),
)

var _ = DescribeTable("Repository of an installed package", func(info, issue string, declared ...string) {
	issues := rpm.RepositoryIssues("git", info, declared...)
	if issue == "" {
		Expect(issues).To(BeEmpty())
		return
	}
	Expect(issues).To(ConsistOf(ContainSubstring(issue)))
},
	Entry("official", "From repo : appstream\nSummary : epel tools\n", ""),
	Entry("EPEL", "From repository : epel\n", "EPEL"),
	Entry("another one", "From repo : copr:user:fedora\n", "non-official"),
	Entry("a declared repository", "From repo : epel\n", "", "epel"),
	Entry("a look-alike", "From repo : epel-next\n", "EPEL", "epel"),
	Entry("only available", "Repository : copr:user:fedora\n", ""),
)

var _ = DescribeTable("A failed info command", func(stderr string, answer bool) {
	recorder := sdktest.NewRecorder(GinkgoT(), "dnf")
	recorder.Script("dnf", []string{"--cacheonly", "info", "git"}, sdktest.Response{ExitCode: 1, Stderr: stderr})
	issues, err := rpm.RepositoryStatus(context.Background(), "git", "dnf", []string{"--cacheonly"}, "")
	if answer {
		Expect(err).NotTo(HaveOccurred())
		Expect(issues).To(HaveExactElements("Package git is not installed and not in an enabled repository"))
		return
	}
	Expect(err).To(HaveOccurred())
	Expect(issues).To(BeEmpty())
},
	Entry("DNF 4 and YUM find no such package", "Error: No matching Packages to list\n", true),
	Entry("DNF 5 finds no such package", "Updating and loading repositories:\nRepositories loaded.\nNo matches found.\n", true),
	Entry("DNF 4 has no metadata", "Error: Cache-only enabled but no cache for 'baseos'\n", false),
	Entry("DNF 5 has no metadata", "Updating and loading repositories:\nCache-only enabled but no cache for repository \"fedora\"\n", false),
	Entry("a repository failed, so the package may be in it", "Errors during downloading metadata for repository 'epel':\nError: No matching Packages to list\n", false),
)

var _ = It("lists dependents from the RPM database", func() {
	recorder := sdktest.NewRecorder(GinkgoT(), "rpm")
	args := []string{"-q", "--whatrequires", "git", "--qf", `%{NAME}\n`}
	recorder.Script("rpm", args, sdktest.Response{Stdout: "tool\ntool\nother\n"})
	Expect(rpm.Dependents(context.Background(), "git", nil)).To(Equal([]string{"tool", "other"}))
	recorder.Script("rpm", args, sdktest.Response{ExitCode: 1, Stdout: "no package requires git\n"})
	Expect(rpm.Dependents(context.Background(), "git", nil)).To(BeEmpty())
})
