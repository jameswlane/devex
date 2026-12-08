package config_test

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

func linuxApp(name, method, command string, deps ...string) types.CrossPlatformApp {
	cfg := map[string]any{}
	if command != "" {
		cfg["packages"] = []string{command}
	}
	return types.CrossPlatformApp{
		Name:      name,
		DependsOn: deps,
		Install: []types.InstallOption{{
			Provider:  method,
			Platforms: []string{"linux"},
			Config:    cfg,
		}},
	}
}

var _ = Describe("Application graph validation", func() {
	It("accepts supported and planned install methods", func() {
		apps := []types.CrossPlatformApp{
			linuxApp("git", "apt", "git"),
			{Name: "Terminal", Install: []types.InstallOption{{Provider: "chocolatey", Platforms: []string{"windows"}, Config: map[string]any{"packages": []string{"microsoft-windows-terminal"}}}}},
		}
		Expect(config.ValidateApplicationGraph(apps)).To(BeEmpty())
		Expect(config.ClassifyInstallMethod("apt")).To(Equal(config.MethodSupported))
		Expect(config.ClassifyInstallMethod("chocolatey")).To(Equal(config.MethodPlanned))
		Expect(config.ClassifyInstallMethod("winget")).To(Equal(config.MethodSupported))
		Expect(config.ClassifyInstallMethod("aptt")).To(Equal(config.MethodUnknown))
	})

	It("rejects methods incompatible with the declared platform while accepting offline options", func() {
		bad := types.CrossPlatformApp{Name: "git", Install: []types.InstallOption{{Provider: "apt", Platforms: []string{"macos"}, Config: map[string]any{"packages": []string{"git"}}}}}
		Expect(config.ValidateApplicationGraph([]types.CrossPlatformApp{bad})).To(ContainElement(And(HaveField("Field", "install[0].provider"), HaveField("Message", ContainSubstring("incompatible")))))
		good := linuxApp("git", "apt", "git")
		good.Install = append(good.Install,
			types.InstallOption{Provider: "brew", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"git"}}},
			types.InstallOption{Provider: "pip", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"git"}}},
		)
		Expect(config.ValidateApplicationGraph([]types.CrossPlatformApp{good})).To(BeEmpty())
	})

	It("reports unknown install methods across all options with their location", func() {
		app := linuxApp("bat", "aptt", "bat")
		app.Install = append(app.Install, types.InstallOption{Provider: "dnff", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"bat"}}})

		errs := config.ValidateApplicationGraph([]types.CrossPlatformApp{app})

		Expect(errs).To(HaveLen(2))
		Expect(errs[0].Error()).To(And(ContainSubstring(`unknown install method "aptt"`), ContainSubstring("bat"), ContainSubstring("install[0].provider")))
		Expect(errs[1].Error()).To(ContainSubstring("install[1].provider"))
	})

	It("detects cycles spanning all-platform and OS-specific applications", func() {
		apps := []types.CrossPlatformApp{
			{Name: "A", DependsOn: []string{"B"}, Install: []types.InstallOption{{Provider: "mise", Config: map[string]any{"tools": []any{map[string]any{"tool": "a"}}}}}},
			linuxApp("B", "apt", "b", "A"),
		}
		Expect(config.ValidateApplicationGraph(apps)).To(ContainElement(HaveField("Message", ContainSubstring("A -> B -> A"))))
	})

	It("reports conflicts by name and package alias only on overlapping platforms", func() {
		a := linuxApp("A", "apt", "a")
		a.Conflicts = []string{"b-package"}
		b := linuxApp("B", "apt", "b-package")
		Expect(config.ValidateApplicationGraph([]types.CrossPlatformApp{a, b})).To(ContainElement(And(HaveField("Field", "conflicts[0]"), HaveField("Message", ContainSubstring("remove one application")))))
		b.Install = []types.InstallOption{{Provider: "brew", Platforms: []string{"macos"}, Config: map[string]any{"packages": []string{"b-package"}}}}
		Expect(config.ValidateApplicationGraph([]types.CrossPlatformApp{a, b})).To(BeEmpty())
		b.Install = append(b.Install, types.InstallOption{Provider: "mise", Config: map[string]any{"tools": []any{map[string]any{"tool": "b-package"}}}})
		Expect(config.ValidateApplicationGraph([]types.CrossPlatformApp{a, b})).NotTo(BeEmpty())
	})

	It("reports a dependency cycle once, with its path", func() {
		apps := []types.CrossPlatformApp{
			linuxApp("A", "apt", "a", "B"),
			linuxApp("B", "apt", "b", "C"),
			linuxApp("C", "apt", "c", "A"),
		}

		errs := config.ValidateApplicationGraph(apps)

		Expect(errs).To(HaveLen(1))
		Expect(errs[0].Error()).To(ContainSubstring("dependency cycle: A -> B -> C -> A"))
	})

	It("resolves dependencies by single-word install command", func() {
		apps := []types.CrossPlatformApp{
			linuxApp("GitHub CLI", "apt", "gh", "git"),
			linuxApp("Git", "apt", "git", "gh"),
		}
		Expect(config.ValidateApplicationGraph(apps)).To(ContainElement(
			HaveField("Message", ContainSubstring("dependency cycle")),
		))
	})

	It("treats dependencies that are not applications as native packages", func() {
		apps := []types.CrossPlatformApp{linuxApp("Neovim", "apt", "neovim", "curl", "apt")}
		Expect(config.ValidateApplicationGraph(apps)).To(BeEmpty())
	})

	It("doesn't treat a manager named in an app's own install command as a self-dependency", func() {
		apps := []types.CrossPlatformApp{
			linuxApp("Zen Browser", "flatpak", "io.github.zen_browser.zen", "flatpak"),
			linuxApp("flatpak", "apt", "flatpak"),
		}
		Expect(config.ValidateApplicationGraph(apps)).To(BeEmpty())
	})

	It("validates config file marker conditions, including theme files", func() {
		app := linuxApp("Neovim", "apt", "neovim")
		app.Install[0].ConfigFiles = []types.ConfigFile{{Source: "source", Destination: "destination", RequiresAny: []string{""}}}
		app.Install[0].Themes = []types.Theme{{Files: []types.ConfigFile{{Source: "source", Destination: "destination", RequiresAny: []string{"../outside"}}}}}

		errs := config.ValidateApplicationGraph([]types.CrossPlatformApp{app})

		Expect(errs).To(ContainElements(
			And(HaveField("Field", "install[0].config_files[0].requires_any[0]"), HaveField("Message", ContainSubstring("empty"))),
			And(HaveField("Field", "install[0].themes[0].files[0].requires_any[0]"), HaveField("Message", ContainSubstring("traversal"))),
		))
		app.Install[0].ConfigFiles[0].RequiresAny = []string{"~/.config/nvim/lazy-lock.json"}
		app.Install[0].Themes[0].Files[0].RequiresAny = []string{"~/.config/nvim/lua/config/lazy.lua"}
		Expect(config.ValidateApplicationGraph([]types.CrossPlatformApp{app})).To(BeEmpty())
	})

	It("validates that sandbox_prerequisites resolve to catalog applications", func() {
		bwrap := linuxApp("Bubblewrap", "apt", "bubblewrap")
		agent := linuxApp("Claude Code", "curlpipe", "")
		agent.Install[0].Config = map[string]any{"options": map[string]any{"url": "https://claude.ai/install.sh"}}
		agent.Install[0].SandboxPrerequisites = []string{"Bubblewrap", "missing-prereq", "", "Claude Code"}

		errs := config.ValidateApplicationGraph([]types.CrossPlatformApp{bwrap, agent})

		Expect(errs).To(ContainElements(
			And(HaveField("Field", "install[0].sandbox_prerequisites[1]"), HaveField("Message", ContainSubstring(`unknown sandbox prerequisite "missing-prereq"`))),
			And(HaveField("Field", "install[0].sandbox_prerequisites[2]"), HaveField("Message", ContainSubstring("must not be empty"))),
			And(HaveField("Field", "install[0].sandbox_prerequisites[3]"), HaveField("Message", ContainSubstring("cannot list itself"))),
		))
		Expect(errs).To(HaveLen(3))

		agent.Install[0].SandboxPrerequisites = []string{"bubblewrap"}
		Expect(config.ValidateApplicationGraph([]types.CrossPlatformApp{bwrap, agent})).To(BeEmpty())
	})
})
