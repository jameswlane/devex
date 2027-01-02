package main

import (
	"context"
	"os"
	"path/filepath"
	"runtime"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Provider package queries", func() {
	DescribeTable("looks for the installed version in the declared Zypper repository (#1778)", func(code int, expected string) {
		recorder := sdktest.NewRecorder(GinkgoT(), "zypper")
		recorder.Script("zypper", []string{"info", "gh"}, sdktest.Response{Stdout: "Repository : packages for the GitHub CLI\nInstalled : Yes\n"})
		recorder.Script("zypper", []string{"--no-refresh", "search", "--installed-only", "--details", "--match-exact", "--type", "package", "--repo", "gh-cli", "--", "gh"}, sdktest.Response{ExitCode: code})
		req := sdktest.NewRequest(sdk.CommandRepositoryStatus).Item(map[string]string{"id": "gh", "repo_id": "gh-cli"}).Build()
		resp, err := sdktest.RunProvider(context.Background(), NewZypperPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(resp.Results[0].Data)).To(ContainSubstring(expected))
	},
		Entry("the repository alias matches", 0, "[]"),
		Entry("only a different version is available", 104, "non-official"),
		Entry("the repository was removed", 3, "non-official"),
	)
	It("rejects option-like package IDs before invoking a native tool", func() {
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())
		plugin := NewZypperPlugin()
		for _, command := range []string{sdk.CommandRepositoryStatus, sdk.CommandSecurityUpdates, sdk.CommandPackageInfo, sdk.CommandDependents, sdk.CommandAutoremove} {
			Expect(plugin.Info().HasCommand(command)).To(BeTrue())
			req := sdktest.NewRequest(command).Item(sdk.PackagesItem{ID: "--help", Packages: []string{"--help"}}).Build()
			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).To(HaveOccurred())
		}
	})
	It("returns native findings without elevation", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "zypper")
		args := []string{"search", "--installed-only", "--match-exact", "--requires", "git"}
		recorder.Script("zypper", args, sdktest.Response{Stdout: "S | Name | Type\n--+------+-----\ni | tool | package"})
		req := sdktest.NewRequest(sdk.CommandDependents).Item(sdk.PackagesItem{ID: "git", Packages: []string{"git"}}).Build()
		resp, err := sdktest.RunProvider(context.Background(), NewZypperPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		result, ok := resp.ResultFor("git")
		Expect(ok).To(BeTrue())
		Expect(string(result.Data)).To(MatchJSON(`["tool"]`))
		Expect(recorder.Calls("zypper")).To(Equal([]sdktest.Call{{Args: args}}))
	})
	It("asks rpm for unversioned names when the native query fails", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "zypper", "rpm")
		recorder.Fallback("zypper", sdktest.Response{ExitCode: 1})
		args := []string{"-q", "--whatrequires", "git", "--qf", `%{NAME}\n`}
		recorder.Script("rpm", args, sdktest.Response{Stdout: "tool\n"})
		names, err := getZypperDependents(context.Background(), "git")
		Expect(err).NotTo(HaveOccurred())
		Expect(names).To(Equal([]string{"tool"}))
		Expect(recorder.Calls("rpm")).To(Equal([]sdktest.Call{{Args: args}}))
	})
	DescribeTable("reports native package details", func(command, binary string, args []string, output, expected string) {
		recorder := sdktest.NewRecorder(GinkgoT(), binary)
		recorder.Script(binary, args, sdktest.Response{Stdout: output})
		req := sdktest.NewRequest(command).Item(sdk.PackagesItem{ID: "git", Packages: []string{"git"}}).Build()
		resp, err := sdktest.RunProvider(context.Background(), NewZypperPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		result, ok := resp.ResultFor("git")
		Expect(ok).To(BeTrue())
		Expect(result.Status).To(Equal(sdk.StatusPlanned))
		Expect(string(result.Data)).To(ContainSubstring(expected))
	},
		Entry("zypper info git", sdk.CommandRepositoryStatus, "zypper", []string{"info", "git"}, "Repository : testing", "non-official"),
		Entry("rpm -qi git", sdk.CommandPackageInfo, "rpm", []string{"-qi", "git"}, "git 2.45", "git 2.45"),
	)
	It("keeps orphan cleanup explicit and elevated", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "zypper")
		plugin := NewZypperPlugin()
		req := sdk.NewRequest(sdk.CommandAutoremove)
		req.Options.DryRun = true
		_, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("zypper")).To(BeEmpty())

		unneeded := []string{"--no-refresh", "packages", "--unneeded"}
		req.Options.DryRun = false
		recorder.Script("zypper", unneeded, sdktest.Response{Stdout: "Loading repository data...\nNo packages found.\n"})
		resp, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveExactElements(HaveField("Status", sdk.StatusNotInstalled)))
		Expect(recorder.Calls("zypper")).To(HaveLen(1))

		recorder.Script("zypper", unneeded, sdktest.Response{ExitCode: 6, Stderr: "No repositories defined.\n"})
		_, err = sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).To(MatchError(ContainSubstring("No repositories defined.")))

		// Leap 16.0 after jq was removed without its library.
		recorder.Script("zypper", unneeded, sdktest.Response{Stdout: `Reading installed packages...
S  | Repository      | Name   | Version          | Arch
---+-----------------+--------+------------------+-------
i  | repo-oss (16.0) | libjq1 | 1.7.1-160000.5.1 | x86_64
`})
		_, err = sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("zypper")).To(ContainElement(sdktest.Call{Args: []string{"remove", "--clean-deps", "-y", "--", "libjq1"}, ElevationRequested: true}))
	})

	Describe("security-updates", func() {
		It("fails when zypper exits 0 with a repository load error and does not find the package", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "zypper")
			recorder.Script("zypper", []string{"list-patches", "--category", "security"}, sdktest.Response{
				Stdout: "No updates found.\n",
				Stderr: "Problem loading data from 'repo-oss'\nResolvables from 'repo-oss' not loaded because of error.\n",
			})
			issues, err := securityUpdates(context.Background(), "git")
			Expect(err).To(MatchError(ContainSubstring("Problem loading data from 'repo-oss'")))
			Expect(issues).To(BeEmpty())
		})

		It("recognises the repository load error on a translated system", func() {
			if runtime.GOOS == "windows" {
				Skip("uses a shell script as zypper")
			}
			dir := GinkgoT().TempDir()
			script := "#!/bin/sh\n[ \"$LC_ALL\" = C ] && echo \"Problem loading data from 'oss'\" >&2 || echo \"Problem beim Laden der Daten von 'oss'\" >&2\n"
			Expect(os.WriteFile(filepath.Join(dir, "zypper"), []byte(script), 0o755)).To(Succeed())
			GinkgoT().Setenv("LC_ALL", "de_DE.UTF-8")
			GinkgoT().Setenv("PATH", dir)
			_, err := securityUpdates(context.Background(), "git")
			Expect(err).To(MatchError(ContainSubstring("could not read every repository")))
		})

		// Leap 16.0 with git-core 2.51.0-160000.1.2.
		const (
			neededPatches = `Loading repository data...
Reading installed packages...

Repository      | Name                    | Category | Severity  | Interactive | Status | Since      | Summary
----------------+-------------------------+----------+-----------+-------------+--------+------------+------------------------
repo-oss (16.0) | openSUSE-Leap-16.0-2277 | security | important | ---         | needed | 2026-12-29 | Security update for git

Considering 1 out of 3 applicable patches:
1 patch needed (1 security patch)
`
			gitPatches = `S  | Name                    | Summary                 | Type
---+-------------------------+-------------------------+------
i  | openSUSE-Leap-16.0-2277 | Security update for git | patch
`
			goPatches = `S | Name                    | Summary                   | Type
--+-------------------------+---------------------------+------
  | openSUSE-Leap-16.0-1015 | Recommended update for go | patch
  | openSUSE-Leap-16.0-1634 | Recommended update for go | patch
`
		)
		patchSearch := func(name string) []string {
			return []string{"--no-refresh", "search", "--type", "patch", "--match-exact", "--conflicts", name}
		}

		DescribeTable("counts only needed patches that update the package", func(request, name string, search sdktest.Response, expected string) {
			recorder := sdktest.NewRecorder(GinkgoT(), "zypper")
			recorder.Script("zypper", []string{"list-patches", "--category", "security"}, sdktest.Response{Stdout: neededPatches})
			recorder.Script("zypper", patchSearch(name), search)
			req := sdktest.NewRequest(sdk.CommandSecurityUpdates).Item(sdk.PackagesItem{ID: request, Packages: []string{request}}).Build()
			resp, err := sdktest.RunProvider(context.Background(), NewZypperPlugin(), req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(1))
			Expect(string(resp.Results[0].Data)).To(Equal(expected))
		},
			Entry("a package the summary does not name", "git-core", "git-core", sdktest.Response{Stdout: gitPatches}, `["Security patches available for git-core"]`),
			Entry("a request with a version", "git-core>=2.40", "git-core", sdktest.Response{Stdout: gitPatches}, `["Security patches available for git-core"]`),
			Entry("a name inside the Category heading, with no needed patch", "go", "go", sdktest.Response{Stdout: goPatches}, `[]`),
			Entry("a package without patches", "tree", "tree", sdktest.Response{ExitCode: 104, Stdout: "No matching items found.\n"}, `[]`),
		)

		DescribeTable("keeps the patches it found when zypper could not read every repository", func(list, search sdktest.Response) {
			list.Stdout, search.Stdout = neededPatches, gitPatches
			recorder := sdktest.NewRecorder(GinkgoT(), "zypper")
			recorder.Script("zypper", []string{"list-patches", "--category", "security"}, list)
			recorder.Script("zypper", patchSearch("git-core"), search)
			issues, err := securityUpdates(context.Background(), "git-core")
			Expect(err).To(MatchError(ContainSubstring("'repo-non-oss'")))
			Expect(issues).To(Equal([]string{"Security patches available for git-core"}))
		},
			Entry("a load error", sdktest.Response{Stderr: "Problem loading data from 'repo-non-oss'\n"}, sdktest.Response{}),
			Entry("a skipped repository", sdktest.Response{ExitCode: 106, Stderr: "Skipping repository 'repo-non-oss'\n"}, sdktest.Response{}),
			Entry("a repository skipped in the search", sdktest.Response{}, sdktest.Response{ExitCode: 106, Stderr: "Skipping repository 'repo-non-oss'\n"}),
		)

		It("fails when the patch search does", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "zypper")
			recorder.Script("zypper", []string{"list-patches", "--category", "security"}, sdktest.Response{Stdout: neededPatches})
			recorder.Script("zypper", patchSearch("tree"), sdktest.Response{ExitCode: 4, Stderr: "Problem\n"})
			_, err := securityUpdates(context.Background(), "tree")
			Expect(err).To(MatchError(ContainSubstring("exit status 4: Problem")))
		})
	})

	// Every query must return the error of a command that fails, with what the
	// tool said about it (#1666).
	DescribeTable("fails when its command does", func(command string) {
		recorder := sdktest.NewRecorder(GinkgoT(), "zypper", "rpm")
		recorder.Fallback("zypper", sdktest.Response{ExitCode: 7, Stderr: "System management is locked\nby another application.\n"})
		recorder.Fallback("rpm", sdktest.Response{ExitCode: 1, Stderr: "error: rpmdb open failed\n"})
		resp, err := sdktest.RunProvider(context.Background(), NewZypperPlugin(), sdktest.NewRequest(command).Item(sdk.PackagesItem{ID: "git"}).Build())
		Expect(err).To(HaveOccurred())
		reason := "exit status 7: System management is locked by another application."
		if command == sdk.CommandPackageInfo {
			reason = "exit status 1: error: rpmdb open failed"
		}
		Expect(resp.Results).To(HaveExactElements(And(HaveField("Status", sdk.StatusFailed), HaveField("Error", ContainSubstring(reason)))))
	},
		Entry("its repository", sdk.CommandRepositoryStatus),
		Entry("its security updates", sdk.CommandSecurityUpdates),
		Entry("its details", sdk.CommandPackageInfo),
		Entry("its dependents", sdk.CommandDependents),
	)

	DescribeTable("reads where a package comes from", func(response sdktest.Response, failure string, expected ...string) {
		recorder := sdktest.NewRecorder(GinkgoT(), "zypper")
		recorder.Script("zypper", []string{"info", "git"}, response)
		issues, err := repositoryStatus(context.Background(), kindPackage, "git", "")
		if failure == "" {
			Expect(err).NotTo(HaveOccurred())
		} else {
			Expect(err).To(MatchError(ContainSubstring(failure)))
		}
		Expect(issues).To(HaveExactElements(expected))
	},
		Entry("Leap", sdktest.Response{Stdout: "Repository     : repo-oss (16.0)\nVendor         : SUSE LLC <https://www.suse.com/>\n"}, ""),
		Entry("Tumbleweed", sdktest.Response{Stdout: "Repository     : openSUSE-Tumbleweed-Oss\nVendor         : openSUSE\n"}, ""),
		Entry("a look-alike repository (#1778)", sdktest.Response{Stdout: "Repository : vendor-repo-oss\n"}, "", "Package git may be from non-official repository"),
		Entry("a look-alike vendor (#1778)", sdktest.Response{Stdout: "Vendor : openSUSE-tools\n"}, "", "Package git may be from non-official repository"),
		Entry("a removed official repository", sdktest.Response{Stdout: "Repository     : @System\nVendor         : openSUSE\n"}, ""),
		Entry("the Open Build Service, in output that names openSUSE", // Leap 16.0
			sdktest.Response{Stdout: "Refreshing service 'openSUSE'.\nRepository     : third\nVendor         : obs://build.opensuse.org/devel:tools\n"}, "",
			"Package git may be from non-official repository"),
		Entry("no repository", sdktest.Response{ExitCode: 104, Stdout: "package 'git' not found.\n"}, "",
			"Package git is not installed and not in an enabled repository"),
		Entry("a third-party package, with another repository skipped",
			sdktest.Response{ExitCode: 106, Stdout: "Repository     : third\nVendor         : obs://build.opensuse.org/devel:tools\n", Stderr: "Skipping repository 'x'\n"},
			"Skipping repository 'x'", "Package git may be from non-official repository"),
		Entry("an unknown repository, with one skipped", sdktest.Response{ExitCode: 106, Stdout: "Repository     : @System\n", Stderr: "Skipping repository 'x'\n"}, "Skipping repository 'x'"),
		Entry("nothing found, with a repository skipped", sdktest.Response{ExitCode: 106, Stdout: "package 'git' not found.\n", Stderr: "Skipping repository 'x'\n"}, "Skipping repository 'x'"),
	)
})
