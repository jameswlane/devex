package templates_test

import (
	"context"
	"os/exec"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/templates"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// postgresOnlyTemplate names a container through the docker provider and
// installs nothing for Docker itself.
const postgresOnlyTemplate = `schema_version: devex.template/v1
id: my-postgres
name: My PostgreSQL
version: 1.0.0
lifecycle:
  install:
    - id: postgres
      order: 20
      app:
        name: PostgreSQL
        category: databases
        installer: docker
        args:
          - postgres:16
          - --name=my-postgres
  remove:
    - id: postgres
      app:
        name: PostgreSQL
        category: databases
        installer: docker
        command: remove
        args:
          - my-postgres
`

var _ = Describe("Provider requirements of template app steps", func() {
	plan := func(content string, action templates.LifecycleAction, goos string, lookPath func(string) (string, error)) *templates.ExecutionPlan {
		GinkgoHelper()
		planner := templates.TemplatePlanner{
			Manager:     templates.NewTemplateManager(GinkgoT().TempDir()),
			AppResolver: dockerTestAppResolver(),
			AppBinaries: func(name, _ string) []string {
				if bin := (map[string]string{"Docker": "docker", "mise": "mise"})[name]; bin != "" {
					return []string{bin}
				}
				return nil
			},
			System:   map[string]string{"os": goos},
			LookPath: lookPath,
		}
		result, err := planner.Plan(context.Background(), writeSpecFile(GinkgoT().TempDir(), content), templates.PlanOptions{Action: action})
		Expect(err).NotTo(HaveOccurred())
		return result
	}

	It("installs Docker from the catalog before a container when the template does not", func() {
		result := plan(postgresOnlyTemplate, templates.LifecycleInstall, "linux", noCommandsOnPath)
		Expect(stepIDs(result)).To(Equal([]string{"requires-docker", "postgres"}))
		docker := plannedStep(result, "requires-docker")
		Expect(docker.Type).To(Equal(templates.StepTypeApp))
		Expect(docker.App.Name).To(Equal("Docker"))
		Expect(docker.Request.Plugin).To(Equal("package-manager-apt"))
		Expect(docker.Idempotent).To(BeTrue())
		Expect(plannedStep(result, "postgres").DependsOn).To(Equal([]string{"requires-docker"}))
	})

	It("installs mise from the catalog before a mise tool when the template does not", func() {
		result := plan(`schema_version: devex.template/v1
id: my-node
name: My Node
version: 1.0.0
lifecycle:
  install:
    - id: node
      app:
        name: Node.js
        category: development
        installer: mise
        args:
          - node@24
`, templates.LifecycleInstall, "linux", noCommandsOnPath)
		Expect(stepIDs(result)).To(Equal([]string{"requires-mise", "node"}))
		Expect(plannedStep(result, "requires-mise").Request.Command).To(Equal("ensure-installed"))
		Expect(plannedStep(result, "node").DependsOn).To(Equal([]string{"requires-mise"}))
	})

	It("does not reinstall a provider tool that is already on the host", func() {
		dockerOnPath := func(name string) (string, error) {
			if name == "docker" {
				return "/usr/bin/docker", nil
			}
			return "", exec.ErrNotFound
		}
		result := plan(postgresOnlyTemplate, templates.LifecycleInstall, "linux", dockerOnPath)
		Expect(stepIDs(result)).To(Equal([]string{"postgres"}))
		Expect(plannedStep(result, "postgres").DependsOn).To(BeEmpty())
		Expect(result.SkippedSteps).To(ConsistOf(templates.SkippedStep{ID: "requires-docker", Reason: "Docker is already installed"}))
	})

	It("waits for the template's own bootstrap step instead of adding one", func() {
		result := plan(`schema_version: devex.template/v1
id: my-postgres
name: My PostgreSQL
version: 1.0.0
lifecycle:
  install:
    - id: docker-engine
      order: 10
      plugin:
        name: package-manager-docker
        command: ensure-installed
    - id: postgres
      order: 20
      app:
        name: PostgreSQL
        category: databases
        installer: docker
        args:
          - postgres:16
`, templates.LifecycleInstall, "linux", noCommandsOnPath)
		Expect(stepIDs(result)).To(Equal([]string{"docker-engine", "postgres"}))
		Expect(plannedStep(result, "postgres").DependsOn).To(Equal([]string{"docker-engine"}))
	})

	ensureThenApp := func(ensure, installer, item string) string {
		return `schema_version: devex.template/v1
id: ensure-items
name: Ensure Items
version: 1.0.0
lifecycle:
  install:
    - id: ensure
      order: 10
` + ensure + `
    - id: app
      order: 20
      app: {name: My App, category: development, installer: ` + installer + `, args: ["` + item + `"]}
`
	}

	DescribeTable("counts ensure-installed as installing the tool only when it does (#1282)",
		func(ensure, installer, item string, steps, ensureNeeds, appNeeds []string) {
			result := plan(ensureThenApp(ensure, installer, item), templates.LifecycleInstall, "linux", noCommandsOnPath)
			Expect(stepIDs(result)).To(Equal(steps))
			if ensureNeeds != nil {
				Expect(plannedStep(result, "ensure").DependsOn).To(Equal(ensureNeeds))
			}
			Expect(plannedStep(result, "app").DependsOn).To(Equal(appNeeds))
		},
		Entry("Docker given an image needs Docker first", `      plugin: {name: package-manager-docker, command: ensure-installed, args: ["redis:7"]}`, "docker", "postgres:16",
			[]string{"requires-docker", "ensure", "app"}, []string{"requires-docker"}, []string{"requires-docker"}),
		Entry("Docker given only flags installs Docker", `      plugin: {name: package-manager-docker, command: ensure-installed, args: [--add-user]}`, "docker", "postgres:16",
			[]string{"ensure", "app"}, nil, []string{"ensure"}),
		Entry("a Docker app step given only flags installs Docker", `      app: {name: Engine, category: development, installer: docker, command: ensure-installed, args: [--add-user]}`, "docker", "postgres:16",
			[]string{"ensure", "app"}, nil, []string{"ensure"}),
		Entry("a container app's own ensure-installed needs Docker first", `      app: {name: Redis, category: databases, installer: docker, command: ensure-installed, args: ["redis:7"]}`, "docker", "postgres:16",
			[]string{"requires-docker", "ensure", "app"}, []string{"requires-docker"}, []string{"requires-docker"}),
		Entry("a container step left out on this host doesn't install Docker", `      if: platform("darwin")
      plugin: {name: package-manager-docker, command: ensure-installed, args: ["redis:7"]}`, "docker", "postgres:16",
			[]string{"requires-docker", "app"}, nil, []string{"requires-docker"}),
		Entry("mise given a tool still installs mise first", `      plugin: {name: package-manager-mise, command: ensure-installed, args: ["go@1.26"]}`, "mise", "node@24",
			[]string{"ensure", "app"}, nil, []string{"ensure"}),
	)

	It("plans pnpm before the pnpm plugin's ensure-installed, which only checks for it (#1282)", func() {
		resolver := dockerTestAppResolver()
		for _, name := range []string{"pnpm", "Node.js"} {
			resolver.apps[name] = &types.AppConfig{
				BaseConfig:    types.BaseConfig{Name: name, Category: "Development Tools"},
				InstallMethod: "apt",
				Packages:      []string{name},
			}
		}
		planner := templates.TemplatePlanner{
			Manager:     templates.NewTemplateManager(GinkgoT().TempDir()),
			AppResolver: resolver,
			System:      map[string]string{"os": "linux"},
			LookPath:    noCommandsOnPath,
		}
		content := ensureThenApp(`      plugin: {name: package-manager-pnpm, command: ensure-installed}`, "pnpm", "prettier")
		result, err := planner.Plan(context.Background(), writeSpecFile(GinkgoT().TempDir(), content), templates.PlanOptions{Action: templates.LifecycleInstall})
		Expect(err).NotTo(HaveOccurred())
		Expect(plannedStep(result, "ensure").DependsOn).To(ConsistOf("requires-pnpm", "requires-node-js"))
		Expect(plannedStep(result, "app").DependsOn).To(ConsistOf("requires-pnpm", "requires-node-js"))
	})

	It("adds nothing when the template's own bootstrap step is left out on this host", func() {
		result := plan(`schema_version: devex.template/v1
id: my-postgres
name: My PostgreSQL
version: 1.0.0
lifecycle:
  install:
    - id: docker-engine
      order: 10
      if: platform("linux")
      plugin:
        name: package-manager-docker
        command: ensure-installed
    - id: postgres
      order: 20
      app:
        name: PostgreSQL
        category: databases
        installer: docker
        args:
          - postgres:16
`, templates.LifecycleInstall, "darwin", noCommandsOnPath)
		Expect(stepIDs(result)).To(Equal([]string{"postgres"}))
		Expect(result.SkippedSteps).To(BeEmpty())
	})

	It("installs nothing for actions other than install", func() {
		result := plan(postgresOnlyTemplate, templates.LifecycleRemove, "linux", noCommandsOnPath)
		Expect(stepIDs(result)).To(Equal([]string{"postgres"}))
	})

	It("does not count a step that removes the provider's tool", func() {
		result := plan(`schema_version: devex.template/v1
id: my-postgres
name: My PostgreSQL
version: 1.0.0
lifecycle:
  install:
    - id: old-docker
      order: 10
      app:
        ref: Docker
        command: remove
    - id: postgres
      order: 20
      app:
        name: PostgreSQL
        category: databases
        installer: docker
        args:
          - postgres:16
`, templates.LifecycleInstall, "linux", noCommandsOnPath)
		Expect(plannedStep(result, "postgres").DependsOn).To(Equal([]string{"requires-docker"}))
	})

	Describe("with Node.js in the catalog", func() {
		nodeApp := &types.AppConfig{
			BaseConfig:    types.BaseConfig{Name: "Node.js", Category: "Development Tools"},
			InstallMethod: "apt",
			Packages:      []string{"nodejs"},
		}
		planNode := func(content, goos string) *templates.ExecutionPlan {
			GinkgoHelper()
			resolver := dockerTestAppResolver()
			resolver.apps["Node.js"] = nodeApp
			resolver.apps["node-js"] = nodeApp
			planner := templates.TemplatePlanner{
				Manager:     templates.NewTemplateManager(GinkgoT().TempDir()),
				AppResolver: resolver,
				System:      map[string]string{"os": goos},
				LookPath:    noCommandsOnPath,
			}
			result, err := planner.Plan(context.Background(), writeSpecFile(GinkgoT().TempDir(), content), templates.PlanOptions{Action: templates.LifecycleInstall})
			Expect(err).NotTo(HaveOccurred())
			return result
		}

		It("does not take the npm plugin's ensure-installed for Node.js", func() {
			result := planNode(`schema_version: devex.template/v1
id: my-cli
name: My CLI
version: 1.0.0
lifecycle:
  install:
    - id: npm-ready
      order: 10
      plugin:
        name: package-manager-npm
        command: ensure-installed
    - id: prettier
      order: 20
      app:
        name: Prettier
        category: development
        installer: npm
        args:
          - prettier
`, "linux")
			Expect(plannedStep(result, "prettier").DependsOn).To(Equal([]string{"requires-node-js"}))
		})

		It("matches a declared ref by its catalog slug when its condition leaves it out", func() {
			result := planNode(`schema_version: devex.template/v1
id: my-cli
name: My CLI
version: 1.0.0
lifecycle:
  install:
    - id: node
      order: 10
      if: platform("linux")
      app:
        ref: node-js
    - id: prettier
      order: 20
      app:
        name: Prettier
        category: development
        installer: npm
        args:
          - prettier
`, "darwin")
			Expect(stepIDs(result)).To(Equal([]string{"prettier"}))
		})
	})

	It("names a declared step's app by its ref before its name", func() {
		result := plan(`schema_version: devex.template/v1
id: my-postgres
name: My PostgreSQL
version: 1.0.0
lifecycle:
  install:
    - id: other
      order: 10
      if: platform("darwin")
      app:
        ref: mise
        name: Docker
    - id: postgres
      order: 20
      app:
        name: PostgreSQL
        category: databases
        installer: docker
        args:
          - postgres:16
`, templates.LifecycleInstall, "linux", noCommandsOnPath)
		Expect(stepIDs(result)).To(Equal([]string{"requires-docker", "postgres"}))
	})

	It("names a declared step's app by its definition", func() {
		result := plan(`schema_version: devex.template/v1
id: my-postgres
name: My PostgreSQL
version: 1.0.0
inputs:
  tool: {type: text, default: Docker}
lifecycle:
  install:
    - id: docker-def
      order: 10
      if: platform("darwin")
      app:
        definition:
          name: "{{ inputs.tool }}"
          category: Development Tools
          install_method: apt
          packages: [docker-ce]
    - id: postgres
      order: 20
      app:
        name: PostgreSQL
        category: databases
        installer: docker
        args:
          - postgres:16
`, templates.LifecycleInstall, "linux", noCommandsOnPath)
		Expect(stepIDs(result)).To(Equal([]string{"postgres"}))
	})

	It("sends a plugin-method tool's ensure-installed without a provider item", func() {
		result := plan(`schema_version: devex.template/v1
id: my-node
name: My Node
version: 1.0.0
lifecycle:
  install:
    - id: node
      app:
        name: Node.js
        category: development
        installer: mise
        args:
          - node@24
`, templates.LifecycleInstall, "linux", noCommandsOnPath)
		miseStep := plannedStep(result, "requires-mise")
		Expect(miseStep.App.ProviderConfig).To(HaveKey("packages"))
		everyProviderHasItems := func(context.Context, string) bool { return true }
		Expect(templates.IsStructuredCatalogStep(context.Background(), miseStep, everyProviderHasItems)).To(BeFalse())
	})

	It("keeps a valid plan whose app step already waits for its tool through other steps", func() {
		result := plan(`schema_version: devex.template/v1
id: my-node
name: My Node
version: 1.0.0
lifecycle:
  install:
    - id: first-mise
      depends_on: [node]
      plugin:
        name: package-manager-mise
        command: ensure-installed
    - id: second-mise
      plugin:
        name: package-manager-mise
        command: ensure-installed
    - id: group-ready
      depends_on: [second-mise]
      group:
        name: ready
    - id: node
      depends_on: [group-ready]
      app:
        name: Node.js
        category: development
        installer: mise
        args:
          - node@24
`, templates.LifecycleInstall, "linux", noCommandsOnPath)
		Expect(plannedStep(result, "node").DependsOn).To(Equal([]string{"group-ready"}))
	})

	It("picks an unused ID when a template step already has requires-<tool>", func() {
		result := plan(`schema_version: devex.template/v1
id: my-node
name: My Node
version: 1.0.0
lifecycle:
  install:
    - id: requires-mise
      group:
        name: unrelated
    - id: node
      app:
        name: Node.js
        category: development
        installer: mise
        args:
          - node@24
`, templates.LifecycleInstall, "linux", noCommandsOnPath)
		Expect(plannedStep(result, "node").DependsOn).To(Equal([]string{"requires-mise-2"}))
		Expect(plannedStep(result, "requires-mise-2").App.Name).To(Equal("mise"))
		Expect(plannedStep(result, "requires-mise-2").Implicit).To(BeTrue())
		Expect(plannedStep(result, "requires-mise").Implicit).To(BeFalse())
	})

	Describe("catalog dependencies of added provider tools (#1191)", func() {
		nodeTemplate := `schema_version: devex.template/v1
id: my-node
name: My Node
version: 1.0.0
lifecycle:
  install:
    - id: node
      app:
        name: Node.js
        category: development
        installer: mise
        args:
          - node@24
`
		planWithMiseDeps := func(content, goos string, curlMethod string, lookPath func(string) (string, error)) *templates.ExecutionPlan {
			GinkgoHelper()
			DeferCleanup(types.PinCatalogOSForTesting(goos))
			resolver := dockerTestAppResolver()
			miseCopy := *resolver.apps["mise"]
			// zlib1g-dev is a native package, not a catalog app, so no step installs it.
			miseCopy.Dependencies = []string{"zlib1g-dev", "curl"}
			resolver.apps["mise"] = &miseCopy
			curlApp := &types.AppConfig{
				BaseConfig:    types.BaseConfig{Name: "curl", Category: "Dependency"},
				InstallMethod: curlMethod,
			}
			if curlMethod != "" {
				curlApp.Packages = []string{"curl"}
				curlApp.ProviderConfig = map[string]any{"packages": []string{"curl"}}
			}
			resolver.apps["curl"] = curlApp
			planner := templates.TemplatePlanner{
				Manager:     templates.NewTemplateManager(GinkgoT().TempDir()),
				AppResolver: resolver,
				AppBinaries: func(name, _ string) []string {
					if bin := (map[string]string{"Docker": "docker", "mise": "mise", "curl": "curl"})[name]; bin != "" {
						return []string{bin}
					}
					return nil
				},
				System:   map[string]string{"os": goos},
				LookPath: lookPath,
			}
			result, err := planner.Plan(context.Background(), writeSpecFile(GinkgoT().TempDir(), content), templates.PlanOptions{Action: templates.LifecycleInstall})
			Expect(err).NotTo(HaveOccurred())
			return result
		}

		It("plans requires-curl before requires-mise with mise in the description", func() {
			result := planWithMiseDeps(nodeTemplate, "linux", "apt", noCommandsOnPath)
			Expect(stepIDs(result)).To(Equal([]string{"requires-curl", "requires-mise", "node"}))
			curlStep := plannedStep(result, "requires-curl")
			Expect(curlStep.App.Name).To(Equal("curl"))
			Expect(curlStep.Metadata["description"]).To(Equal("Install curl, which mise needs"))
			Expect(plannedStep(result, "requires-mise").DependsOn).To(Equal([]string{"requires-curl"}))
			Expect(plannedStep(result, "node").DependsOn).To(Equal([]string{"requires-mise"}))
		})

		It("skips requires-curl when curl is already on PATH", func() {
			curlOnPath := func(name string) (string, error) {
				if name == "curl" {
					return "/usr/bin/curl", nil
				}
				return "", exec.ErrNotFound
			}
			result := planWithMiseDeps(nodeTemplate, "linux", "apt", curlOnPath)
			Expect(stepIDs(result)).To(Equal([]string{"requires-mise", "node"}))
			Expect(plannedStep(result, "requires-mise").DependsOn).To(BeEmpty())
			Expect(result.SkippedSteps).To(ConsistOf(templates.SkippedStep{ID: "requires-curl", Reason: "curl is already installed"}))
		})

		It("skips requires-curl when curl has no install option for the host", func() {
			result := planWithMiseDeps(nodeTemplate, "darwin", "", noCommandsOnPath)
			Expect(stepIDs(result)).To(Equal([]string{"requires-mise", "node"}))
			Expect(plannedStep(result, "requires-mise").DependsOn).To(BeEmpty())
			Expect(result.SkippedSteps).To(ConsistOf(templates.SkippedStep{ID: "requires-curl", Reason: "curl has no install option for darwin"}))
		})

		It("reuses a template-declared curl step instead of adding requires-curl", func() {
			result := planWithMiseDeps(`schema_version: devex.template/v1
id: my-node-with-curl
name: My Node With Curl
version: 1.0.0
lifecycle:
  install:
    - id: install-curl
      order: 10
      app:
        ref: curl
    - id: node
      order: 20
      app:
        name: Node.js
        category: development
        installer: mise
        args:
          - node@24
`, "linux", "apt", noCommandsOnPath)
			Expect(stepIDs(result)).To(Equal([]string{"install-curl", "requires-mise", "node"}))
			Expect(plannedStep(result, "requires-mise").DependsOn).To(Equal([]string{"install-curl"}))
		})

		DescribeTable("plans curl before a mise step the template declares", func(step string) {
			result := planWithMiseDeps(`schema_version: devex.template/v1
id: explicit-mise
name: Explicit mise
version: 1.0.0
lifecycle:
  install:
    - id: my-mise
`+step, "linux", "apt", noCommandsOnPath)
			Expect(stepIDs(result)).To(Equal([]string{"requires-curl", "my-mise"}))
			Expect(plannedStep(result, "my-mise").DependsOn).To(Equal([]string{"requires-curl"}))
		},
			Entry("as a catalog app", `      app:
        ref: mise
`),
			Entry("as a plugin step", `      plugin:
        name: package-manager-mise
        command: ensure-installed
`),
		)
	})
})
