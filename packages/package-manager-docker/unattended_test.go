package main_test

import (
	"context"

	main "github.com/jameswlane/devex/packages/package-manager-docker"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func dockerPkgReq(cmd string, targets ...string) sdk.Request {
	b := sdktest.NewRequest(cmd)
	for _, t := range targets {
		b.Item(sdk.PackagesItem{ID: t, Packages: []string{t}})
	}
	return b.Build()
}

var _ = Describe("Unattended Docker execution", func() {
	It("pulls and removes images with exact argv and closed stdin", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "docker")
		sdktest.CloseStdin(GinkgoT())
		GinkgoT().Setenv("DEVEX_UNATTENDED", "1")
		plugin := main.NewDockerPlugin()

		_, err := sdktest.RunProvider(context.Background(), plugin, dockerPkgReq("pull", "alpine:latest"))
		Expect(err).To(Succeed())
		_, err = sdktest.RunProvider(context.Background(), plugin, dockerPkgReq("rmi", "alpine:latest"))
		Expect(err).To(Succeed())

		Expect(recorder.Calls("docker")).To(Equal([]sdktest.Call{
			{Args: []string{"info"}},
			{Args: []string{"pull", "alpine:latest"}},
			{Args: []string{"rmi", "alpine:latest"}},
		}))
	})
})

var _ = Describe("Docker protocol v2", func() {
	It("exposes v2 manifest metadata and privileges", func() {
		info := main.NewDockerPlugin().Info()
		Expect(info.APIVersion).To(Equal(sdk.APIVersion))
		Expect(info.Provides).To(ContainElement("docker"))
		Expect(info.Roles).To(ContainElement("package-manager"))

		Expect(sdk.PluginOperationPrivilege(info, sdktest.NewRequest(sdk.CommandEnsureInstalled).Build()).Scope).To(Equal(sdk.ScopeSystem))
		Expect(sdk.PluginOperationPrivilege(info, sdktest.NewRequest("remove-engine").Build()).Scope).To(Equal(sdk.ScopeSystem))
	})

	It("refuses unsupported protocol versions", func() {
		req := sdktest.NewRequest("pull").
			APIVersion(1).
			Item(sdk.PackagesItem{ID: "alpine:latest", Packages: []string{"alpine:latest"}}).
			Build()
		_, err := sdktest.RunProvider(context.Background(), main.NewDockerPlugin(), req)
		Expect(err).To(HaveOccurred())
	})

	It("serves schema for items and settings", func() {
		resp, err := sdktest.RunProvider(context.Background(), main.NewDockerPlugin(), sdktest.NewRequest(sdk.CommandSchema).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(1))
	})

	It("reports planned results on dry-run without invoking docker", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "docker")
		req := sdktest.NewRequest(sdk.CommandInstall).
			Item(main.DockerItem{Image: "postgres:16", Name: "pg16"}).
			Item(main.DockerItem{Image: "redis:7", Name: "redis7"}).
			DryRun(true).
			Build()

		resp, err := sdktest.RunProvider(context.Background(), main.NewDockerPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(2))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusPlanned))
		Expect(resp.Results[1].Status).To(Equal(sdk.StatusPlanned))
		Expect(recorder.Calls("docker")).To(BeEmpty())
	})

	It("returns per-item installed and not_installed statuses with exit 0 for is-installed", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "docker")
		recorder.Script("docker", []string{"ps", "-a", "--format", "{{.Names}}"}, sdktest.Response{Stdout: "postgres16\n"})

		resp, err := sdktest.RunProvider(context.Background(), main.NewDockerPlugin(), dockerPkgReq(sdk.CommandIsInstalled, "postgres16", "redis7"))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(2))
		Expect(resp.Results[0].Item).To(Equal("postgres16"))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
		Expect(resp.Results[1].Item).To(Equal("redis7"))
		Expect(resp.Results[1].Status).To(Equal(sdk.StatusNotInstalled))
	})

	It("supports upgrade by pulling requested images", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "docker")
		resp, err := sdktest.RunProvider(context.Background(), main.NewDockerPlugin(), dockerPkgReq(sdk.CommandUpgrade, "postgres:16", "redis:7"))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(2))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusUpgraded))
		Expect(resp.Results[1].Status).To(Equal(sdk.StatusUpgraded))
		Expect(recorder.Calls("docker")).To(Equal([]sdktest.Call{
			{Args: []string{"info"}},
			{Args: []string{"pull", "postgres:16", "redis:7"}},
		}))
	})

	It("maps item Options into docker run flags", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "docker")
		req := sdktest.NewRequest(sdk.CommandInstall).
			Item(sdk.PackagesItem{
				ID:       "postgres:16",
				Packages: []string{"postgres:16"},
				Options: map[string]any{
					"name":    "postgres16",
					"restart": "unless-stopped",
					"port":    "127.0.0.1:5432:5432",
					"env":     "POSTGRES_HOST_AUTH_METHOD=trust",
				},
			}).
			Build()

		resp, err := sdktest.RunProvider(context.Background(), main.NewDockerPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(1))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
		Expect(recorder.Calls("docker")).To(Equal([]sdktest.Call{
			{Args: []string{"info"}},
			{Args: []string{
				"run", "-d",
				"--name", "postgres16",
				"-p", "127.0.0.1:5432:5432",
				"-e", "POSTGRES_HOST_AUTH_METHOD=trust",
				"--restart", "unless-stopped",
				"postgres:16",
			}},
		}))
	})
})
