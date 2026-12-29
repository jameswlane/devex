package config_test

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var _ = Describe("CrossPlatformAppFromLegacy with a docker run command", func() {
	It("keeps the container's command (#1476)", func() {
		const command = "docker run -d --name web app:1 serve --port 80"
		legacy := types.AppConfig{InstallMethod: "docker", InstallCommand: command}
		legacy.Name = "web"
		app := config.CrossPlatformAppFromLegacy(legacy)
		Expect(app.SelectedOption().Packages()).To(Equal([]string{"app:1"}))
		Expect(app.ToLegacyAppConfig().InstallCommand).To(Equal(command))
	})
})
