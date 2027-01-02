package testhelper

import (
	embedded "github.com/jameswlane/devex/apps/cli/config"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"gopkg.in/yaml.v3"
)

// EPELApps selects the CentOS DNF channel so the only question is about the repository.
func EPELApps(t interface {
	Helper()
	Cleanup(func())
	Fatal(args ...any)
}) []types.CrossPlatformApp {
	t.Helper()
	t.Cleanup(types.PinCatalogOSForTesting("linux"))
	t.Cleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{OS: "linux", Distribution: "centos", Version: "9", Architecture: "amd64"}))
	apps := make([]types.CrossPlatformApp, 0, 4)
	for _, file := range []string{"epel", "bat", "fzf"} {
		data, err := embedded.Files.ReadFile("applications/development/" + file + ".yaml")
		if err != nil {
			t.Fatal(err)
		}
		var app types.CrossPlatformApp
		if err := yaml.Unmarshal(data, &app); err != nil {
			t.Fatal(err)
		}
		app.Install = []types.InstallOption{app.SelectedOption()}
		apps = append(apps, app)
	}
	return append(apps, types.CrossPlatformApp{Name: "Other", Description: "Other", Category: "Utilities", Default: true, Install: []types.InstallOption{{Provider: "dnf", Platforms: []string{"linux"}, Config: map[string]any{"packages": []any{"other"}}}}})
}
