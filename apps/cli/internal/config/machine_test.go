package config

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

func machineApp(name, description string, isDefault bool) string {
	return fmt.Sprintf(`name: %s
description: %s
category: drivers
default: %t
install:
  - provider: apt
    platforms: [debian, ubuntu]
    apt:
      packages: [%s]
`, name, description, isDefault, name)
}

var _ = Describe("The machine tier", func() {
	var (
		settings CrossPlatformSettings
		userDir  string
	)
	pinHost := func(name string, err error) {
		original := readHostName
		readHostName = func() (string, error) { return name, err }
		DeferCleanup(func() { readHostName = original })
	}
	writeTo := func(dir, file, content string) {
		GinkgoHelper()
		path := filepath.Join(dir, filepath.FromSlash(file))
		Expect(os.MkdirAll(filepath.Dir(path), 0o750)).To(Succeed())
		Expect(os.WriteFile(path, []byte(content), 0o600)).To(Succeed())
	}
	write := func(file, content string) {
		GinkgoHelper()
		writeTo(userDir, file, content)
	}
	load := func() (CrossPlatformSettings, error) {
		return LoadCrossPlatformSettingsContext(context.Background(), settings.HomeDir)
	}
	description := func(name string) string {
		GinkgoHelper()
		loaded, err := load()
		Expect(err).NotTo(HaveOccurred())
		app, err := loaded.GetApplicationByName(name)
		Expect(err).NotTo(HaveOccurred())
		return app.Description
	}
	BeforeEach(func() {
		settings = CrossPlatformSettings{HomeDir: GinkgoT().TempDir()}
		testhelper.SetProfileEnv(GinkgoT(), settings.HomeDir)
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", "")
		GinkgoT().Setenv("DEVEX_ENV", "work")
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		userDir = settings.GetUserConfigDir()
		pinHost("Tower.example.com", nil)
	})

	DescribeTable("uses the short host name in lowercase", func(host, want string) {
		pinHost(host, nil)
		Expect(MachineName()).To(Equal(want))
	},
		Entry("a full name", "Tower.Example.com", "tower"),
		Entry("a short name", "tower", "tower"),
		Entry("the output of scutil", "James-MacBook-Pro\n", "james-macbook-pro"),
	)

	DescribeTable("refuses a host name that can't be a folder", func(host string) {
		pinHost(host, nil)
		_, err := MachineName()
		Expect(err).To(HaveOccurred())
	}, Entry("empty", ""), Entry("only a domain", ".example.com"), Entry("a path", "../team"))

	It("reads the name of this computer", func() {
		name, err := systemHostName()
		Expect(err).NotTo(HaveOccurred())
		if runtime.GOOS != "darwin" {
			Expect(os.Hostname()).To(Equal(name))
		}
		Expect(shortHostName(name)).NotTo(BeEmpty())
	})

	It("loads last and wins over every other tier", func() {
		for _, tier := range ConfigTiers(settings) {
			writeTo(tier.Dir, "applications/drivers/driver.yaml", machineApp("driver", tier.Key, true))
			Expect(description("driver")).To(Equal(tier.Key))
		}
		Expect(ConfigTiers(settings)).To(HaveLen(7))
	})

	It("finds the folder in any letter case", func() {
		write("machines/TOWER/applications/drivers/driver.yaml", machineApp("driver", "here", true))
		Expect(description("driver")).To(Equal("here"))
	})

	DescribeTable("loads every kind of file as the user tier does", func(file, content string) {
		write(file, content)
		asUser, err := load()
		Expect(err).NotTo(HaveOccurred())
		Expect(os.Remove(filepath.Join(userDir, filepath.FromSlash(file)))).To(Succeed())
		empty, err := load()
		Expect(err).NotTo(HaveOccurred())
		Expect(asUser).NotTo(Equal(empty), "the file must change something")

		write("machines/tower/"+file, content)
		Expect(load()).To(Equal(asUser))
	},
		Entry("an application", "applications/drivers/driver.yaml", machineApp("driver", "one", true)),
		Entry("an application with .yml", "applications/drivers/driver.yml", machineApp("driver", "one", true)),
		Entry("a language", "environments/programming-languages/driver.yaml", machineApp("driver", "one", true)),
		Entry("a shell", "environments/shell/driver.yaml", machineApp("driver", "one", true)),
		Entry("a font", "environments/fonts/hack.yaml", "name: Hack\nmethod: url\nurl: https://example.com/hack.zip\n"),
		Entry("the Git settings", "system/git.yaml", "- aliases:\n    st: status\n"),
		Entry("the SSH settings", "system/ssh.yaml", "forward_agent: true\n"),
		Entry("the terminal settings", "system/terminal.yaml", "font_size: 14\n"),
		Entry("the theme", "system/global.yaml", "global_theme: Nord\n"),
		Entry("the desktop settings", "desktop/gnome/settings.yaml", "settings:\n  - name: scaling\n    command: gsettings set org.gnome.desktop.interface scaling-factor 2\n"),
		Entry("the plugin settings", "plugins.yaml", "plugins:\n  package-manager-apt:\n    update_cache: true\n"),
		Entry("the agents", "agents.yaml", "agents:\n  instructions: Be brief\n"),
		Entry("a legacy applications.yaml", "applications.yaml", "applications:\n  development:\n    - name: driver\n      description: one\n      install:\n        - provider: apt\n          platforms: [ubuntu]\n          apt: {packages: [driver]}\n"),
	)

	It("keeps a key_file relative to the user configuration", func() {
		root, err := tierRoot(filepath.Join(userDir, MachinesDirectory, "tower"), EffectiveConfigDirs(settings))
		Expect(err).NotTo(HaveOccurred())
		Expect(root).To(Equal(userDir))
	})

	It("refuses a security.yaml, as in every tier above the default one", func() {
		write("machines/tower/security.yaml", "level: 0\n")
		_, err := load()
		Expect(err).To(MatchError(ContainSubstring("the command policy doesn't read this file")))
		_, err = settings.LoadSecurityConfigForSettings()
		Expect(err).To(MatchError(ContainSubstring(filepath.Join("tower", "security.yaml"))))
	})

	It("changes nothing without a folder for this machine", func() {
		write("applications/drivers/driver.yaml", machineApp("driver", "user", true))
		before, err := load()
		Expect(err).NotTo(HaveOccurred())
		write("machines/laptop/applications/drivers/driver.yaml", machineApp("driver", "laptop", false))
		write("machines/broken/applications/drivers/driver.yaml", "name: [\n")
		write("machines/broken/security.yaml", "level: 0\n")
		Expect(load()).To(Equal(before))
		Expect(RequireValidConfig(context.Background(), settings)).To(Succeed())
	})

	It("loads when a folder for another machine is a link that leads nowhere", func() {
		Expect(os.MkdirAll(filepath.Join(userDir, MachinesDirectory), 0o750)).To(Succeed())
		if err := testhelper.Symlink(filepath.Join(userDir, "gone"), filepath.Join(userDir, MachinesDirectory, "laptop")); err != nil {
			Skip("links are not available: " + err.Error())
		}
		_, err := load()
		Expect(err).NotTo(HaveOccurred())

		pinHost("laptop", nil)
		_, err = load()
		Expect(err).To(MatchError(ContainSubstring("read the folder for this machine")))
	})

	It("stops when two folders are for this machine", func() {
		write("machines/tower/applications/drivers/driver.yaml", machineApp("driver", "one", true))
		write("machines/Tower/applications/drivers/driver.yaml", machineApp("driver", "two", true))
		if folders, err := MachineFolders(userDir); err != nil || len(folders) < 2 {
			Skip("the file system ignores letter case")
		}
		_, err := load()
		Expect(err).To(MatchError(And(ContainSubstring("Tower, tower"), ContainSubstring("keep one"))))
	})

	It("stops when the machine has no name, but only if there are folders for machines", func() {
		pinHost("", errors.New("no name"))
		_, err := load()
		Expect(err).NotTo(HaveOccurred())
		Expect(ConfigTiers(settings)).To(HaveLen(6))

		write("machines/tower/applications/drivers/driver.yaml", machineApp("driver", "one", true))
		_, err = load()
		Expect(err).To(MatchError(And(ContainSubstring("can't tell which folder"), ContainSubstring("no name"))))
	})

	It("stops when machines is not a folder", func() {
		write("machines", "a file\n")
		_, err := load()
		Expect(err).To(HaveOccurred())
		Expect(settings.Machine().Err).To(MatchError(ContainSubstring("list the folders for machines")))
	})

	It("leaves the folder out of output for another machine", func() {
		write("applications/drivers/driver.yaml", machineApp("driver", "user", true))
		write("machines/tower/applications/drivers/driver.yaml", machineApp("driver", "tower", true))
		loaded, err := load()
		Expect(err).NotTo(HaveOccurred())
		loaded.HomeDir = settings.HomeDir
		shared, err := WithoutMachineTier(context.Background(), loaded)
		Expect(err).NotTo(HaveOccurred())
		app, err := shared.GetApplicationByName("driver")
		Expect(err).NotTo(HaveOccurred())
		Expect(app.Description).To(Equal("user"))
	})

	Describe("validation of every folder", func() {
		validate := func() ValidationResult {
			GinkgoHelper()
			result, err := ValidateConfigWithCatalog(context.Background(), settings, ListedApplications{}, nil, false)
			Expect(err).NotTo(HaveOccurred())
			return result
		}
		in := func(path ...string) string {
			return filepath.Join(append([]string{userDir, MachinesDirectory}, path...)...)
		}

		It("reports a broken file for another machine, once", func() {
			write("applications/drivers/driver.yaml", machineApp("driver", "user", true)+"unknown: 1\n")
			write("machines/laptop/applications/drivers/broken.yaml", "name: [\n")
			result := validate()
			Expect(result.Valid).To(BeFalse())
			Expect(result.Diagnostics).To(ContainElement(HaveField("File", in("laptop", "applications", "drivers", "broken.yaml"))))
			Expect(result.Diagnostics).To(HaveExactElements(
				HaveField("File", filepath.Join(userDir, "applications", "drivers", "driver.yaml")),
				HaveField("File", in("laptop", "applications", "drivers", "broken.yaml")),
			))
		})

		It("names the machine for a problem in a file it shares", func() {
			write("applications/drivers/driver.yaml", machineApp("driver", "user", true)+"depends_on: [module]\n")
			write("machines/laptop/applications/drivers/module.yaml", machineApp("module", "laptop", true)+"depends_on: [driver]\n")
			Expect(validate().Diagnostics).To(ContainElement(And(
				HaveField("Category", CategoryDependencyCycle),
				HaveField("Severity", SeverityError),
			)))
		})

		It("warns about names and places that DevEx doesn't read", func() {
			write("machines/laptop.local/applications/drivers/driver.yaml", machineApp("driver", "one", true))
			write("machines/laptop.yaml", "name: driver\n")
			writeTo(settings.GetTeamConfigDir(), "machines/tower/applications/drivers/driver.yaml", machineApp("driver", "team", true))
			result := validate()
			Expect(result.Valid).To(BeTrue())
			Expect(result.Diagnostics).To(ConsistOf(
				And(HaveField("File", in("laptop.local")), HaveField("Message", ContainSubstring(`as in "laptop"`))),
				And(HaveField("File", in("laptop.yaml")), HaveField("Message", ContainSubstring("put it in a folder"))),
				And(HaveField("File", filepath.Join(settings.GetTeamConfigDir(), MachinesDirectory)), HaveField("Message", ContainSubstring("belongs in"))),
			))
		})

		It("reports two folders for one other machine", func() {
			write("machines/laptop/agents.yaml", "agents: {}\n")
			write("machines/Laptop/agents.yaml", "agents: {}\n")
			if folders, err := MachineFolders(userDir); err != nil || len(folders) < 2 {
				Skip("the file system ignores letter case")
			}
			Expect(validate().Diagnostics).To(ContainElement(HaveField("Message", ContainSubstring("same machine: keep one"))))
		})
	})

	Describe("where applications come from", func() {
		BeforeEach(func() {
			write("applications/tools/shared.yaml", machineApp("Shared", "user", true))
			write("applications/drivers/driver.yaml", machineApp("driver", "user", true))
			write("machines/tower/applications/drivers/driver.yaml", machineApp("Driver", "tower", true))
			write("machines/tower/applications/tools/shared.yaml", machineApp("shared", "tower", false))
			write("machines/laptop/applications/drivers/displaylink.yaml", machineApp("displaylink", "laptop", true))
		})

		It("names the tier, what it overrides, and the folders it leaves out", func() {
			origins, err := LoadAppOrigins(settings)
			Expect(err).NotTo(HaveOccurred())
			Expect(origins.Of("DRIVER")).To(Equal(AppOrigin{Tier: TierMachine, Overrides: []string{TierUser}}))
			Expect(origins.Of("git")).To(Equal(AppOrigin{Tier: OriginCatalog}))

			Expect(OriginLines(settings, []string{"driver", "git"})).To(Equal([]string{
				"Applications by configuration tier:",
				"  machine tower: driver (overrides user)",
				"  catalog: git",
				"Not installed by default, because a later tier says so:",
				"  machine tower: shared (overrides user)",
				"Machine name: tower, uses " + filepath.Join(userDir, "machines", "tower"),
				"Not used, for another machine: " + filepath.Join(userDir, "machines", "laptop") + " (displaylink)",
			}))
		})

		It("says why a default application of this machine is not in the run", func() {
			lines, err := OriginLines(settings, nil)
			Expect(err).NotTo(HaveOccurred())
			Expect(lines).To(ContainElement("Not part of this run, from machine tower: Driver"))

			viper.Set("applications", []any{"git", map[string]any{"name": "driver"}})
			DeferCleanup(func() { viper.Set("applications", nil) })
			origins, err := LoadAppOrigins(settings)
			Expect(err).NotTo(HaveOccurred())
			Expect(origins.Of("driver")).To(Equal(AppOrigin{Tier: OriginConfigFile, Overrides: []string{TierUser, TierMachine}}))
		})

		It("shows the name it looks for without a folder, and why it has none", func() {
			pinHost("desk", nil)
			Expect(settings.MachineReport()).To(Equal(MachineReport{
				Name: "desk", Folder: filepath.Join(userDir, "machines", "desk"),
				Unused: []UnusedMachineFolder{
					{Folder: filepath.Join(userDir, "machines", "laptop"), Applications: []string{"displaylink"}},
					{Folder: filepath.Join(userDir, "machines", "tower"), Applications: []string{"Driver", "shared"}},
				},
			}))
			Expect(settings.MachineReport().Lines()[0]).To(HavePrefix("Machine name: desk, no folder "))

			pinHost("", errors.New("no name"))
			report := settings.MachineReport()
			Expect(report.Lines()[:2]).To(HaveExactElements(Equal("Machine name: unknown"), ContainSubstring("no name")))
		})
	})
})
