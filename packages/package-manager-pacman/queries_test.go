package main

import (
	"context"
	"encoding/json"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Provider package queries", func() {
	It("rejects option-like package IDs before invoking a native tool", func() {
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())
		plugin := NewPacmanPlugin()
		for _, command := range []string{sdk.CommandRepositoryStatus, sdk.CommandSecurityUpdates, sdk.CommandPackageInfo, sdk.CommandDependents, sdk.CommandAutoremove} {
			Expect(plugin.Info().HasCommand(command)).To(BeTrue())
			req := sdktest.NewRequest(command).Item(sdk.PackagesItem{ID: "--help", Packages: []string{"--help"}}).Build()
			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).To(HaveOccurred())
		}
	})
	It("returns native findings without elevation", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "pacman")
		args := []string{"-Qi", "git"}
		recorder.Script("pacman", args, sdktest.Response{Stdout: "Required By : tool"})
		req := sdktest.NewRequest(sdk.CommandDependents).Item(sdk.PackagesItem{ID: "git", Packages: []string{"git"}}).Build()
		resp, err := sdktest.RunProvider(context.Background(), NewPacmanPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		result, ok := resp.ResultFor("git")
		Expect(ok).To(BeTrue())
		Expect(string(result.Data)).To(ContainSubstring("tool"))
		Expect(recorder.Calls("pacman")).To(Equal([]sdktest.Call{{Args: args}}))
	})
	DescribeTable("reports native package details", func(command, binary string, args []string, output, expected string) {
		recorder := sdktest.NewRecorder(GinkgoT(), binary)
		recorder.Script(binary, args, sdktest.Response{Stdout: output})
		req := sdktest.NewRequest(command).Item(sdk.PackagesItem{ID: "git", Packages: []string{"git"}}).Build()
		resp, err := sdktest.RunProvider(context.Background(), NewPacmanPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		result, ok := resp.ResultFor("git")
		Expect(ok).To(BeTrue())
		Expect(result.Status).To(Equal(sdk.StatusPlanned))
		Expect(string(result.Data)).To(ContainSubstring(expected))
	},
		Entry("pacman -Si git", sdk.CommandRepositoryStatus, "pacman", []string{"-Si", "git"}, "Repository      : chaotic-aur\nDescription     : the core extra tools\n", "non-official"),
		Entry("pacman -Qu git", sdk.CommandSecurityUpdates, "pacman", []string{"-Qu", "git"}, "git security", "Updates available"),
		Entry("pacman -Qi git", sdk.CommandPackageInfo, "pacman", []string{"-Qi", "git"}, "git 2.45", "git 2.45"),
	)
	It("keeps orphan cleanup explicit and elevated", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "pacman")
		plugin := NewPacmanPlugin()
		req := sdk.NewRequest(sdk.CommandAutoremove)
		req.Options.DryRun = true
		_, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("pacman")).To(BeEmpty())
		recorder.Script("pacman", []string{"-Qtdq"}, sdktest.Response{Stdout: "unused\n"})
		req.Options.DryRun = false
		_, err = sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("pacman")).To(ContainElement(sdktest.Call{Args: []string{"-Rs", "--noconfirm", "--", "unused"}, ElevationRequested: true}))
	})

	Describe("security-updates", func() {
		It("treats exit 1 with empty stderr as no updates", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "pacman")
			recorder.Script("pacman", []string{"-Qu", "git"}, sdktest.Response{ExitCode: 1})
			req := sdktest.NewRequest(sdk.CommandSecurityUpdates).Item(sdk.PackagesItem{ID: "git", Packages: []string{"git"}}).Build()
			resp, err := sdktest.RunProvider(context.Background(), NewPacmanPlugin(), req)
			Expect(err).NotTo(HaveOccurred())
			result, ok := resp.ResultFor("git")
			Expect(ok).To(BeTrue())
			Expect(string(result.Data)).To(Equal(`[]`))
		})
	})

	// Every query must return the error of a command that fails, with what
	// Pacman said about it (#1666).
	DescribeTable("fails when its command does", func(command, flag, reason string) {
		recorder := sdktest.NewRecorder(GinkgoT(), "pacman")
		recorder.Script("pacman", []string{flag, "git"}, sdktest.Response{ExitCode: 1, Stderr: reason + "\n"})
		resp, err := sdktest.RunProvider(context.Background(), NewPacmanPlugin(), sdktest.NewRequest(command).Item(sdk.PackagesItem{ID: "git"}).Build())
		Expect(err).To(HaveOccurred())
		Expect(resp.Results).To(HaveExactElements(And(
			HaveField("Status", sdk.StatusFailed),
			HaveField("Error", "pacman "+flag+" git: exit status 1: "+strings.ReplaceAll(reason, "\n", " ")),
		)))
	},
		Entry("the installed package", sdk.CommandRepositoryStatus, "-Qi", "error: package 'git' was not found"),
		Entry("its repository, without a database", sdk.CommandRepositoryStatus, "-Si",
			"warning: database file for 'core' does not exist (use '-Sy' to download)\nerror: package 'git' was not found"),
		Entry("its updates", sdk.CommandSecurityUpdates, "-Qu", "warning: database file for 'core' does not exist (use '-Sy' to download)"),
		Entry("its details", sdk.CommandPackageInfo, "-Qi", "error: failed to initialize alpm library"),
		Entry("its dependents", sdk.CommandDependents, "-Qi", "error: failed to initialize alpm library"),
	)

	DescribeTable("says which repository has the installed package", func(request string, search sdktest.Response, expected ...string) {
		recorder := sdktest.NewRecorder(GinkgoT(), "pacman")
		recorder.Fallback("pacman", sdktest.Response{ExitCode: 1, Stderr: "error: package was not found\n"})
		recorder.Script("pacman", []string{"-Qi", bareName(request)}, sdktest.Response{Stdout: "Name            : git\nDescription     : Repository tools\n"})
		recorder.Script("pacman", []string{"-Si", "git"}, search)
		result, err := sdktest.RunProvider(context.Background(), NewPacmanPlugin(), sdktest.NewRequest(sdk.CommandRepositoryStatus).Item(sdk.PackagesItem{ID: request}).Build())
		Expect(err).NotTo(HaveOccurred())
		var issues []string
		Expect(json.Unmarshal(result.Results[0].Data, &issues)).To(Succeed())
		Expect(issues).To(HaveExactElements(expected))
	},
		Entry("a declared custom repository (#1778)", "team/git>=2.40", sdktest.Response{Stdout: "Repository : team\n"}),
		Entry("a look-alike repository (#1778)", "team/git", sdktest.Response{Stdout: "Repository : team-extra\n"}, "Package git may be from non-official repository"),
		Entry("an undeclared repository (#1778)", "git", sdktest.Response{Stdout: "Repository : team\n"}, "Package git may be from non-official repository"),
		Entry("a later official repository (#1778)", "git", sdktest.Response{Stdout: "Repository : team\nName : git\n\nRepository : core\n"}),
		Entry("a later declared repository (#1778)", "team/git", sdktest.Response{Stdout: "Repository : other\n\nRepository : team\n"}),
		Entry("an official one", "git", sdktest.Response{Stdout: "Repository      : extra\n"}),
		Entry("an official testing one", "git", sdktest.Response{Stdout: "Repository      : core-testing\n"}),
		Entry("a request with a repository and a version", "extra/git>=2.40", sdktest.Response{Stdout: "Repository      : extra\n"}),
		Entry("something the package provides", "git-tools", sdktest.Response{Stdout: "Repository      : extra\n"}),
		Entry("none", "git", sdktest.Response{ExitCode: 1, Stderr: "error: package 'git' was not found\n"},
			"Package git is not in a configured repository (AUR or manual install)"),
	)

	It("does not say that there is nothing to remove when it could not look (#1666)", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "pacman")
		recorder.Script("pacman", []string{"-Qtdq"}, sdktest.Response{ExitCode: 1, Stderr: "error: could not open database\n"})
		_, err := sdktest.RunProvider(context.Background(), NewPacmanPlugin(), sdk.NewRequest(sdk.CommandAutoremove))
		Expect(err).To(MatchError(ContainSubstring("could not open database")))

		recorder.Script("pacman", []string{"-Qtdq"}, sdktest.Response{ExitCode: 1})
		resp, err := sdktest.RunProvider(context.Background(), NewPacmanPlugin(), sdk.NewRequest(sdk.CommandAutoremove))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveExactElements(HaveField("Status", sdk.StatusNotInstalled)))
	})
})
