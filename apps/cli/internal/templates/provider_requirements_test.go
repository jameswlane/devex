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
			AppBinary: func(name string) string {
				return map[string]string{"Docker": "docker", "mise": "mise"}[name]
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
lifecycle:
  install:
    - id: docker-def
      order: 10
      if: platform("darwin")
      app:
        definition:
          name: Docker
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
	})
})
