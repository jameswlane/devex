package commands

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

type recordingQueryInstaller struct {
	queries []string
}

func (r *recordingQueryInstaller) Install(string, types.Repository) error   { return nil }
func (r *recordingQueryInstaller) Uninstall(string, types.Repository) error { return nil }
func (r *recordingQueryInstaller) IsInstalled(command string) (bool, error) {
	r.queries = append(r.queries, command)
	return command != "", nil
}

var _ = Describe("Dependency status package queries", func() {
	It("queries structured dependencies via PackageQueryCommand instead of empty InstallCommand", func() {
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		oldGetter := getStatusDependencyInstaller
		DeferCleanup(func() { getStatusDependencyInstaller = oldGetter })

		recorder := &recordingQueryInstaller{}
		getStatusDependencyInstaller = func(_ context.Context, method string) types.BaseInstaller {
			if method == "apt" {
				return recorder
			}
			return nil
		}

		settings := config.CrossPlatformSettings{
			ApplicationOverrides: []types.CrossPlatformApp{{
				Name: "GitHub CLI",
				Install: []types.InstallOption{{
					Provider: "apt",
					Config:   map[string]any{"packages": []string{"gh"}},
				}},
			}},
		}

		statuses := checkDependencies(context.Background(), []string{"GitHub CLI"}, settings)
		Expect(statuses).To(HaveLen(1))
		Expect(statuses[0].Installed).To(BeTrue())
		Expect(recorder.queries).To(Equal([]string{"apt install 'gh'"}))
	})
})
