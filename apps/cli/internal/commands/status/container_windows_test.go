package status

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

var _ = Describe("Container status on Windows", func() {
	It("never probes docker context or runs sudo on permission denied", func() {
		rec := sdktest.NewRecorder(GinkgoT(), "docker")
		rec.Script("docker", []string{"version", "--format", "{{.Server.Version}}"}, sdktest.Response{
			ExitCode: 1,
			Stderr:   "permission denied while trying to connect to the docker API\n",
		})
		rec.Script("docker", []string{"context", "inspect", "--format", "{{.Endpoints.docker.Host}}"}, sdktest.Response{
			Stdout: "unix:///var/run/docker.sock\n",
		})
		rec.Fallback("sudo", sdktest.Response{Stdout: "27.0.0\n"})

		works, err := DockerEngineWorks(context.Background())
		Expect(works).To(BeFalse())
		Expect(err).To(MatchError(ContainSubstring("permission denied")))
		Expect(rec.Calls("sudo")).To(BeEmpty())
		Expect(rec.Calls("docker")).To(HaveLen(1))

		rec.Script("docker", []string{"container", "inspect", "--format", "{{.State.Status}}", "--", "cache"}, sdktest.Response{
			ExitCode: 1,
			Stderr:   "permission denied while trying to connect to the docker API\n",
		})
		app := &types.AppConfig{
			BaseConfig:     types.BaseConfig{Name: "Redis"},
			InstallMethod:  "docker",
			ProviderConfig: map[string]any{"options": map[string]any{"flags": []any{"-d", "--name=cache"}}},
		}
		Expect(RunHealthCheck(context.Background(), app)).To(ContainSubstring("permission denied"))
		Expect(rec.Calls("sudo")).To(BeEmpty())
	})
})
