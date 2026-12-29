package installers

import (
	"context"
	"encoding/json"
	"slices"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

var _ = Describe("docker run IMAGE COMMAND in a non-interactive install (#1476)", func() {
	install := func(section map[string]any) (*recordingPluginExecutor, error) {
		app := types.CrossPlatformApp{Name: "tool", Install: []types.InstallOption{{Provider: "docker", Config: section}}}
		legacy := app.ToLegacyAppConfig()
		executor := &recordingPluginExecutor{}
		installer := &PluginBasedInstaller{method: "docker", pluginBootstrap: executor, ctx: context.Background()}
		return executor, installer.InstallPackages(context.Background(), legacy.InstallCommand, legacy.Packages, legacy.Options)
	}
	command := func(command string) map[string]any {
		return map[string]any{"packages": []string{"ghcr.io/corp/app:1"}, "options": map[string]any{"command": command}}
	}

	It("sends one image with its command", func() {
		executor, err := install(command("docker run -d --name web ghcr.io/corp/app:1 serve --port 80 true"))
		Expect(err).NotTo(HaveOccurred())
		Expect(executor.req.Items).To(HaveLen(1))
		var item map[string]any
		Expect(json.Unmarshal(executor.req.Items[0], &item)).To(Succeed())
		Expect(item).To(Equal(map[string]any{
			"id":       "ghcr.io/corp/app:1",
			"packages": []any{"ghcr.io/corp/app:1"},
			"options":  map[string]any{"d": true, "name": "web"},
			"command":  []any{"serve", "--port", "80", "true"},
		}))
	})

	It("still installs every image the packages list names", func() {
		executor, err := install(map[string]any{"packages": []string{"redis:7", "valkey:8"}, "options": map[string]any{"flags": []string{"-d"}}})
		Expect(err).NotTo(HaveOccurred())
		Expect(itemIDs(executor.req)).To(Equal([]string{"redis:7", "valkey:8"}))
	})

	It("refuses a command without docker run that could name either, and hides it", func() {
		executor, err := install(command("ghcr.io/corp/app:1 -e TOKEN=hunter2 true"))
		Expect(err).To(MatchError(And(ContainSubstring("docker run [options] IMAGE [COMMAND...]"), Not(ContainSubstring("hunter2")))))
		Expect(executor.req.Items).To(BeEmpty())
	})

	It("runs the command in the container through the real Docker plugin", func() {
		path := buildPluginBinary(context.Background(), "../../../../packages/package-manager-docker", "docker-plugin")
		recorder := sdktest.NewRecorder(GinkgoT(), "docker")
		installer := &PluginBasedInstaller{method: "docker", pluginBootstrap: v2ProcessExecutor{path: path}, ctx: context.Background()}
		Expect(installer.Install("docker run ghcr.io/corp/app:1 true", nil)).To(Succeed())
		// The plugin probes with docker info first, except as root or a Windows administrator.
		calls := slices.DeleteFunc(recorder.Calls("docker"), func(call sdktest.Call) bool { return call.Args[0] == "info" })
		Expect(calls).To(Equal([]sdktest.Call{{Args: []string{"run", "-d", "ghcr.io/corp/app:1", "true"}}}))
	})
})
