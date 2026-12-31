package commands

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/templateexec"
	"github.com/jameswlane/devex/apps/cli/internal/templates"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
)

// requestRecorder records the requests template steps send to plugins.
type requestRecorder struct{ requests []sdk.Request }

func (r *requestRecorder) RunPlugin(_ context.Context, _ string, req sdk.Request, _ templateexec.PluginExecOptions) (sdk.Response, error) {
	r.requests = append(r.requests, req)
	return sdk.Response{}, nil
}

var _ = Describe("Real catalog app refs in template plans on Ubuntu 24.04 amd64 (#697)", func() {
	var (
		homeDir  string
		settings config.CrossPlatformSettings
	)

	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{
			OS:               "linux",
			Distribution:     "ubuntu",
			DistributionLike: []string{"debian"},
			Version:          "24.04",
			Architecture:     "amd64",
		}))
		DeferCleanup(types.PinCatalogArchForTesting("amd64"))

		homeDir = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), homeDir)
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", "")
		GinkgoT().Setenv("DEVEX_ENV", "dev")

		base := config.CrossPlatformSettings{HomeDir: homeDir}
		Expect(config.WriteDefaultConfig(base.GetConfigDir())).To(Succeed())

		loaded, err := config.LoadCrossPlatformSettingsContext(context.Background(), homeDir)
		Expect(err).NotTo(HaveOccurred())
		settings = loaded
	})

	planTemplateID := func(idOrPath string, present ...string) *templates.ExecutionPlan {
		GinkgoHelper()
		planner := newTemplatePlanner(templates.NewTemplateManager(homeDir), settings, nil, nil)
		planner.System = map[string]string{"os": "linux", "arch": "amd64"}
		planner.LookPath = func(file string) (string, error) {
			if slices.Contains(present, file) {
				return "/usr/bin/" + file, nil
			}
			return "", exec.ErrNotFound
		}
		plan, err := planner.Plan(context.Background(), idOrPath, templates.PlanOptions{
			Action:       templates.LifecycleInstall,
			InputOptions: templates.InputResolverOptions{NonInteractive: true},
		})
		Expect(err).NotTo(HaveOccurred())
		return plan
	}

	planTemplate := func(content string, present ...string) *templates.ExecutionPlan {
		GinkgoHelper()
		path := filepath.Join(GinkgoT().TempDir(), "template.yaml")
		Expect(os.WriteFile(path, []byte(content), 0o600)).To(Succeed())
		return planTemplateID(path, present...)
	}

	stepByID := func(plan *templates.ExecutionPlan, id string) templates.PlannedStep {
		GinkgoHelper()
		for _, s := range plan.Steps {
			if s.ID == id {
				return s
			}
		}
		Fail("expected step " + id + " in plan")
		return templates.PlannedStep{}
	}

	stepIDs := func(plan *templates.ExecutionPlan) []string {
		ids := make([]string, 0, len(plan.Steps))
		for _, s := range plan.Steps {
			ids = append(ids, s.ID)
		}
		return ids
	}

	It("plans Claude Code with curlpipe url, user scope, and Bubblewrap/socat sandbox prerequisites", func() {
		spec := `schema_version: devex.template/v1
id: claude-only
name: Claude Only
version: 1.0.0
lifecycle:
  install:
    - id: claude-code
      app:
        ref: claude-code
`
		plan := planTemplate(spec)
		ids := stepIDs(plan)
		Expect(ids).To(ConsistOf("requires-curl", "requires-bubblewrap", "requires-socat", "claude-code"))
		Expect(ids[len(ids)-1]).To(Equal("claude-code"))

		claude := stepByID(plan, "claude-code")
		Expect(claude.Request.Plugin).To(Equal("package-manager-curlpipe"))
		Expect(claude.App).NotTo(BeNil())
		Expect(claude.App.DownloadURL()).To(Equal("https://claude.ai/install.sh"))
		Expect(claude.App.InstallScope).To(Equal("user"))
		Expect(claude.DependsOn).To(ConsistOf("requires-curl", "requires-bubblewrap", "requires-socat"))
		Expect(plan.CommandProbes).To(HaveKeyWithValue("bwrap", false))
		Expect(plan.CommandProbes).To(HaveKeyWithValue("socat", false))

		// When curl, bwrap and socat are already on PATH, all prerequisites are skipped and recorded in CommandProbes.
		installedPlan := planTemplate(spec, "curl", "bwrap", "socat")
		Expect(stepIDs(installedPlan)).To(Equal([]string{"claude-code"}))
		Expect(installedPlan.CommandProbes).To(HaveKeyWithValue("curl", true))
		Expect(installedPlan.CommandProbes).To(HaveKeyWithValue("bwrap", true))
		Expect(installedPlan.CommandProbes).To(HaveKeyWithValue("socat", true))
		Expect(installedPlan.SkippedSteps).To(ConsistOf(
			templates.SkippedStep{ID: "requires-curl", Reason: "curl is already installed"},
			templates.SkippedStep{ID: "requires-bubblewrap", Reason: "Bubblewrap is already installed"},
			templates.SkippedStep{ID: "requires-socat", Reason: "socat is already installed"},
		))
	})

	It("plans Ollama as hook-driven curlpipe with zstd dependency", func() {
		spec := `schema_version: devex.template/v1
id: ollama-only
name: Ollama Only
version: 1.0.0
lifecycle:
  install:
    - id: ollama
      app:
        ref: ollama
`
		plan := planTemplate(spec)
		Expect(stepIDs(plan)).To(ConsistOf("requires-curl", "requires-zstd", "ollama"))
		Expect(stepIDs(plan)[len(plan.Steps)-1]).To(Equal("ollama"))
		ollama := stepByID(plan, "ollama")
		Expect(ollama.App).NotTo(BeNil())
		Expect(ollama.App.IsHookDrivenCurlpipe()).To(BeTrue())
		Expect(ollama.DependsOn).To(ConsistOf("requires-curl", "requires-zstd"))
		Expect(plan.CommandProbes).To(HaveKeyWithValue("zstd", false))

		// When curl and zstd are already on PATH, both are skipped and recorded in CommandProbes.
		installedPlan := planTemplate(spec, "curl", "zstd")
		Expect(stepIDs(installedPlan)).To(Equal([]string{"ollama"}))
		Expect(installedPlan.CommandProbes).To(HaveKeyWithValue("curl", true))
		Expect(installedPlan.CommandProbes).To(HaveKeyWithValue("zstd", true))
		Expect(installedPlan.SkippedSteps).To(ConsistOf(
			templates.SkippedStep{ID: "requires-curl", Reason: "curl is already installed"},
			templates.SkippedStep{ID: "requires-zstd", Reason: "zstd is already installed"},
		))
	})

	It("installs Redis with the image and run flags, not the docker run command words", func() {
		plan := planTemplate(`schema_version: devex.template/v1
id: redis-ref
name: Redis Ref
version: 1.0.0
lifecycle:
  install:
    - id: redis
      app:
        ref: Redis
`, "docker")
		executor := &requestRecorder{}
		_, err := (templateexec.PluginStepExecutor{PluginExecutor: executor}).ExecuteStep(context.Background(), stepByID(plan, "redis"))
		Expect(err).NotTo(HaveOccurred())
		Expect(executor.requests).To(HaveLen(1))
		Expect(executor.requests[0].Items).To(HaveLen(1))

		app, err := settings.GetApplicationByName("Redis")
		Expect(err).NotTo(HaveOccurred())
		direct, err := installers.PackageInstallRequest(app.InstallMethod, app.InstallCommand, app.Packages, app.Options)
		Expect(err).NotTo(HaveOccurred())
		Expect(executor.requests[0].Items).To(Equal(direct.Items))
		var item sdk.PackagesItem
		Expect(json.Unmarshal(executor.requests[0].Items[0], &item)).To(Succeed())
		Expect(item.Packages).To(Equal([]string{"redis:7"}))
		Expect(item.Options).To(HaveKeyWithValue("name", "redis"))
	})

	DescribeTable("installs a directory template's Docker app with its image and run flags",
		func(dockerSection string) {
			dir := filepath.Join(devexpaths.ForHome(homeDir).Config, "templates", "docker-app")
			Expect(os.MkdirAll(dir, 0o750)).To(Succeed())
			Expect(os.WriteFile(filepath.Join(dir, "manifest.yaml"), []byte("id: docker-app\nname: Docker App\nversion: 1.0.0\n"), 0o600)).To(Succeed())
			Expect(os.WriteFile(filepath.Join(dir, "applications.yaml"), []byte(`applications:
  - name: cache
    description: Cache
    category: database
    install:
      - provider: docker
        docker:
`+dockerSection), 0o600)).To(Succeed())

			plan := planTemplateID("docker-app", "docker")
			executor := &requestRecorder{}
			_, err := (templateexec.PluginStepExecutor{PluginExecutor: executor}).ExecuteStep(context.Background(), stepByID(plan, "cache"))
			Expect(err).NotTo(HaveOccurred())
			Expect(executor.requests).To(HaveLen(1))
			Expect(executor.requests[0].Items).To(HaveLen(1))
			var item sdk.PackagesItem
			Expect(json.Unmarshal(executor.requests[0].Items[0], &item)).To(Succeed())
			Expect(item.Packages).To(Equal([]string{"redis:7"}))
			Expect(item.Options).To(HaveKeyWithValue("name", "cache"))
		},
		Entry("from packages and options", "          packages: [redis:7]\n          options: {flags: [-d, --name=cache]}\n"),
		Entry("from a docker run command", "          options: {command: docker run -d --name cache redis:7}\n"),
	)

	It("plans LM Studio with the deb URL on Ubuntu 24.04 amd64", func() {
		spec := `schema_version: devex.template/v1
id: lm-studio-only
name: LM Studio Only
version: 1.0.0
lifecycle:
  install:
    - id: lm-studio
      app:
        ref: lm-studio
`
		plan := planTemplate(spec)
		Expect(stepIDs(plan)).To(Equal([]string{"lm-studio"}))
		lm := stepByID(plan, "lm-studio")
		Expect(lm.Request.Plugin).To(Equal("package-manager-deb"))
		Expect(lm.App).NotTo(BeNil())
		Expect(lm.App.DownloadURL()).To(Equal("https://lmstudio.ai/download/latest/linux/x64?format=deb"))
	})

	It("resolves mise tool and npm package dependency aliases in template app steps (#1400)", func() {
		probePath := filepath.Join(settings.GetUserConfigDir(), "applications", "ai-agents", "probe.yaml")
		Expect(os.MkdirAll(filepath.Dir(probePath), 0o750)).To(Succeed())
		Expect(os.WriteFile(probePath, []byte(`name: Probe Agent
description: Probe
category: AI Coding Agents
depends_on:
  - codex
install:
  - provider: apt
    platforms: [linux]
    apt:
      packages: [probe]
`), 0o600)).To(Succeed())
		loaded, err := config.LoadCrossPlatformSettingsContext(context.Background(), homeDir)
		Expect(err).NotTo(HaveOccurred())
		settings = loaded

		spec := `schema_version: devex.template/v1
id: probe-only
name: Probe Only
version: 1.0.0
lifecycle:
  install:
    - id: probe
      app:
        ref: Probe Agent
`
		plan := planTemplate(spec, "curl", "bwrap")
		Expect(stepIDs(plan)).To(Equal([]string{"requires-codex-cli", "probe"}))
		probe := stepByID(plan, "probe")
		Expect(probe.DependsOn).To(ContainElement("requires-codex-cli"))

		// A step's own ref, which an uninstall step uses too, stays exact.
		planner := newTemplatePlanner(nil, settings, nil, nil)
		_, err = planner.AppResolver.ResolveTemplateApp("@openai/codex")
		Expect(err).To(HaveOccurred())
	})
})
