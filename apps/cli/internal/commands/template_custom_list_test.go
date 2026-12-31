package commands_test

import (
	"context"
	"encoding/json"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/commands"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
)

var _ = Describe("template custom list ordering", func() {
	It("lists qualified references in each output format", func() {
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		run := func(args ...string) string {
			GinkgoHelper()
			cmd := commands.NewTemplateCustomCmd(nil, config.CrossPlatformSettings{HomeDir: home})
			cmd.SetArgs(args)
			out, err := captureCmdStdout(func() error { return cmd.ExecuteContext(GinkgoT().Context()) })
			Expect(err).NotTo(HaveOccurred())
			return out
		}
		run("create", "shared", "--organization", "acme", "--description", "Team")
		for _, format := range []string{"list", "table", "json", "yaml"} {
			out := run("list", "--output", format)
			Expect(out).To(ContainSubstring("acme/shared"), format)
			if format == "json" || format == "yaml" {
				Expect(out).To(ContainSubstring("reference"))
			}
		}
	})

	It("exports templates with similar references to different files", func() {
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		exports := GinkgoT().TempDir()
		GinkgoT().Chdir(exports)
		run := func(args ...string) error {
			cmd := commands.NewTemplateCustomCmd(nil, config.CrossPlatformSettings{HomeDir: home})
			cmd.SetArgs(args)
			_, err := captureCmdStdout(func() error { return cmd.ExecuteContext(GinkgoT().Context()) })
			return err
		}
		for _, args := range [][]string{
			{"create", "acme-shared", "--description", "Personal"},
			{"create", "shared", "--organization", "acme", "--description", "Team"},
			{"export", "acme-shared"},
			{"export", "acme/shared"},
		} {
			Expect(run(args...)).To(Succeed())
		}
		files, err := filepath.Glob("*.zip")
		Expect(err).NotTo(HaveOccurred())
		Expect(files).To(ConsistOf(HavePrefix("acme-shared-v"), HavePrefix("acme_shared-v")))

		By("replacing a file only when the user names it")
		Expect(run("export", "acme/shared")).To(MatchError(ContainSubstring("already exists; use --output")))
		Expect(run("export", "acme/shared", "--output", files[0])).To(Succeed())
	})

	It("breaks ties by template ID when organization and name match", func() {
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		settings := config.CrossPlatformSettings{HomeDir: home}

		for _, id := range []string{"z-stack", "a-stack", "m-stack", "b-stack"} {
			createCmd := commands.NewTemplateCustomCmd(nil, settings)
			createCmd.SetArgs([]string{"create", id, "--name", "Shared Stack", "--description", "Shared"})
			_, err := captureCmdStdout(func() error {
				return createCmd.ExecuteContext(context.Background())
			})
			Expect(err).NotTo(HaveOccurred())
		}

		want := []string{"a-stack", "b-stack", "m-stack", "z-stack"}
		for range 30 {
			listCmd := commands.NewTemplateCustomCmd(nil, settings)
			listCmd.SetArgs([]string{"list", "--output", "json"})
			out, err := captureCmdStdout(func() error {
				return listCmd.ExecuteContext(context.Background())
			})
			Expect(err).NotTo(HaveOccurred())

			var items []struct {
				ID string `json:"id"`
			}
			Expect(json.Unmarshal([]byte(out), &items)).To(Succeed())
			got := make([]string, len(items))
			for i, item := range items {
				got[i] = item.ID
			}
			Expect(got).To(Equal(want))
		}
	})
})
