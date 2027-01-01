package tui

import (
	"context"
	"errors"

	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Interactive winget install", func() {
	type request struct {
		method, command   string
		packages, options []string
		deadline          bool
	}
	var (
		executor  *MockCommandExecutorForStreaming
		installer *StreamingInstaller
		requests  []request
	)

	BeforeEach(func() {
		executor = NewMockCommandExecutorForStreaming()
		installer = NewStreamingInstallerWithExecutor(nil, mocks.NewMockRepository(), context.Background(), executor, getTestSettings())
		DeferCleanup(installer.cancel)
		requests = nil
		original := installPackagesWithPlugin
		installPackagesWithPlugin = func(ctx context.Context, method, command string, packages, options []string) error {
			_, deadline := ctx.Deadline()
			requests = append(requests, request{method, command, packages, options, deadline})
			return nil
		}
		DeferCleanup(func() { installPackagesWithPlugin = original })
	})

	install := func(opt types.InstallOption) error {
		app := types.CrossPlatformApp{Name: "Claude Code"}
		return installer.executeInstallCommand(context.Background(), app, &opt)
	}

	It("sends the package ID to the winget plugin, under the install deadline, instead of running it as a command", func() {
		Expect(install(types.InstallOption{Provider: "winget", Config: map[string]any{"packages": []string{"Anthropic.ClaudeCode"}}})).To(Succeed())
		Expect(requests).To(Equal([]request{{method: "winget", packages: []string{"Anthropic.ClaudeCode"}, deadline: true}}))
		Expect(executor.GetCommands()).To(BeEmpty())
	})

	It("forwards winget catalog scope to the package installer", func() {
		var scope string
		installPackagesWithPlugin = func(ctx context.Context, _ string, _ string, _, _ []string) error {
			scope = installers.ItemScopeForTesting(ctx)
			return nil
		}
		Expect(install(types.InstallOption{Provider: "winget", Scope: "system", Config: map[string]any{"packages": []string{"Google.Chrome"}}})).To(Succeed())
		Expect(scope).To(Equal("system"))
	})
	It("passes structured packages and scope options to the plugin unchanged", func() {
		Expect(install(types.InstallOption{Provider: "winget", Config: map[string]any{"packages": []string{"Docker.DockerDesktop"}, "options": map[string]any{"flags": []string{"--scope=machine"}}}})).To(Succeed())
		Expect(requests).To(Equal([]request{{method: "winget", packages: []string{"Docker.DockerDesktop"}, options: []string{"--scope=machine"}, deadline: true}}))
		Expect(executor.GetCommands()).To(BeEmpty())
	})

	It("returns the plugin's failure", func() {
		installPackagesWithPlugin = func(context.Context, string, string, []string, []string) error { return errors.New("winget exit 1") }
		Expect(install(types.InstallOption{Provider: "winget", Config: map[string]any{"packages": []string{"Ollama.Ollama"}}})).To(MatchError("winget exit 1"))
		Expect(executor.GetCommands()).To(BeEmpty())
	})

	It("reports an unavailable winget plugin without running a command", func() {
		installPackagesWithPlugin = originalInstallPackagesWithPlugin
		Expect(install(types.InstallOption{Provider: "winget", Config: map[string]any{"packages": []string{"Anthropic.ClaudeCode"}}})).To(MatchError(ContainSubstring("package-manager-winget is unavailable")))
		Expect(executor.GetCommands()).To(BeEmpty())
	})

	It("rejects a package manager that has no plugin instead of running its package name (#813)", func() {
		for _, method := range []string{"scoop", "undeclaredpm"} {
			Expect(install(types.InstallOption{Provider: method, Config: map[string]any{"packages": []string{"lazydocker"}}})).To(MatchError(ContainSubstring("unknown provider \"" + method + "\"")))
		}
		Expect(requests).To(BeEmpty())
		Expect(executor.GetCommands()).To(BeEmpty())
	})

	It("sends a newly declared provider's packages to its plugin instead of running them (#865)", func() {
		DeferCleanup(providers.PinForTesting(providers.Provider{Name: "fakepm", Plugin: "package-manager-fakepm", Platforms: []string{"linux"}, CatalogKnown: true}))
		Expect(install(types.InstallOption{Provider: "fakepm", Config: map[string]any{"packages": []string{"fake-tool"}}})).To(Succeed())
		Expect(requests).To(Equal([]request{{method: "fakepm", packages: []string{"fake-tool"}, deadline: true}}))
		Expect(executor.GetCommands()).To(BeEmpty())
	})

	It("sends a dnf package list to the dnf plugin instead of running dnf (#865)", func() {
		Expect(install(types.InstallOption{Provider: "dnf", Config: map[string]any{"packages": []string{"plocate"}}})).To(Succeed())
		Expect(requests).To(Equal([]request{{method: "dnf", packages: []string{"plocate"}, deadline: true}}))
		Expect(executor.GetCommands()).To(BeEmpty())
	})

	DescribeTable("sends the package to the method's plugin instead of running its name as a command (#817)",
		func(method, pkg string) {
			Expect(install(types.InstallOption{Provider: method, Config: map[string]any{"packages": []string{pkg}}})).To(Succeed())
			Expect(requests).To(Equal([]request{{method: method, packages: []string{pkg}, deadline: true}}))
			Expect(executor.GetCommands()).To(BeEmpty())
		},
		Entry("nixpkgs", "nixpkgs", "ripgrep"),
		Entry("nixflake", "nixflake", "github:ghostty-org/ghostty"),
		Entry("pip", "pip", "tldr"),
		Entry("rpm", "rpm", "/tmp/tool.rpm"),
		Entry("mas", "mas", "497799835"),
	)

	It("keeps a newly declared provider's install scope (#865)", func() {
		DeferCleanup(providers.PinForTesting(providers.Provider{Name: "fakepm", Plugin: "package-manager-fakepm", Platforms: []string{"linux"}, CatalogKnown: true}))
		var scope string
		installPackagesWithPlugin = func(ctx context.Context, method, command string, packages, options []string) error {
			scope = installers.ItemScopeForTesting(ctx)
			return nil
		}
		Expect(install(types.InstallOption{Provider: "fakepm", Scope: "user", Config: map[string]any{"packages": []string{"fake-tool"}}})).To(Succeed())
		Expect(scope).To(Equal("user"))
	})

	It("still runs a script method's command", func() {
		Expect(install(types.InstallOption{Provider: "script", Config: map[string]any{"options": map[string]any{"command": "echo hi"}}})).To(Succeed())
		Expect(executor.GetCommands()).To(ContainElement(ContainSubstring("echo hi")))
	})
})

var originalInstallPackagesWithPlugin = installPackagesWithPlugin
