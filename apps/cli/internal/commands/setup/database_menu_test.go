package setup

import (
	"os"
	"path/filepath"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gopkg.in/yaml.v3"
)

var _ = Describe("Setup database menu", func() {
	// shippedDatabases are the catalog's database entries.
	shippedDatabases := func() []types.CrossPlatformApp {
		dir := filepath.Join("..", "..", "..", "config", "applications", "databases")
		entries, err := os.ReadDir(dir)
		Expect(err).NotTo(HaveOccurred())
		apps := make([]types.CrossPlatformApp, 0, len(entries))
		for _, entry := range entries {
			data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
			Expect(err).NotTo(HaveOccurred())
			var app types.CrossPlatformApp
			Expect(yaml.Unmarshal(data, &app)).To(Succeed())
			apps = append(apps, app)
		}
		return apps
	}
	settings := func() config.CrossPlatformSettings {
		return config.CrossPlatformSettings{ApplicationOverrides: shippedDatabases()}
	}

	expectEveryDatabaseInstalls := func(model *SetupModel) {
		Expect(model.system.databases).NotTo(BeEmpty())
		for i, db := range model.system.databases {
			model.selections.selectedDBs = map[int]bool{i: true}
			apps := model.getDatabaseApps()
			Expect(apps).To(HaveLen(1), "the setup menu offers %s but the catalog has no usable entry for it", db)
			Expect(apps[0].Name).To(Equal(db))
			cfg := apps[0].GetOSConfig()
			Expect(cfg.InstallMethod).To(Equal("docker"))
			Expect(cfg.InstallCommand).To(HavePrefix("docker run -d"))
			Expect(cfg.InstallCommand).To(ContainSubstring(" -p 127.0.0.1:"))
			Expect(cfg.Dependencies).To(ConsistOf("docker"))
		}
	}

	It("installs a container for every database the interactive menu offers", func() {
		model := NewSetupModel(nil, settings(), platform.DetectionResult{OS: "linux"})
		expectEveryDatabaseInstalls(model)
	})

	It("installs a container for every database automated setup offers", func() {
		model, err := createAutomatedSetupModel(nil, settings())
		Expect(err).NotTo(HaveOccurred())
		expectEveryDatabaseInstalls(model)
	})

	It("runs MongoDB in a mongo container on localhost", func() {
		model := NewSetupModel(nil, settings(), platform.DetectionResult{OS: "linux"})
		Expect(model.system.databases).To(ContainElement("MongoDB"))
		for i, db := range model.system.databases {
			model.selections.selectedDBs[i] = db == "MongoDB"
		}
		apps := model.getDatabaseApps()
		Expect(apps).To(HaveLen(1))
		Expect(apps[0].GetOSConfig().InstallCommand).To(Equal("docker run -d --name mongodb --restart unless-stopped -p 127.0.0.1:27017:27017 mongo:7"))
	})

	It("skips a database whose container command the docker plugin would reject", func() {
		bad := types.CrossPlatformApp{Name: "PostgreSQL", Category: "Databases",
			AllPlatforms: types.OSConfig{InstallMethod: "docker", InstallCommand: "docker run --privileged postgres:16", Dependencies: []string{"docker"}}}
		model := NewSetupModel(nil, config.CrossPlatformSettings{ApplicationOverrides: []types.CrossPlatformApp{bad}}, platform.DetectionResult{OS: "linux"})
		for i, db := range model.system.databases {
			model.selections.selectedDBs[i] = db == "PostgreSQL"
		}
		Expect(model.getDatabaseApps()).To(BeEmpty())
	})

	It("has a catalog definition for every database the config-driven setup offers", func() {
		configDir := filepath.Join("..", "..", "..", "config")
		data, err := os.ReadFile(filepath.Join(configDir, "setup.yaml"))
		Expect(err).NotTo(HaveOccurred())
		var setupConfig struct {
			Steps []struct {
				ID       string `yaml:"id"`
				Question struct {
					Options []struct {
						Value string `yaml:"value"`
					} `yaml:"options"`
				} `yaml:"question"`
			} `yaml:"steps"`
		}
		Expect(yaml.Unmarshal(data, &setupConfig)).To(Succeed())
		var values []string
		for _, step := range setupConfig.Steps {
			if step.ID != "databases" {
				continue
			}
			for _, option := range step.Question.Options {
				values = append(values, option.Value)
			}
		}
		Expect(values).To(ContainElement("mongodb"))
		for _, value := range values {
			Expect(filepath.Join(configDir, "applications", "databases", value+".yaml")).To(BeAnExistingFile(),
				"setup.yaml offers %s but there is no install definition for it", value)
		}
	})
})
