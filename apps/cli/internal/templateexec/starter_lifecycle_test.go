package templateexec_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
	"sort"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/templateexec"
	"github.com/jameswlane/devex/apps/cli/internal/templates"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

type staticAppResolver map[string]*types.AppConfig

func (r staticAppResolver) ResolveTemplateApp(ref string) (*types.AppConfig, error) {
	return r[ref], nil
}

// The shipped starters run end to end against a recording plugin executor and
// a real bbolt state store: install records resources, and maintain, status
// and remove act on those recorded resources without any answers.
var _ = Describe("Shipped starter lifecycles with a fake plugin executor", func() {
	var (
		store    *state.BoltStore
		plugins  *recordingPluginExecutor
		execRT   *templateexec.ExecutionRuntime
		lookPath func(string) (string, error)
		planWith func(id string, action templates.LifecycleAction, goos string, answers []string, known map[string]templates.ResourceDeclaration) templates.ExecutionPlan
	)

	BeforeEach(func() {
		homeDir := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), homeDir)
		lookPath = func(string) (string, error) { return "", exec.ErrNotFound }

		var err error
		store, err = state.OpenBoltStore(filepath.Join(GinkgoT().TempDir(), "state.db"), 0o600)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(store.Close)
		plugins = &recordingPluginExecutor{}
		execRT = templateexec.NewExecutionRuntime(store, plugins)
		dockerApp := &types.AppConfig{
			BaseConfig:    types.BaseConfig{Name: "Docker", Category: "Development Tools"},
			InstallMethod: "apt",
			Packages:      []string{"docker-ce", "docker-ce-cli", "containerd.io", "docker-buildx-plugin", "docker-compose-plugin"},
			ProviderConfig: map[string]any{
				"packages": []string{"docker-ce", "docker-ce-cli", "containerd.io", "docker-buildx-plugin", "docker-compose-plugin"},
			},
		}
		planWith = func(id string, action templates.LifecycleAction, goos string, answers []string, known map[string]templates.ResourceDeclaration) templates.ExecutionPlan {
			planner := templates.TemplatePlanner{
				Manager: templates.NewTemplateManager(GinkgoT().TempDir()),
				AppResolver: staticAppResolver{"Docker": dockerApp, "mise": {
					BaseConfig:     types.BaseConfig{Name: "mise", Category: "Development Tools"},
					InstallMethod:  types.InstallMethodPlugin,
					InstallCommand: "package-manager-mise ensure-installed",
				}},
				PluginAvailable: func(context.Context, string) bool { return true },
				AppPresent:      func(name, _ string, found bool) bool { return found || name == types.HomebrewApp },
				System:          map[string]string{"os": goos},
				LookPath:        lookPath,
			}
			plan, err := planner.Plan(context.Background(), id, templates.PlanOptions{
				Action:          action,
				InputOptions:    templates.InputResolverOptions{Answers: answers, NonInteractive: true},
				KnownResources:  known,
				ValidatePlugins: true,
			})
			Expect(err).NotTo(HaveOccurred())
			return *plan
		}
	})

	execute := func(plan templates.ExecutionPlan) *templateexec.ExecutionResult {
		plugins.calls = nil
		result, err := execRT.Execute(context.Background(), plan, templateexec.ExecuteOptions{Concurrency: 4})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.StepsExecuted).To(Equal(len(plan.Steps)))
		return result
	}

	callsOf := func() [][]string {
		calls := make([][]string, 0, len(plugins.calls))
		for _, call := range plugins.calls {
			row := []string{call.name, call.req.Command}
			for _, raw := range call.req.Items {
				var item sdk.PackagesItem
				Expect(json.Unmarshal(raw, &item)).To(Succeed())
				row = append(row, item.ID)
			}
			if len(call.req.Settings) > 0 {
				var settings map[string]any
				Expect(json.Unmarshal(call.req.Settings, &settings)).To(Succeed())
				keys := make([]string, 0, len(settings))
				for k := range settings {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				for _, k := range keys {
					row = append(row, fmt.Sprintf("%s=%v", k, settings[k]))
				}
			}
			calls = append(calls, row)
		}
		return calls
	}

	recorded := func(runID string) map[string]templates.ResourceDeclaration {
		resources, err := store.ListResourcesByRun(context.Background(), runID)
		Expect(err).NotTo(HaveOccurred())
		known := map[string]templates.ResourceDeclaration{}
		for _, resource := range resources {
			known[resource.StepID] = templates.ResourceDeclaration{
				Type: resource.Type, Name: resource.Name, ExternalID: resource.ExternalID, Metadata: resource.Metadata,
			}
		}
		return known
	}

	It("runs the data science containers and maintains the recorded image", func() {
		install := execute(planWith("data-science", templates.LifecycleInstall, "linux", []string{"components=jupyter,mlflow", "notebook_stack=datascience", "jupyter_port=9999"}, nil))
		Expect(callsOf()).To(ContainElements(
			[]string{"package-manager-apt", "install", "Docker"},
			[]string{"package-manager-docker", "ensure-installed", "add_user=true"},
			[]string{"package-manager-docker", "install", "quay.io/jupyter/datascience-notebook:lab-4.6.6", "detach=true", "name=devex-jupyter", "port=127.0.0.1:9999:8888", "restart=unless-stopped", "volume=devex-jupyter-work:/home/jovyan/work"},
		))
		Expect(callsOf()[0]).To(Equal([]string{"package-manager-apt", "install", "Docker"}), "Docker catalog install must run before the readiness step")
		Expect(callsOf()[1]).To(Equal([]string{"package-manager-docker", "ensure-installed", "add_user=true"}), "Docker Engine must be ready before any container starts")
		known := recorded(install.RunID)
		Expect(known).To(HaveKey("jupyter"))
		Expect(known).To(HaveKey("mlflow"))

		execute(planWith("data-science", templates.LifecycleMaintain, "linux", nil, known))
		Expect(callsOf()).To(ContainElements(
			[]string{"package-manager-docker", "pull", "quay.io/jupyter/datascience-notebook:lab-4.6.6"},
			[]string{"package-manager-docker", "restart", "devex-jupyter"},
			[]string{"package-manager-docker", "pull", "ghcr.io/mlflow/mlflow:v3.18.0"},
		))

		execute(planWith("data-science", templates.LifecycleStatus, "linux", nil, known))
		Expect(callsOf()).To(ConsistOf(
			[]string{"package-manager-docker", "status", "devex-jupyter"},
			[]string{"package-manager-docker", "status", "devex-mlflow"},
		))

		execute(planWith("data-science", templates.LifecycleRemove, "linux", nil, known))
		Expect(callsOf()).To(ConsistOf(
			[]string{"package-manager-docker", "uninstall", "devex-mlflow", "force=true"},
			[]string{"package-manager-docker", "uninstall", "devex-jupyter", "force=true"},
		))
	})

	It("still runs the Docker catalog step on a CLI-only host without dockerd", func() {
		lookPath = func(file string) (string, error) {
			if file == "docker" {
				return "/usr/bin/docker", nil
			}
			return "", exec.ErrNotFound
		}

		execute(planWith("data-science", templates.LifecycleInstall, "linux", []string{"components=jupyter"}, nil))
		Expect(callsOf()[0]).To(Equal([]string{"package-manager-apt", "install", "Docker"}))
		Expect(callsOf()[1]).To(Equal([]string{"package-manager-docker", "ensure-installed", "add_user=true"}))
	})

	It("skips the Docker catalog step at plan time when dockerd is present and still runs the plugin readiness step", func() {
		lookPath = func(file string) (string, error) {
			if file == "dockerd" {
				return "/usr/bin/dockerd", nil
			}
			return "", exec.ErrNotFound
		}

		execute(planWith("data-science", templates.LifecycleInstall, "linux", []string{"components=jupyter"}, nil))
		Expect(callsOf()).NotTo(ContainElement([]string{"package-manager-apt", "install", "Docker"}))
		Expect(callsOf()[0]).To(Equal([]string{"package-manager-docker", "ensure-installed", "add_user=true"}))
	})

	It("installs and removes the pinned DevOps tools through mise", func() {
		install := execute(planWith("devops", templates.LifecycleInstall, "linux", []string{"tools=kubectl,helm", "helm_version=3.19"}, nil))
		Expect(callsOf()).To(HaveLen(3))
		Expect(callsOf()[0]).To(Equal([]string{"package-manager-mise", "ensure-installed"}), "mise must be installed before any tool")
		Expect(callsOf()[1:]).To(ConsistOf(
			[]string{"package-manager-mise", "install", "kubectl@1.37"},
			[]string{"package-manager-mise", "install", "helm@3.19"},
		))
		known := recorded(install.RunID)

		execute(planWith("devops", templates.LifecycleMaintain, "linux", nil, known))
		Expect(callsOf()).To(ConsistOf(
			[]string{"package-manager-mise", "upgrade", "kubectl@1.37"},
			[]string{"package-manager-mise", "upgrade", "helm@3.19"},
		))

		execute(planWith("devops", templates.LifecycleStatus, "linux", nil, known))
		Expect(callsOf()).To(ConsistOf(
			[]string{"package-manager-mise", "is-installed", "kubectl@1.37"},
			[]string{"package-manager-mise", "is-installed", "helm@3.19"},
		))

		execute(planWith("devops", templates.LifecycleRemove, "linux", nil, known))
		Expect(callsOf()).To(ConsistOf(
			[]string{"package-manager-mise", "uninstall", "kubectl@1.37"},
			[]string{"package-manager-mise", "uninstall", "helm@3.19"},
		))
	})

	It("prepares iOS on macOS and removes it again", func() {
		install := execute(planWith("mobile", templates.LifecycleInstall, "darwin", []string{"targets=ios"}, nil))
		Expect(callsOf()).To(Equal([][]string{{"package-manager-brew", "install", "cocoapods", "formula=true"}}))

		execute(planWith("mobile", templates.LifecycleRemove, "darwin", nil, recorded(install.RunID)))
		Expect(callsOf()).To(Equal([][]string{{"package-manager-brew", "uninstall", "cocoapods", "formula=true"}}))
	})

	It("installs Godot from Flathub on Linux and removes it again", func() {
		install := execute(planWith("game-development", templates.LifecycleInstall, "linux", []string{"engine=godot"}, nil))
		Expect(callsOf()).To(Equal([][]string{
			{"package-manager-flatpak", "ensure-installed"},
			{"package-manager-flatpak", "add-flathub"},
			{"package-manager-flatpak", "install", "org.godotengine.Godot"},
		}))

		execute(planWith("game-development", templates.LifecycleRemove, "linux", nil, recorded(install.RunID)))
		Expect(callsOf()).To(Equal([][]string{{"package-manager-flatpak", "uninstall", "org.godotengine.Godot"}}))
	})
})
