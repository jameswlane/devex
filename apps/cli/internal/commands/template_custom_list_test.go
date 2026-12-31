package commands_test

import (
	"context"
	"encoding/json"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/commands"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
)

var _ = Describe("template custom list ordering", func() {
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
