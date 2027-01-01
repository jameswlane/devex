package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"
	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/backup"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
)

// printedBy returns what fn writes to standard output.
func printedBy(fn func()) string {
	GinkgoHelper()
	file, err := os.Create(filepath.Join(GinkgoT().TempDir(), "stdout"))
	Expect(err).NotTo(HaveOccurred())
	defer file.Close()
	stdout := os.Stdout
	os.Stdout = file
	defer func() { os.Stdout = stdout }()
	fn()
	data, err := os.ReadFile(file.Name())
	Expect(err).NotTo(HaveOccurred())
	return string(data)
}

var _ = Describe("The folder for a machine in the user configuration", func() {
	var (
		settings config.CrossPlatformSettings
		userDir  string
		machine  string
	)
	app := func(name, description string) string {
		return fmt.Sprintf("name: %s\ndescription: %s\ncategory: drivers\ndefault: true\ninstall:\n  - provider: apt\n    platforms: [debian, ubuntu]\n    apt:\n      packages: [%s]\n", name, description, name)
	}
	write := func(dir, file, content string) {
		GinkgoHelper()
		path := filepath.Join(dir, filepath.FromSlash(file))
		Expect(os.MkdirAll(filepath.Dir(path), 0o750)).To(Succeed())
		Expect(os.WriteFile(path, []byte(content), 0o600)).To(Succeed())
	}
	newHome := func() {
		settings = config.CrossPlatformSettings{HomeDir: GinkgoT().TempDir()}
		testhelper.SetProfileEnv(GinkgoT(), settings.HomeDir)
		userDir = settings.GetUserConfigDir()
	}
	run := func(args ...string) (string, error) {
		cmd := NewConfigCmdWithPluginProvider(mocks.NewMockRepository(), settings, nil)
		cmd.SilenceErrors = true
		var direct bytes.Buffer
		cmd.SetOut(&direct)
		cmd.SetErr(&direct)
		cmd.SetArgs(args)
		var err error
		printed := printedBy(func() { err = cmd.ExecuteContext(context.Background()) })
		return printed + direct.String(), err
	}
	ownDriver := func() string { return "machines/" + machine + "/applications/drivers/driver.yaml" }
	const otherDriver = "machines/other-machine/applications/drivers/displaylink.yaml"
	// files returns every file below the user configuration with its content.
	files := func() map[string]string {
		GinkgoHelper()
		found := map[string]string{}
		Expect(walkRegularFiles(userDir, func(rel string) {
			data, err := os.ReadFile(filepath.Join(userDir, rel))
			Expect(err).NotTo(HaveOccurred())
			found[rel] = string(data)
		})).To(Succeed())
		return found
	}

	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{OS: "linux", Distribution: "ubuntu", Version: "24.04"}))
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", "")
		GinkgoT().Setenv("DEVEX_ENV", "dev")
		newHome()
		var err error
		machine, err = config.MachineName()
		Expect(err).NotTo(HaveOccurred())
		write(userDir, "applications/drivers/driver.yaml", app("driver", "for every machine"))
		write(userDir, ownDriver(), app("driver", "for this machine"))
		write(userDir, otherDriver, app("displaylink", "for another machine"))
	})

	It("is in config inheritance, with the files of every folder and the tier of each application", func() {
		write(settings.GetConfigDir(), "applications/tools/git.yaml", app("git", "shipped"))
		write(userDir, "environments/dev/system/git.yaml", "[]\n")
		output, err := run("inheritance")
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(And(
			ContainSubstring("📄 applications/ (1 files)"),
			ContainSubstring("👤 applications/drivers/driver.yaml ("),
			ContainSubstring("👤🌍 system/git.yaml ("),
			Not(ContainSubstring("environments/dev/system/git.yaml")),
			ContainSubstring("7. Machine Configs ("+machine+" - highest priority):"),
			ContainSubstring("Machine name: "+machine+", uses "+filepath.Join(userDir, "machines", machine)),
			ContainSubstring("💻 applications/drivers/driver.yaml ("),
			ContainSubstring("Not used, for another machine: "+filepath.Join(userDir, "machines", "other-machine")+" (displaylink)"),
			ContainSubstring("default: 1 application(s)"),
			ContainSubstring("machine "+machine+": driver (overrides user)"),
		))
	})

	It("is in config show, in every format", func() {
		output, err := run("show")
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(And(ContainSubstring("Machine name: "+machine+", uses "), ContainSubstring("machine "+machine+": driver (overrides user)")))

		for format, decode := range map[string]func([]byte, any) error{"json": json.Unmarshal, "yaml": yaml.Unmarshal} {
			output, err = run("show", "--format", format)
			Expect(err).NotTo(HaveOccurred())
			var summary ConfigSummary
			Expect(decode([]byte(output), &summary)).To(Succeed())
			Expect(summary.Machine).To(Equal(config.MachineReport{
				Name: machine, Folder: filepath.Join(userDir, "machines", machine), Used: true,
				Unused: []config.UnusedMachineFolder{{Folder: filepath.Join(userDir, "machines", "other-machine"), Applications: []string{"displaylink"}}},
			}))
			Expect(summary.ApplicationTiers).To(Equal([]ApplicationTier{{
				Tier: "machine", Name: "machine " + machine,
				Applications: []TierApplication{{Name: "driver", Overrides: []string{"user"}}},
			}}))
		}
	})

	It("is validated for every machine", func() {
		_, err := run("validate")
		Expect(err).NotTo(HaveOccurred())
		write(userDir, otherDriver, app("displaylink", "for another machine")+"unknown: 1\n")
		output, err := run("validate", "--strict", "--format", "json")
		Expect(err).To(HaveOccurred())
		var result config.ValidationResult
		Expect(json.Unmarshal([]byte(output), &result)).To(Succeed())
		Expect(result.Diagnostics).To(ContainElement(HaveField("File", HavePrefix(filepath.Join(userDir, "machines", "other-machine", "applications")))))
	})

	Describe("export and import", func() {
		second := func() map[string]any {
			return map[string]any{
				"name": "second", "description": "d", "category": "tools",
				"install": []any{map[string]any{"provider": "apt", "platforms": []any{"ubuntu"}, "apt": map[string]any{"packages": []any{"second"}}}},
			}
		}
		DescribeTable("keeps every folder", func(file string, args ...string) {
			before := files()
			path := filepath.Join(GinkgoT().TempDir(), file)
			_, err := run(append([]string{"export", "--output", path}, args...)...)
			Expect(err).NotTo(HaveOccurred())

			newHome()
			preview, err := run("import", path, "--dry-run")
			Expect(err).NotTo(HaveOccurred())
			Expect(preview).To(ContainSubstring(filepath.Join(userDir, filepath.FromSlash(ownDriver()))))
			Expect(userDir).NotTo(BeADirectory())

			_, err = run("import", path)
			Expect(err).NotTo(HaveOccurred())
			after := files()
			Expect(after).To(HaveLen(len(before)))
			for name, content := range before {
				Expect(after[name]).To(MatchYAML(content), name)
			}
		},
			Entry("as YAML", "export.yaml"),
			Entry("as JSON", "export.json", "--format", "json"),
			Entry("as a bundle", "export.tar", "--bundle"),
			Entry("as a bundle, by format", "export.tar", "--format", "bundle"),
			Entry("as an archive, by format", "export.tar.gz", "--format", "archive"),
		)

		DescribeTable("filters by type", func(want []string, args ...string) {
			path := filepath.Join(GinkgoT().TempDir(), "export.json")
			write(userDir, "machines/other-machine/system/git.yaml", "[]\n")
			_, err := run(append([]string{"export", "--format", "json", "--output", path}, args...)...)
			Expect(err).NotTo(HaveOccurred())
			data, err := readConfigurationImport(context.Background(), path)
			Expect(err).NotTo(HaveOccurred())
			user := data["configurations"].(map[string]any)["user"].(map[string]any)
			Expect(importKeys(user)).To(HaveLen(len(want)))
			for _, key := range want {
				Expect(user).To(HaveKey(strings.ReplaceAll(key, "THIS", machine)))
			}
		},
			Entry("applications", []string{"applications/drivers/driver", "machines/THIS/applications/drivers/driver", "machines/other-machine/applications/drivers/displaylink"}, "--include", "applications"),
			Entry("machines only", []string{"machines/THIS/applications/drivers/driver", "machines/other-machine/applications/drivers/displaylink", "machines/other-machine/system/git"}, "--include", "machines"),
			Entry("no machines", []string{"applications/drivers/driver"}, "--exclude", "machines"),
		)

		It("fails instead of leaving out a file it can't read", func() {
			Expect(os.Mkdir(filepath.Join(userDir, "desktop.yaml"), 0o750)).To(Succeed())
			path := filepath.Join(GinkgoT().TempDir(), "export.yaml")
			_, err := run("export", "--output", path)
			Expect(err).To(MatchError(ContainSubstring("desktop.yaml")))
			Expect(path).NotTo(BeAnExistingFile())
		})

		It("writes into the folder the user has, whatever its letter case", func() {
			Expect(os.Rename(filepath.Join(userDir, "machines", machine), filepath.Join(userDir, "machines", "kept"))).To(Succeed())
			Expect(os.Rename(filepath.Join(userDir, "machines", "kept"), filepath.Join(userDir, "machines", strings.ToUpper(machine)))).To(Succeed())
			Expect(applyImport(settings, map[string]any{"configurations": map[string]any{"user": map[string]any{
				"machines/" + machine + "/applications/drivers/second": second(),
			}}}, true)).To(Succeed())
			Expect(config.MachineFolders(userDir)).To(ConsistOf(strings.ToUpper(machine), "other-machine"))
			Expect(filepath.Join(userDir, "machines", strings.ToUpper(machine), "applications", "drivers", "second.yaml")).To(BeAnExistingFile())
		})

		DescribeTable("doesn't follow a link to a folder", func(link string) {
			if runtime.GOOS == "windows" {
				Skip("links need a privilege on Windows")
			}
			link = filepath.Join(userDir, strings.ReplaceAll(link, "THIS", machine))
			target := filepath.Join(GinkgoT().TempDir(), "dotfiles")
			Expect(os.Rename(link, target)).To(Succeed())
			Expect(os.Symlink(target, link)).To(Succeed())

			err := applyImport(settings, map[string]any{"configurations": map[string]any{"user": map[string]any{
				"machines/" + machine + "/applications/drivers/second": second(),
			}}}, true)
			Expect(err).To(MatchError(ContainSubstring("import target is a symlink: " + link)))
			Expect(walkRegularFiles(target, func(file string) { Expect(file).NotTo(ContainSubstring("second")) })).To(Succeed())

			path := filepath.Join(GinkgoT().TempDir(), "export.yaml")
			_, err = run("export", "--output", path)
			Expect(err).To(MatchError(ContainSubstring("is a symbolic link")))
			_, err = run("export", "--output", path, "--exclude", "machines")
			Expect(err).NotTo(HaveOccurred())
		},
			Entry("for this machine", "machines/THIS"),
			Entry("for all machines", "machines"),
		)

		It("refuses two folders for the same machine", func() {
			before := files()
			err := applyImport(settings, map[string]any{"configurations": map[string]any{"user": map[string]any{
				"machines/Laptop/applications/drivers/second": second(),
				"machines/laptop/applications/drivers/third":  second(),
			}}}, true)
			Expect(err).To(MatchError(ContainSubstring("Laptop and laptop are folders for the same machine")))
			Expect(files()).To(Equal(before))
		})

		It("accepts the legacy files that a folder can hold", func() {
			Expect(applyImport(settings, map[string]any{"configurations": map[string]any{"user": map[string]any{
				"machines/third/applications": []any{second()},
				"machines/third/system":       map[string]any{"git": []any{map[string]any{"aliases": map[string]any{"st": "status"}}}},
			}}}, true)).To(Succeed())
			Expect(files()).To(And(HaveKey("machines/third/applications/tools/second.yaml"), HaveKey("machines/third/system/git.yaml")))
		})

		DescribeTable("refuses what can't work, and writes nothing", func(tier, key string, value any, message string) {
			before := files()
			err := applyImport(settings, map[string]any{"configurations": map[string]any{tier: map[string]any{
				strings.ReplaceAll(key, "THIS", machine): value,
			}}}, true)
			Expect(err).To(MatchError(ContainSubstring(message)))
			Expect(files()).To(Equal(before))
		},
			Entry("a folder in another tier", "team", "machines/THIS/agents", map[string]any{}, "only the user tier"),
			Entry("a path out of the folder", "user", "machines/../applications/x", map[string]any{"name": "x"}, "can't be the folder of a machine"),
			Entry("a longer path out of the folder", "user", "machines/a/../../../x", map[string]any{"name": "x"}, "invalid configuration path"),
			Entry("a folder in a folder", "user", "machines/a/machines/b/agents", map[string]any{}, "unknown configuration directory"),
			Entry("a file for no machine", "user", "machines/driver", map[string]any{"name": "x"}, "unknown configuration directory"),
			Entry("an invalid file for this machine", "user", "machines/THIS/applications/x/y", map[string]any{"description": "d"}, "name"),
			Entry("an invalid file for another machine", "user", "machines/laptop/applications/x/y", map[string]any{"description": "d"}, "machine laptop"),
		)

		It("checks what an install selects only for this machine", func() {
			configFile := filepath.Join(GinkgoT().TempDir(), "config.yaml")
			write(filepath.Dir(configFile), "config.yaml", "applications: [gpu]\n")
			viper.SetConfigFile(configFile)
			Expect(viper.ReadInConfig()).To(Succeed())
			write(userDir, "machines/"+machine+"/applications/drivers/gpu.yaml", app("gpu", "only here"))
			pair := second()
			pair["default"], pair["conflicts"] = true, []any{"driver"}
			importTo := func(folder string) error {
				return applyImport(settings, map[string]any{"configurations": map[string]any{"user": map[string]any{
					"machines/" + folder + "/applications/tools/second": pair,
				}}}, true)
			}
			Expect(importTo("laptop")).To(Succeed())

			viper.Reset()
			before := files()
			Expect(importTo(machine)).To(MatchError(ContainSubstring("conflict")))
			Expect(files()).To(Equal(before))
		})

		It("doesn't stop at a broken folder that the import doesn't touch", func() {
			write(userDir, otherDriver, "name: [\n")
			Expect(applyImport(settings, map[string]any{"configurations": map[string]any{"user": map[string]any{
				"applications/tools/second": second(),
			}}}, true)).To(Succeed())
		})
	})

	It("is in a backup and its restore", func() {
		before := files()
		manager := backup.NewBackupManager(devexpaths.ForHome(settings.HomeDir).Config)
		created, err := manager.CreateBackup(backup.BackupOptions{Description: "before", Type: "manual"})
		Expect(err).NotTo(HaveOccurred())
		Expect(os.RemoveAll(filepath.Join(userDir, "machines"))).To(Succeed())
		Expect(manager.RestoreBackup(created.ID, "")).To(Succeed())
		Expect(files()).To(Equal(before))
	})

	It("stays out of a team configuration, a devcontainer and init --export", func() {
		_, err := run("team", "init", "--from-user")
		Expect(err).NotTo(HaveOccurred())
		Expect(filepath.Join(settings.GetTeamConfigDir(), "applications", "drivers", "driver.yaml")).To(BeAnExistingFile())
		Expect(filepath.Join(settings.GetTeamConfigDir(), "machines")).NotTo(BeADirectory())

		write(userDir, "machines/"+machine+"/applications/drivers/gpu.yaml", app("gpu", "only here"))
		loaded, err := config.LoadCrossPlatformSettingsContext(context.Background(), settings.HomeDir)
		Expect(err).NotTo(HaveOccurred())
		loaded.HomeDir = settings.HomeDir
		Expect(loaded.GetAllApps()).To(ContainElement(HaveField("Name", "gpu")))

		var out bytes.Buffer
		initCmd := NewInitCmd(mocks.NewMockRepository(), loaded)
		initCmd.SetOut(&out)
		initCmd.SetArgs([]string{"--export"})
		Expect(initCmd.Execute()).To(Succeed())
		Expect(out.String()).To(And(ContainSubstring("for every machine"), Not(ContainSubstring("for this machine")), Not(ContainSubstring("gpu"))))

		out.Reset()
		container := NewDevcontainerCmd(mocks.NewMockRepository(), loaded)
		container.SetOut(&out)
		container.SetArgs([]string{"generate", "--dry-run", "--dir", GinkgoT().TempDir()})
		Expect(container.Execute()).To(Succeed())
		Expect(out.String()).To(ContainSubstring("Included: driver\n"))
	})

	It("counts for the default applications of every profile", func() {
		write(userDir, "environments/work/applications/drivers/driver.yaml", strings.Replace(app("driver", "work"), "default: true", "default: false", 1))
		Expect(profileDefaultApps(context.Background(), settings, "work")).To(HaveKey("driver"))
	})

	It("keeps a dependency that only its definition declares", func() {
		write(userDir, ownDriver(), app("driver", "for this machine")+"depends_on: [module]\n")
		write(userDir, "applications/drivers/module.yaml", app("module", "needed here"))
		configFile := filepath.Join(GinkgoT().TempDir(), "config.yaml")
		write(filepath.Dir(configFile), "config.yaml", "applications: [driver]\n")
		viper.SetConfigFile(configFile)
		Expect(viper.ReadInConfig()).To(Succeed())
		loaded, err := config.LoadCrossPlatformSettingsContext(context.Background(), settings.HomeDir)
		Expect(err).NotTo(HaveOccurred())
		loaded.HomeDir = settings.HomeDir
		repo := mocks.NewMockRepository()
		Expect(repo.AddApp("module")).To(Succeed())
		Expect(repo.Set("installed-app-config:module", configFile)).To(Succeed())
		Expect(agentapi.DroppedAppWarnings(repo, agentapi.SelectionResult{Settings: loaded})).To(BeEmpty())
	})

	Describe("the install dry run", func() {
		dryRun := func(args ...string) string {
			GinkgoHelper()
			loaded, err := config.LoadCrossPlatformSettingsContext(context.Background(), settings.HomeDir)
			Expect(err).NotTo(HaveOccurred())
			loaded.HomeDir = settings.HomeDir
			configFile := filepath.Join(GinkgoT().TempDir(), "config.yaml")
			Expect(os.WriteFile(configFile, []byte("{}\n"), 0o600)).To(Succeed())
			GinkgoT().Setenv("DEVEX_DISABLE_UPDATE_CHECK", "true")
			GinkgoT().Setenv("DEVEX_PLUGIN_REGISTRY_URL", "http://127.0.0.1:1")
			viper.Reset()
			var out, errOut bytes.Buffer
			cmd := newRootCmd("test", mocks.NewMockRepository(), loaded, rootOptions{})
			cmd.SetOut(&out)
			cmd.SetErr(&errOut)
			cmd.SetArgs(append([]string{"install", "--dry-run", "--non-interactive", "--config", configFile}, args...))
			Expect(cmd.Execute()).To(Succeed(), errOut.String())
			return out.String()
		}

		It("says which tier each application came from, and changes nothing", func() {
			before := files()
			Expect(dryRun("driver")).To(And(
				ContainSubstring("  machine "+machine+": driver (overrides user)\n"),
				ContainSubstring("Machine name: "+machine+", uses "+filepath.Join(userDir, "machines", machine)+"\n"),
				ContainSubstring("Not used, for another machine: "+filepath.Join(userDir, "machines", "other-machine")+" (displaylink)\n"),
				ContainSubstring("Would install driver"),
			))
			Expect(files()).To(Equal(before))
		})

		It("has the same in JSON, outside the digest", func() {
			var plan struct {
				Apps    []plannedInstall     `json:"apps"`
				Digest  string               `json:"digest"`
				Machine config.MachineReport `json:"machine"`
			}
			Expect(json.Unmarshal([]byte(dryRun("driver", "--format", "json")), &plan)).To(Succeed())
			Expect(plan.Apps).To(ConsistOf(HaveField("Origin", Equal(&config.AppOrigin{Tier: "machine", Overrides: []string{"user"}}))))
			Expect(plan.Machine.Name).To(Equal(machine))
			digest := plan.Digest

			write(userDir, "applications/drivers/driver.yaml", app("driver", "for this machine"))
			Expect(os.RemoveAll(filepath.Join(userDir, "machines"))).To(Succeed())
			Expect(json.Unmarshal([]byte(dryRun("driver", "--format", "json")), &plan)).To(Succeed())
			Expect(plan.Apps[0].Origin.Tier).To(Equal("user"))
			Expect(plan.Digest).To(Equal(digest))
		})
	})

	It("lists environments in order, with files in folders, and not the folders DevEx uses itself", func() {
		for _, env := range []string{"work", "home"} {
			write(userDir, "environments/"+env+"/applications/tools/git.yaml", app("git", env))
		}
		write(userDir, "environments/fonts/hack.yaml", "name: Hack\n")
		Expect(os.MkdirAll(filepath.Join(userDir, "environments", "empty"), 0o750)).To(Succeed())
		output, err := run("environment", "list")
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(MatchRegexp(`(?s)\nempty +❌ +❌ +❌ *\nhome +❌ +❌ +✅ *\nwork +❌ +❌ +✅`))
		Expect(output).NotTo(ContainSubstring("fonts"))
	})
})
