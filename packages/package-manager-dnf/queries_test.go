package main

import (
	"context"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Provider package queries", func() {
	DescribeTable("checks the declared DNF repository against each installed architecture (#1778)", func(origin, expected string) {
		recorder := sdktest.NewRecorder(GinkgoT(), "dnf")
		recorder.Script("dnf", []string{"--cacheonly", "info", "docker-ce"}, sdktest.Response{Stdout: "From repository : docker-ce-stable\nFrom repository : " + origin + "\n"})
		req := sdktest.NewRequest(sdk.CommandRepositoryStatus).Item(map[string]string{"id": "docker-ce>=27", "repo_id": "docker-ce-stable"}).Build()
		resp, err := sdktest.RunProvider(context.Background(), NewDnfPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(resp.Results[0].Data)).To(ContainSubstring(expected))
	},
		Entry("the same ID", "docker-ce-stable", "[]"),
		Entry("a longer ID", "docker-ce-stable-test", "non-official"),
		Entry("a different case", "Docker-ce-stable", "non-official"),
	)
	It("honors a repository configured in the DNF settings (#1778)", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "dnf")
		recorder.Script("dnf", []string{"--cacheonly", "info", "git"}, sdktest.Response{Stdout: "From repo : team\n"})
		req := sdktest.NewRequest(sdk.CommandRepositoryStatus).Settings(DnfSettings{RepoID: "team"}).Item(sdk.PackagesItem{ID: "git"}).Build()
		resp, err := sdktest.RunProvider(context.Background(), NewDnfPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Data).To(MatchJSON("[]"))
	})
	It("rejects option-like package IDs before invoking a native tool", func() {
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())
		plugin := NewDnfPlugin()
		for _, command := range []string{sdk.CommandRepositoryStatus, sdk.CommandSecurityUpdates, sdk.CommandPackageInfo, sdk.CommandDependents, sdk.CommandAutoremove} {
			Expect(plugin.Info().HasCommand(command)).To(BeTrue())
			req := sdktest.NewRequest(command).Item(sdk.PackagesItem{ID: "--help", Packages: []string{"--help"}}).Build()
			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).To(HaveOccurred())
		}
	})
	It("returns native findings without elevation", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "dnf")
		args := []string{"repoquery", "--installed", "--whatrequires", "git", "--queryformat", `%{name}\n`}
		recorder.Script("dnf", args, sdktest.Response{Stdout: "tool\ntool\nother\n"})
		req := sdktest.NewRequest(sdk.CommandDependents).Item(sdk.PackagesItem{ID: "git", Packages: []string{"git"}}).Build()
		resp, err := sdktest.RunProvider(context.Background(), NewDnfPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		result, ok := resp.ResultFor("git")
		Expect(ok).To(BeTrue())
		Expect(string(result.Data)).To(MatchJSON(`["tool","other"]`))
		Expect(recorder.Calls("dnf")).To(Equal([]sdktest.Call{{Args: args}}))
	})
	It("asks rpm for unversioned names when the native query fails", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "dnf", "rpm")
		recorder.Fallback("dnf", sdktest.Response{ExitCode: 1})
		args := []string{"-q", "--whatrequires", "git", "--qf", `%{NAME}\n`}
		recorder.Script("rpm", args, sdktest.Response{Stdout: "tool\n"})
		names, err := getDnfDependents(context.Background(), "git")
		Expect(err).NotTo(HaveOccurred())
		Expect(names).To(Equal([]string{"tool"}))
		Expect(recorder.Calls("rpm")).To(Equal([]sdktest.Call{{Args: args}}))
	})
	DescribeTable("reports native package details", func(command, binary string, args []string, output, expected string) {
		recorder := sdktest.NewRecorder(GinkgoT(), "dnf", "rpm")
		if command == sdk.CommandSecurityUpdates {
			recorder.Script("dnf", []string{"--version"}, sdktest.Response{Stdout: "4.19.2\n"})
		}
		recorder.Script(binary, args, sdktest.Response{Stdout: output})
		req := sdktest.NewRequest(command).Item(sdk.PackagesItem{ID: "git", Packages: []string{"git"}}).Build()
		resp, err := sdktest.RunProvider(context.Background(), NewDnfPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		result, ok := resp.ResultFor("git")
		Expect(ok).To(BeTrue())
		Expect(result.Status).To(Equal(sdk.StatusPlanned))
		Expect(string(result.Data)).To(ContainSubstring(expected))
	},
		Entry("dnf --cacheonly info git", sdk.CommandRepositoryStatus, "dnf", []string{"--cacheonly", "info", "git"}, "From repo : epel", "EPEL"),
		Entry("dnf --cacheonly updateinfo list security git", sdk.CommandSecurityUpdates, "dnf", []string{"--cacheonly", "updateinfo", "list", "security", "git"}, "Last metadata expiration check: 0:00:03 ago on Tue Dec 29 00:41:32 2026.\nALSA-2026:1350   Moderate/Sec.  git-2.47.3-1.el9_6.x86_64\n", "Security updates available"),
		Entry("rpm -qi git", sdk.CommandPackageInfo, "rpm", []string{"-qi", "git"}, "git 2.45", "git 2.45"),
	)
	DescribeTable("reads the repository ID, not the whole text (#1573)", func(id, expected string) {
		recorder := sdktest.NewRecorder(GinkgoT(), "dnf")
		summary := "Version control" // nothing that looks like a repository
		if expected != "" {
			summary = "Base tools from the fedora updates"
		}
		output := "Name         : git\nRepository   : @System\nFrom repo    : " + id + "\nSummary      : " + summary + "\n"
		recorder.Script("dnf", []string{"--cacheonly", "info", "git"}, sdktest.Response{Stdout: output})
		issues, err := repositoryStatus(context.Background(), nil, "git", DnfItem{}, DnfSettings{})
		Expect(err).NotTo(HaveOccurred())
		if expected == "" {
			Expect(issues).To(BeEmpty())
			return
		}
		Expect(issues).To(ConsistOf(ContainSubstring(expected)))
	},
		Entry("CentOS Stream 9", "appstream", ""),
		Entry("CentOS Stream 9 extras", "extras-common", ""),
		Entry("Fedora", "updates", ""),
		Entry("Fedora testing", "updates-testing-modular", ""),
		Entry("Fedora archive", "updates-archive", ""),
		Entry("an image build", "e47173b441304a5c948252c4be76fe8d", ""),
		Entry("RHEL", "rhel-9-for-x86_64-appstream-rpms", ""),
		Entry("RHEL in a cloud", "rhui-rhel-9-for-x86_64-baseos-rhui-rpms", ""),
		Entry("Oracle Linux", "ol9_baseos_latest", ""),
		Entry("EPEL", "epel-next", "EPEL"),
		Entry("EPEL of Oracle Linux", "ol9_developer_EPEL", "EPEL"),
		Entry("COPR", "copr:copr.fedorainfracloud.org:user:project", "non-official"),
		Entry("RPM Fusion", "rpmfusion-free-updates", "non-official"),
		Entry("a local file", "@commandline", "non-official"),
		Entry("unknown, for a package that rpm installed", "<unknown>", ""),
	)
	It("reads DNF 5 output and every installed architecture", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "dnf")
		recorder.Script("dnf", []string{"--cacheonly", "info", "git"}, sdktest.Response{
			Stdout: "From repository : fedora\n\nFrom repository : vendor\n",
		})
		issues, err := repositoryStatus(context.Background(), nil, "git", DnfItem{}, DnfSettings{})
		Expect(err).NotTo(HaveOccurred())
		Expect(issues).To(ConsistOf(ContainSubstring("non-official")))
	})
	It("keeps orphan cleanup explicit and elevated", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "dnf")
		plugin := NewDnfPlugin()
		req := sdk.NewRequest(sdk.CommandAutoremove)
		req.Options.DryRun = true
		_, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("dnf")).To(BeEmpty())

		req.Options.DryRun = false
		_, err = sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("dnf")).To(ContainElement(sdktest.Call{Args: []string{"autoremove", "-y"}, ElevationRequested: true}))
	})

	Describe("security-updates", func() {
		// DNF 4.14 on AlmaLinux 9.4. It lists every advisory whichever package
		// the query names.
		const advisories = `Last metadata expiration check: 0:00:03 ago on Tue Dec 29 00:41:32 2026.
ALSA-2026:42736  Important/Sec. acl-2.4.0-1.el9_8.x86_64
ALSA-2025:23343  Moderate/Sec.  binutils-gold-2.35.2-67.el9_7.1.x86_64
ALSA-2026:1350   Moderate/Sec.  curl-minimal-7.76.1-35.el9_7.3.x86_64
ALSA-2026:113916 Important/Sec. dbus-1:1.12.20-10.el9_9.1.x86_64
ALSA-2026:61355  Moderate/Sec.  dbus-broker-28-9.el9_8.x86_64
ALSA-2026:88459  Critical/Sec.  ca-certificates-2026.2.92_v9.0.319-90.3.el9_8.noarch
`
		DescribeTable("counts only DNF 4 advisories for the package itself", func(output, request, installed string, affected bool) {
			recorder := sdktest.NewRecorder(GinkgoT(), "dnf", "rpm")
			recorder.Script("dnf", []string{"--version"}, sdktest.Response{Stdout: "4.14.0\n"})
			recorder.Script("rpm", []string{"-q", "--queryformat", `%{NAME}\n`, "--", request}, sdktest.Response{Stdout: installed + "\n"})
			recorder.Script("dnf", []string{"--cacheonly", "updateinfo", "list", "security", installed}, sdktest.Response{Stdout: output})
			req := sdktest.NewRequest(sdk.CommandSecurityUpdates).Item(sdk.PackagesItem{ID: request, Packages: []string{request}}).Build()
			resp, err := sdktest.RunProvider(context.Background(), NewDnfPlugin(), req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(1))
			expected := "[]"
			if affected {
				expected = `["Security updates available for ` + request + `"]`
			}
			Expect(string(resp.Results[0].Data)).To(Equal(expected))
		},
			Entry("only the metadata line (CentOS Stream 9)", "Last metadata expiration check: 0:00:03 ago on Tue Dec 29 00:41:32 2026.\n", "tree", "tree", false),
			Entry("advisories for other packages", advisories, "tree", "tree", false),
			Entry("an advisory for a longer name", advisories, "curl", "curl", false),
			Entry("an advisory for a longer name with a suffix", advisories, "binutils", "binutils", false),
			Entry("an advisory for the package", advisories, "acl", "acl", true),
			Entry("an advisory with an epoch", advisories, "dbus", "dbus", true),
			Entry("a noarch advisory", advisories, "ca-certificates", "ca-certificates", true),
			Entry("a request with an architecture", advisories, "acl.x86_64", "acl", true),
		)

		It("uses advisory list --security --contains-pkgs on DNF 5 and reports empty stdout as no updates", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "dnf", "rpm")
			recorder.Script("dnf", []string{"--version"}, sdktest.Response{Stdout: "dnf5 version 5.2.12.0\n"})
			recorder.Script("dnf", []string{"--cacheonly", "advisory", "list", "--security", "--contains-pkgs=git"}, sdktest.Response{
				Stdout: "Name                   Type     Severity                    Package              Issued\nFEDORA-2026-3ba6e77d46 security Moderate git-2.49.0-1.fc44.x86_64 2026-12-10 01:00:22\n",
				Stderr: "Updating and loading repositories:\nRepositories loaded.\n",
			})
			req := sdktest.NewRequest(sdk.CommandSecurityUpdates).Item(sdk.PackagesItem{ID: "git", Packages: []string{"git"}}).Build()
			resp, err := sdktest.RunProvider(context.Background(), NewDnfPlugin(), req)
			Expect(err).NotTo(HaveOccurred())
			result, ok := resp.ResultFor("git")
			Expect(ok).To(BeTrue())
			Expect(string(result.Data)).To(Equal(`["Security updates available for git"]`))
			Expect(recorder.Calls("dnf")).To(Equal([]sdktest.Call{
				{Args: []string{"--version"}},
				{Args: []string{"--cacheonly", "advisory", "list", "--security", "--contains-pkgs=git"}},
			}))

			recorder = sdktest.NewRecorder(GinkgoT(), "dnf", "rpm")
			recorder.Script("dnf", []string{"--version"}, sdktest.Response{Stdout: "dnf5 version 5.2.12.0\n"})
			recorder.Script("dnf", []string{"--cacheonly", "advisory", "list", "--security", "--contains-pkgs=git"}, sdktest.Response{
				Stdout: "",
				Stderr: "Updating and loading repositories:\nRepositories loaded.\n",
			})
			resp, err = sdktest.RunProvider(context.Background(), NewDnfPlugin(), req)
			Expect(err).NotTo(HaveOccurred())
			result, ok = resp.ResultFor("git")
			Expect(ok).To(BeTrue())
			Expect(string(result.Data)).To(Equal(`[]`))
		})
	})

	// Every query must return the error of a command that fails, with what the
	// tool said about it (#1666).
	DescribeTable("fails when its command does", func(command, tool, failing, reason string) {
		recorder := sdktest.NewRecorder(GinkgoT(), "dnf", "rpm")
		recorder.Script("dnf", []string{"--version"}, sdktest.Response{Stdout: "4.14.0\n"})
		recorder.Script(tool, strings.Fields(failing), sdktest.Response{ExitCode: 1, Stderr: reason + "\n"})
		resp, err := sdktest.RunProvider(context.Background(), NewDnfPlugin(), sdktest.NewRequest(command).Item(sdk.PackagesItem{ID: "git"}).Build())
		Expect(err).To(MatchError(ContainSubstring(reason)))
		Expect(resp.Results).To(HaveExactElements(And(HaveField("Status", sdk.StatusFailed), HaveField("Error", ContainSubstring(reason)))))
	},
		Entry("its repository", sdk.CommandRepositoryStatus, "dnf", "--cacheonly info git", `Cache-only enabled but no cache for repository "fedora"`),
		Entry("the DNF version", sdk.CommandSecurityUpdates, "dnf", "--version", "dnf broken"),
		Entry("its name in the RPM database", sdk.CommandSecurityUpdates, "rpm", `-q --queryformat %{NAME}\n -- git`, "error: rpmdb open failed"),
		Entry("its advisories", sdk.CommandSecurityUpdates, "dnf", "--cacheonly updateinfo list security git", "Error: Cache-only enabled but no cache for 'baseos'"),
		Entry("its details", sdk.CommandPackageInfo, "rpm", "-qi git", "error: rpmdb open failed"),
	)

	It("gives both reasons when neither DNF nor RPM can list dependents", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "dnf", "rpm")
		recorder.Fallback("dnf", sdktest.Response{ExitCode: 1, Stderr: "dnf broken\n"})
		recorder.Fallback("rpm", sdktest.Response{ExitCode: 1, Stderr: "rpm broken\n"})
		_, err := getDnfDependents(context.Background(), "git")
		Expect(err).To(MatchError(And(ContainSubstring("dnf broken"), ContainSubstring("rpm broken"))))
	})

	It("counts a package that is in no repository as an answer", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "dnf")
		recorder.Script("dnf", []string{"--cacheonly", "info", "git"}, sdktest.Response{ExitCode: 1, Stderr: "Error: No matching Packages to list\n"})
		Expect(repositoryStatus(context.Background(), nil, "git", DnfItem{}, DnfSettings{})).To(HaveExactElements(ContainSubstring("not in an enabled repository")))
	})

	It("looks for updates of the request itself when RPM has no such package", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "dnf", "rpm")
		recorder.Script("dnf", []string{"--version"}, sdktest.Response{Stdout: "4.14.0\n"})
		recorder.Fallback("rpm", sdktest.Response{ExitCode: 1, Stdout: "package git is not installed\n"})
		Expect(securityUpdates(context.Background(), "git")).To(BeEmpty())
		Expect(recorder.Calls("dnf")).To(ContainElement(HaveField("Args", ContainElement("git"))))
	})
})
