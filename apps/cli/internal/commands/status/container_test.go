package status

import (
	"context"
	"os"
	"path/filepath"
	"runtime"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var _ = Describe("Container health", func() {
	redis := func(config map[string]any) *types.AppConfig {
		return &types.AppConfig{BaseConfig: types.BaseConfig{Name: "Redis"}, InstallMethod: "docker", ProviderConfig: config}
	}
	named := map[string]any{"options": map[string]any{"flags": []any{"-d", "--name=cache"}}}

	DescribeTable("finds the container's name", func(app *types.AppConfig, want string) {
		Expect(containerName(app)).To(Equal(want))
	},
		Entry("in the catalog's flags", redis(named), "cache"),
		Entry("in a separate flag value", redis(map[string]any{"options": map[string]any{"flags": []any{"--name", "cache"}}}), "cache"),
		Entry("in the item", redis(map[string]any{"name": "cache"}), "cache"),
		Entry("in the item's options", redis(map[string]any{"options": map[string]any{"name": "cache"}}), "cache"),
		Entry("in an install command", &types.AppConfig{InstallMethod: "docker", InstallCommand: "docker run -d --name cache redis:7"}, "cache"),
		Entry("nowhere", redis(map[string]any{"packages": []any{"redis:7"}}), ""),
	)

	// denied is a docker that may not use the socket; endpoint answers which one it is.
	denied := func(endpoint string) string {
		return `if [ "$1" = context ]; then ` + endpoint + `; exit; fi
echo 'permission denied while trying to connect to the docker API' >&2; exit 1`
	}

	DescribeTable("asks Docker for its state", func(docker, sudo, want string) {
		if runtime.GOOS == "windows" {
			Skip("POSIX command fixtures")
		}
		bin := GinkgoT().TempDir()
		for name, body := range map[string]string{"docker": docker, "sudo": sudo} {
			Expect(os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o700)).To(Succeed()) //nolint:gosec // the fake command must be executable
		}
		GinkgoT().Setenv("PATH", bin)
		Expect(RunHealthCheck(context.Background(), redis(named))).To(Equal(want))
	},
		Entry("running", "echo running", "exit 9", "healthy"),
		Entry("restarting", "echo restarting", "exit 9", "container cache is not running (restarting)"),
		Entry("socket access only through sudo", denied(`echo unix:///run/user/1000/docker.sock`),
			`[ "$1 $2 $3 $4 $5" = "-n docker --host unix:///run/user/1000/docker.sock container" ] && echo exited`, "container cache is not running (exited)"),
		Entry("a remote daemon that sudo can't reach", denied(`echo ssh://build`), "echo exited",
			"could not check container cache: permission denied while trying to connect to the docker API"),
		Entry("an unknown daemon", denied(`exit 1`), "echo exited",
			"could not check container cache: permission denied while trying to connect to the docker API"),
		Entry("no answer", "echo 'daemon is gone' >&2; exit 1", "exit 9", "could not check container cache: daemon is gone"),
	)

	It("keeps Docker's own error when there is no sudo", func() {
		if runtime.GOOS == "windows" {
			Skip("POSIX command fixtures")
		}
		bin := GinkgoT().TempDir()
		docker := filepath.Join(bin, "docker")
		Expect(os.WriteFile(docker, []byte("#!/bin/sh\n"+denied(`echo unix:///var/run/docker.sock`)+"\n"), 0o600)).To(Succeed())
		executable := os.FileMode(0o700)
		Expect(os.Chmod(docker, executable)).To(Succeed())
		GinkgoT().Setenv("PATH", bin)
		works, err := DockerEngineWorks(context.Background())
		Expect(works).To(BeFalse())
		Expect(err).To(MatchError(ContainSubstring("permission denied")))
	})

	It("finds no engine on a host without Docker", func() {
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())
		works, err := DockerEngineWorks(context.Background())
		Expect(works).To(BeFalse())
		Expect(err).NotTo(HaveOccurred())
	})

	It("does not expect a container that is no service to keep running", func() {
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())
		app := redis(named)
		app.Name = "Hello World"
		Expect(RunHealthCheck(context.Background(), app)).To(Equal("healthy"))
	})
})
