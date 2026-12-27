package main

import (
	"context"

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
		Entry("pacman -Qi git", sdk.CommandRepositoryStatus, "pacman", []string{"-Qi", "git"}, "Repository : testing", "non-official"),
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

		It("reports a failure issue when pacman -Qu exits nonzero with stderr", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "pacman")
			recorder.Script("pacman", []string{"-Qu", "git"}, sdktest.Response{
				ExitCode: 1,
				Stderr:   "error: could not open file /var/lib/pacman/sync/core.db: No such file or directory\n",
			})
			req := sdktest.NewRequest(sdk.CommandSecurityUpdates).Item(sdk.PackagesItem{ID: "git", Packages: []string{"git"}}).Build()
			resp, err := sdktest.RunProvider(context.Background(), NewPacmanPlugin(), req)
			Expect(err).NotTo(HaveOccurred())
			result, ok := resp.ResultFor("git")
			Expect(ok).To(BeTrue())
			Expect(string(result.Data)).To(Equal(`["Failed to check updates for git"]`))
		})
	})
})
