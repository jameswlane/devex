package main_test

import (
	"context"
	"runtime"
	"strings"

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

func expectedDockerCalls(calls ...sdktest.Call) []sdktest.Call {
	if runtime.GOOS == "windows" {
		return calls
	}
	return append([]sdktest.Call{{Args: []string{"info"}}}, calls...)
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

		Expect(recorder.Calls("docker")).To(Equal(expectedDockerCalls(
			sdktest.Call{Args: []string{"pull", "alpine:latest"}},
			sdktest.Call{Args: []string{"rmi", "alpine:latest"}},
		)))
	})
})

var _ = Describe("Docker protocol v2", func() {
	DescribeTable("rejects unexpected names before calling Docker", func(ctx SpecContext, req sdk.Request, message string) {
		recorder := sdktest.NewRecorder(GinkgoT(), "docker")
		for _, dryRun := range []bool{false, true} {
			req.Options.DryRun = dryRun
			_, err := sdktest.RunProvider(ctx, main.NewDockerPlugin(), req)
			Expect(err).To(MatchError(ContainSubstring(message)))
			Expect(recorder.Calls("docker")).To(BeEmpty())
		}
	},
		Entry("list", dockerPkgReq(sdk.CommandList, "redis"), "list takes no arguments"),
		Entry("logs", dockerPkgReq("logs", "web", "db"), "logs takes one container"),
		Entry("images", dockerPkgReq("images", "redis", "nginx"), "images takes at most one repository"),
		Entry("two containers in one item", sdktest.NewRequest("logs").Item(sdk.PackagesItem{ID: "both", Packages: []string{"web", "db"}}).Build(), "logs takes one container"),
		Entry("two repositories in one item", sdktest.NewRequest("images").Item(sdk.PackagesItem{ID: "both", Packages: []string{"redis", "nginx"}}).Build(), "images takes at most one repository"),
	)

	DescribeTable("reports the requested Docker query", func(ctx SpecContext, req sdk.Request, id string, args []string) {
		recorder := sdktest.NewRecorder(GinkgoT(), "docker")
		resp, err := sdktest.RunProvider(ctx, main.NewDockerPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(Equal([]sdk.Result{{Item: id, Status: sdk.StatusInstalled}}))
		Expect(recorder.Calls("docker")).To(ContainElement(sdktest.Call{Args: args}))
	},
		Entry("all containers", dockerPkgReq(sdk.CommandList), "docker", []string{"ps"}),
		Entry("one container", dockerPkgReq("logs", "web"), "web", []string{"logs", "web"}),
		Entry("all images", dockerPkgReq("images"), "docker", []string{"images"}),
		Entry("one repository", sdktest.NewRequest("images").Item(sdk.PackagesItem{ID: "cache", Packages: []string{"redis"}}).Build(), "cache", []string{"images", "redis"}),
	)

	It("queries and removes a named container by name while retaining the image item ID", func(ctx SpecContext) {
		recorder := sdktest.NewRecorder(GinkgoT(), "docker")
		recorder.Script("docker", []string{"ps", "-a", "--format", "{{.Names}}"}, sdktest.Response{Stdout: "postgres16\n"})
		item := sdk.PackagesItem{ID: "postgres:16", Packages: []string{"postgres:16"}, Options: map[string]any{"name": "postgres16"}}
		plugin := main.NewDockerPlugin()
		resp, err := sdktest.RunProvider(ctx, plugin, sdktest.NewRequest(sdk.CommandIsInstalled).Item(item).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
		Expect(resp.Results[0].Item).To(Equal(item.ID))
		_, err = sdktest.RunProvider(ctx, plugin, sdktest.NewRequest(sdk.CommandUninstall).Item(item).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("docker")).To(ContainElements(sdktest.Call{Args: []string{"stop", "postgres16"}}, sdktest.Call{Args: []string{"rm", "postgres16"}}))
	})

	It("does not substitute the image when a named container is absent", func(ctx SpecContext) {
		recorder := sdktest.NewRecorder(GinkgoT(), "docker")
		recorder.Script("docker", []string{"ps", "-a", "--format", "{{.Names}}"}, sdktest.Response{Stdout: "redis\n"})
		item := sdk.PackagesItem{ID: "redis", Packages: []string{"redis"}, Options: map[string]any{"name": "other"}}
		resp, err := sdktest.RunProvider(ctx, main.NewDockerPlugin(), sdktest.NewRequest(sdk.CommandIsInstalled).Item(item).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusNotInstalled))
	})

	It("queries the name docker run assigned when the item also sets a container", func(ctx SpecContext) {
		recorder := sdktest.NewRecorder(GinkgoT(), "docker")
		recorder.Script("docker", []string{"ps", "-a", "--format", "{{.Names}}"}, sdktest.Response{Stdout: "new\n"})
		item := main.DockerItem{Image: "redis", Container: "old", Name: "new"}
		resp, err := sdktest.RunProvider(ctx, main.NewDockerPlugin(), sdktest.NewRequest(sdk.CommandIsInstalled).Item(item).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
	})

	It("treats an empty name option as unset and uses the provider-wide name, as install does", func(ctx SpecContext) {
		recorder := sdktest.NewRecorder(GinkgoT(), "docker")
		recorder.Script("docker", []string{"ps", "-a", "--format", "{{.Names}}"}, sdktest.Response{Stdout: "cache\n"})
		item := sdk.PackagesItem{ID: "redis", Packages: []string{"redis"}, Options: map[string]any{"name": ""}}
		plugin := main.NewDockerPlugin()
		settings := map[string]any{"name": "cache"}
		resp, err := sdktest.RunProvider(ctx, plugin, sdktest.NewRequest(sdk.CommandIsInstalled).Item(item).Settings(settings).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
		_, err = sdktest.RunProvider(ctx, plugin, sdktest.NewRequest(sdk.CommandUninstall).Item(item).Settings(settings).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("docker")).To(ContainElement(sdktest.Call{Args: []string{"rm", "cache"}}))
	})

	It("rejects an invalid explicit container name before invoking Docker", func(ctx SpecContext) {
		recorder := sdktest.NewRecorder(GinkgoT(), "docker")
		item := sdk.PackagesItem{ID: "redis", Packages: []string{"redis"}, Options: map[string]any{"name": "--force"}}
		for _, command := range []string{sdk.CommandIsInstalled, sdk.CommandUninstall} {
			_, err := sdktest.RunProvider(ctx, main.NewDockerPlugin(), sdktest.NewRequest(command).Item(item).Build())
			Expect(err).To(MatchError(ContainSubstring("container name")))
		}
		Expect(recorder.Calls("docker")).To(BeEmpty())
	})

	It("exposes v2 manifest metadata and privileges", func() {
		info := main.NewDockerPlugin().Info()
		Expect(info.APIVersion).To(Equal(sdk.APIVersion))
		Expect(info.Provides).To(ContainElement("docker"))
		Expect(info.Roles).To(BeEmpty())
		// Containers need Docker, so DevEx plans the Docker catalog entry
		// before anything this provider installs (#862).
		Expect(info.Requires).To(Equal([]string{"docker"}))

		// The plugin runs as the invoking user and elevates only the engine
		// commands that need root, so a sudo prompt can reach the terminal.
		Expect(sdk.PluginOperationPrivilege(info, sdktest.NewRequest(sdk.CommandEnsureInstalled).Build())).To(BeNil())
		Expect(sdk.PluginOperationPrivilege(info, sdktest.NewRequest("remove-engine").Build())).To(BeNil())
	})

	It("keys a tagged build result to the request item", func() {
		req := sdktest.NewRequest("build").
			Item(sdk.PackagesItem{ID: ".", Packages: []string{"."}}).
			Settings(map[string]any{"tag": "devex/app:dev"}).
			DryRun(true).
			Build()
		resp, err := sdktest.RunProvider(context.Background(), main.NewDockerPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(1))
		Expect(resp.Results[0].Item).To(Equal("."))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusPlanned))
	})

	It("takes one exec container with its command after -- and keys the result to the item", func() {
		run := func(req sdk.Request) (sdk.Response, error) {
			req.Options.DryRun = true
			return sdktest.RunProvider(context.Background(), main.NewDockerPlugin(), req)
		}
		ambiguous, err := sdk.RequestFromArgs("exec", []string{"demo", "echo", "hello"})
		Expect(err).NotTo(HaveOccurred())
		_, err = run(ambiguous)
		Expect(err).To(MatchError(ContainSubstring("one container")))

		tail, err := sdk.RequestFromArgs("exec", []string{"demo", "--", "echo", "hello"})
		Expect(err).NotTo(HaveOccurred())
		resp, err := run(tail)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(ConsistOf(HaveField("Item", "demo")))

		typed := sdktest.NewRequest("exec").
			Item(map[string]any{"id": "job", "container": "demo", "command": []string{"echo", "hello"}}).
			Build()
		resp, err = run(typed)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(ConsistOf(HaveField("Item", "job")))
	})

	It("refuses a second build context and a command for operations that run none", func() {
		for args, want := range map[string]string{".|./other|--tag=devex/app:dev": "only one build context", "alpine|--|echo": "does not run a command"} {
			args := strings.Split(args, "|")
			command := "build"
			if args[0] == "alpine" {
				command = "pull"
			}
			req, err := sdk.RequestFromArgs(command, args)
			Expect(err).NotTo(HaveOccurred())
			req.Options.DryRun = true
			_, err = sdktest.RunProvider(context.Background(), main.NewDockerPlugin(), req)
			Expect(err).To(MatchError(ContainSubstring(want)), command)
		}
	})

	It("refuses two exec targets and two build contexts, and lets ensure-installed run a command", func() {
		run := func(req sdk.Request) (sdk.Response, error) {
			req.Options.DryRun = true
			return sdktest.RunProvider(context.Background(), main.NewDockerPlugin(), req)
		}
		_, err := run(sdktest.NewRequest("exec").
			Item(map[string]any{"id": "job", "packages": []string{"demo", "other"}, "command": []string{"echo", "hello"}}).
			Build())
		Expect(err).To(MatchError(ContainSubstring("one container, got 2")))

		resp, err := run(sdktest.NewRequest("build").
			Item(map[string]any{"id": "build-job", "tag": "demo:latest"}).
			Settings(map[string]any{"context": "./src"}).
			Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(ConsistOf(HaveField("Item", "build-job")))
		_, err = run(sdktest.NewRequest("build").
			Item(map[string]any{"id": "build-job", "context": "./src", "packages": []string{"one", "two"}}).
			Build())
		Expect(err).To(MatchError(ContainSubstring("only one build context")))

		build, err := sdk.RequestFromArgs("build", []string{"./two", "--context=./one"})
		Expect(err).NotTo(HaveOccurred())
		_, err = run(build)
		Expect(err).To(MatchError(ContainSubstring("two build contexts")))

		ensure, err := sdk.RequestFromArgs(sdk.CommandEnsureInstalled, []string{"alpine", "--", "echo", "hello"})
		Expect(err).NotTo(HaveOccurred())
		_, err = run(ensure)
		Expect(err).NotTo(HaveOccurred())
	})

	It("advertises uninstall's --with-volumes, which decodes from a command line", func() {
		var flags map[string]string
		for _, c := range main.NewDockerPlugin().Info().Commands {
			if c.Name == sdk.CommandUninstall {
				flags = c.Flags
			}
		}
		Expect(flags).To(HaveKey("with-volumes"))
		req, err := sdk.RequestFromArgs(sdk.CommandUninstall, []string{"devex-postgres", "--with-volumes"})
		Expect(err).NotTo(HaveOccurred())
		req.Options.DryRun = true
		_, err = sdktest.RunProvider(context.Background(), main.NewDockerPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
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
		Expect(recorder.Calls("docker")).To(Equal(expectedDockerCalls(
			sdktest.Call{Args: []string{"pull", "postgres:16", "redis:7"}},
		)))
	})

	It("maps item Options into docker run flags", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "docker")
		recorder.Script("docker", []string{"container", "inspect", "--format", "{{.State.Status}}\t{{.Config.Image}}", "postgres16"}, sdktest.Response{
			ExitCode: 1,
			Stderr:   "Error: No such container: postgres16\n",
		})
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
		Expect(recorder.Calls("docker")).To(Equal(expectedDockerCalls(
			sdktest.Call{Args: []string{"container", "inspect", "--format", "{{.State.Status}}\t{{.Config.Image}}", "postgres16"}},
			sdktest.Call{Args: []string{
				"run", "-d",
				"--name", "postgres16",
				"-p", "127.0.0.1:5432:5432",
				"-e", "POSTGRES_HOST_AUTH_METHOD=trust",
				"--restart", "unless-stopped",
				"postgres:16",
			}},
		)))
	})
})
