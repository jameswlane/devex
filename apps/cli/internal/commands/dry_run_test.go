package commands_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/commands"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/configfiles"
	"github.com/jameswlane/devex/apps/cli/internal/datastore"
	"github.com/jameswlane/devex/apps/cli/internal/datastore/repository"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
)

var (
	dryRunHostTempDir string
	dryRunHostGoBin   string
	dryRunHostEnv     []string

	dryRunFakeOnce sync.Once
	dryRunFakeBin  string
	errDryRunFake  error
)

func init() {
	dryRunHostTempDir = os.TempDir()
	dryRunHostGoBin, _ = exec.LookPath("go")
	dryRunHostEnv = append([]string(nil), os.Environ()...)
}

func ensureDryRunFakeCommand() (string, error) {
	dryRunFakeOnce.Do(func() {
		dir, err := os.MkdirTemp(dryRunHostTempDir, "devex-dryrun-fake-*")
		if err != nil {
			errDryRunFake = err
			return
		}
		src := `package main
import ("fmt"; "os"; "strings")
func main() {
	if len(os.Args) > 1 && os.Args[1] == "is-active" {
		os.Exit(1)
	}
	f, err := os.OpenFile(os.Getenv("DEVEX_TEST_COMMAND_RECORD"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err == nil {
		name := strings.TrimSuffix(os.Args[0], ".exe")
		_, _ = fmt.Fprintf(f, "%s %s\n", name, strings.Join(os.Args[1:], " "))
		_ = f.Close()
	}
	os.Exit(91)
}
`
		srcPath := filepath.Join(dir, "main.go")
		if err := os.WriteFile(srcPath, []byte(src), 0o600); err != nil {
			errDryRunFake = err
			return
		}
		bin := testhelper.Executable(dir, "fake-cmd")
		goBin := dryRunHostGoBin
		if goBin == "" {
			goBin = "go"
		}
		cmd := exec.Command(goBin, "build", "-o", bin, srcPath)
		cmd.Env = dryRunHostEnv
		if out, err := cmd.CombinedOutput(); err != nil {
			errDryRunFake = fmt.Errorf("build dry-run fake command: %w: %s", err, strings.TrimSpace(string(out)))
			return
		}
		dryRunFakeBin = bin
	})
	return dryRunFakeBin, errDryRunFake
}

// The SDK command recorder is not yet available on this branch. These fakes
// record repository mutations and external mutating commands independently.
type previewRepository struct {
	types.Repository
	writes []string
}

func (r *previewRepository) Set(key, value string) error {
	r.writes = append(r.writes, "set:"+key)
	return r.Repository.Set(key, value)
}

func (r *previewRepository) DeleteApp(name string) error {
	r.writes = append(r.writes, "delete:"+name)
	return r.Repository.DeleteApp(name)
}

func snapshotPreviewHome(home string) map[string]string {
	snapshot := map[string]string{}
	Expect(filepath.WalkDir(home, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(home, path)
		if err != nil {
			return err
		}
		if entry.IsDir() {
			snapshot[relative+"/"] = ""
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		snapshot[relative] = string(data)
		return nil
	})).To(Succeed())
	return snapshot
}

var _ = Describe("Mutation-free command previews", func() {
	var (
		home, record string
		repo         *previewRepository
		settings     config.CrossPlatformSettings
		out          bytes.Buffer
	)

	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		home = testhost.TempDir(GinkgoT())
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv("DEVEX_DRY_RUN", "")
		GinkgoT().Setenv("DEVEX_CONFIG", "")
		GinkgoT().Setenv("SUDO_USER", "")
		GinkgoT().Setenv("SUDO_UID", "")
		GinkgoT().Setenv("SUDO_GID", "")
		record = filepath.Join(GinkgoT().TempDir(), "mutations")
		GinkgoT().Setenv("DEVEX_TEST_COMMAND_RECORD", record)
		bin := testhost.TempDir(GinkgoT())
		fakeBin, fakeErr := ensureDryRunFakeCommand()
		Expect(fakeErr).NotTo(HaveOccurred())
		fakeBytes, fakeErr := os.ReadFile(fakeBin)
		Expect(fakeErr).NotTo(HaveOccurred())
		for _, name := range []string{"sudo", "apt", "dnf", "pacman", "zypper", "snap", "flatpak", "systemctl", "cp", "tar", "gtk-update-icon-cache"} {
			Expect(os.WriteFile(testhelper.Executable(bin, name), fakeBytes, 0o700)).To(Succeed())
		}
		GinkgoT().Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		stateDir := devexpaths.ForHome(home).State
		Expect(os.MkdirAll(stateDir, 0o700)).To(Succeed())
		db, err := datastore.NewSQLiteContext(context.Background(), filepath.Join(stateDir, "datastore.db"))
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(db.Close)
		realRepo := repository.NewRepository(db)
		Expect(realRepo).NotTo(BeNil())
		definition := types.CrossPlatformApp{
			Name: "preview-app", Category: "Preview",
			ConfigFiles: []types.ConfigFile{{Destination: filepath.Join(home, "app.conf")}},
			Install: []types.InstallOption{{
				Provider: "apt",
				Config: map[string]any{
					"packages": []string{"preview-package"},
					"options": map[string]any{
						"uninstall_command": "preview-remove",
						"cleanup_files":     []string{filepath.Join(home, "app.data")},
					},
				},
			}},
		}
		settings = config.CrossPlatformSettings{HomeDir: home}
		settings.Terminal.Utilities = []types.CrossPlatformApp{definition}
		data, err := json.Marshal(definition)
		Expect(err).NotTo(HaveOccurred())
		Expect(realRepo.AddApp(definition.Name)).To(Succeed())
		Expect(realRepo.Set("installed-app-definition:"+definition.Name, string(data))).To(Succeed())
		managed := filepath.Join(GinkgoT().TempDir(), "app.conf")
		Expect(os.WriteFile(managed, []byte("managed config"), 0o600)).To(Succeed())
		Expect(configfiles.Apply(context.Background(), definition.Name, []types.ConfigFile{{Source: managed, Destination: filepath.Join(home, "app.conf")}}, false, nil).Warnings).To(BeEmpty())
		Expect(os.WriteFile(filepath.Join(home, "app.data"), []byte("keep data"), 0o600)).To(Succeed())
		repo = &previewRepository{Repository: realRepo}
		out.Reset()
	})

	execute := func(args ...string) error {
		cmd := commands.NewRootCmd("test", repo, settings)
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(args)
		return cmd.Execute()
	}

	assertUnchanged := func(before map[string]string) {
		Expect(repo.writes).To(BeEmpty())
		Expect(snapshotPreviewHome(home)).To(Equal(before))
		_, err := os.Stat(record)
		Expect(os.IsNotExist(err)).To(BeTrue(), "no external mutating commands should run")
	}

	DescribeTable("uninstall gates all execution stages for each selector", func(selector []string) {
		lookups := 0
		DeferCleanup(commands.SetUninstallInstallerForTest(func(context.Context, string) types.BaseInstaller {
			lookups++
			return &recordingInstaller{}
		}))
		orphanCalls := 0
		DeferCleanup(commands.SetOrphanRemovalForTest(func(context.Context) { orphanCalls++ }))
		before := snapshotPreviewHome(home)
		args := append([]string{"uninstall", "--dry-run", "--backup", "--stop-services", "--cleanup-system", "--remove-orphans"}, selector...)
		Expect(execute(args...)).To(Succeed())
		Expect(out.String()).To(ContainSubstring("Would uninstall preview-app via apt: remove preview-package"))
		Expect(out.String()).To(ContainSubstring("Would create a backup"))
		Expect(out.String()).To(ContainSubstring("Would remove configuration: " + filepath.Join(home, "app.conf")))
		Expect(out.String()).To(ContainSubstring("Would remove data"))
		Expect(out.String()).To(ContainSubstring("Would clear installation records"))
		Expect(out.String()).To(ContainSubstring("exact packages are unavailable"))
		Expect(lookups).To(BeZero())
		Expect(orphanCalls).To(BeZero())
		assertUnchanged(before)
	},
		Entry("single app", []string{"--app", "preview-app"}),
		Entry("single app with force", []string{"--app", "preview-app", "--force"}),
		Entry("multiple apps", []string{"--apps", "preview-app"}),
		Entry("category", []string{"--category", "Preview"}),
		Entry("all without confirmation", []string{"--all"}),
	)

	It("honors environment dry-run and preservation flags", func() {
		GinkgoT().Setenv("DEVEX_DRY_RUN", "true")
		before := snapshotPreviewHome(home)
		Expect(execute("uninstall", "--app", "preview-app", "--keep-config", "--keep-data")).To(Succeed())
		Expect(out.String()).To(ContainSubstring("Would uninstall"))
		Expect(out.String()).NotTo(ContainSubstring("Would remove configuration"))
		Expect(out.String()).NotTo(ContainSubstring("Would remove data"))
		assertUnchanged(before)
	})

	It("returns an actionable error for unresolved uninstall definitions", func() {
		before := snapshotPreviewHome(home)
		Expect(execute("uninstall", "--dry-run", "--app", "missing-preview-app")).To(MatchError(ContainSubstring("not tracked by DevEx")))
		assertUnchanged(before)
	})

	It("returns an error for an incomplete uninstall plan", func() {
		Expect(repo.Repository.Set("installed-app-definition:preview-app", `{"name":"preview-app","install":[{"provider":"apt"}]}`)).To(Succeed())
		before := snapshotPreviewHome(home)
		Expect(execute("uninstall", "--dry-run", "--app", "preview-app")).To(MatchError(ContainSubstring("cannot preview uninstall")))
		assertUnchanged(before)
	})

	It("previews manual removal for curlpipe apps without an uninstall command", func() {
		data, err := json.Marshal(types.CrossPlatformApp{
			Name: "preview-app",
			Install: []types.InstallOption{{
				Provider: "curlpipe",
				Config:   map[string]any{"url": "https://example.com/install.sh"},
			}},
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(repo.Repository.Set("installed-app-definition:preview-app", string(data))).To(Succeed())
		before := snapshotPreviewHome(home)
		Expect(execute("uninstall", "--dry-run", "--app", "preview-app")).To(MatchError(ContainSubstring("manual removal required")))
		Expect(out.String()).To(ContainSubstring("Would not remove preview-app"))
		Expect(out.String()).NotTo(ContainSubstring("Would uninstall preview-app"))
		assertUnchanged(before)
	})

	It("prints a single space before the rollback privilege note without packages", func() {
		backup := filepath.Join(devexpaths.ForHome(home).Backups(), "nginx_20261030_120000")
		Expect(os.MkdirAll(backup, 0o700)).To(Succeed())
		settings.Terminal.Utilities = append(settings.Terminal.Utilities, types.CrossPlatformApp{Name: "nginx", Install: []types.InstallOption{{Provider: "curlpipe", Config: map[string]any{"url": "https://example.org/install.sh"}}}})
		Expect(repo.Repository.AddApp("nginx")).To(Succeed())
		Expect(execute("rollback", "--dry-run", "--app", "nginx")).To(Succeed())
		Expect(out.String()).To(ContainSubstring("package-manager-curlpipe install (privileges determined by plugin)"))
	})
	It("previews rollback before confirmation, package installation, file restoration and service restart", func() {
		backup := filepath.Join(devexpaths.ForHome(home).Backups(), "nginx_20261030_120000")
		Expect(os.MkdirAll(backup, 0o700)).To(Succeed())
		settings.Terminal.Utilities = append(settings.Terminal.Utilities, types.CrossPlatformApp{
			Name: "nginx",
			Install: []types.InstallOption{{
				Provider: "apt",
				Config:   map[string]any{"packages": []string{"nginx"}},
			}},
		})
		Expect(repo.Repository.AddApp("nginx")).To(Succeed())
		before := snapshotPreviewHome(home)
		Expect(execute("rollback", "--dry-run", "--app", "nginx", "--restore-config", "--restore-data")).To(Succeed())
		Expect(out.String()).To(ContainSubstring("Would reinstall nginx: package-manager-apt install nginx"))
		Expect(out.String()).To(ContainSubstring("privileges determined by plugin"))
		Expect(out.String()).To(ContainSubstring("Would restore configuration from " + backup))
		Expect(out.String()).To(ContainSubstring("Would restore data from " + backup))
		Expect(out.String()).To(ContainSubstring("Would enable and start services: nginx.service"))
		assertUnchanged(before)
	})

	It("leaves a host's own Redis service alone when Redis runs in a container (#1462)", func() {
		Expect(os.MkdirAll(filepath.Join(devexpaths.ForHome(home).Backups(), "Redis_20261030_120000"), 0o700)).To(Succeed())
		settings.Terminal.Utilities = append(settings.Terminal.Utilities, types.CrossPlatformApp{
			Name: "Redis",
			Install: []types.InstallOption{{
				Provider: "docker",
				Config:   map[string]any{"packages": []string{"redis:7"}, "options": map[string]any{"flags": []string{"--name=redis"}}},
			}},
		})
		Expect(repo.Repository.AddApp("Redis")).To(Succeed())
		Expect(execute("uninstall", "--dry-run", "--stop-services", "--app", "Redis")).To(Succeed())
		Expect(execute("rollback", "--dry-run", "--app", "Redis")).To(Succeed())
		Expect(out.String()).To(ContainSubstring("Would stop and disable services: \n"))
		Expect(out.String()).To(ContainSubstring("Would enable and start services: \n"))
	})

	It("rejects a rollback without a backup without bootstrapping", func() {
		before := snapshotPreviewHome(home)
		Expect(execute("rollback", "--dry-run", "--app", "preview-app")).To(MatchError(ContainSubstring("no backup found")))
		assertUnchanged(before)
	})

	It("rejects unsupported rollback methods without mutation", func() {
		Expect(os.MkdirAll(filepath.Join(devexpaths.ForHome(home).Backups(), "unsupported_20261030_120000"), 0o700)).To(Succeed())
		settings.Terminal.Utilities = append(settings.Terminal.Utilities, types.CrossPlatformApp{
			Name: "unsupported",
			Install: []types.InstallOption{{
				Provider: "unknown",
			}},
		})
		before := snapshotPreviewHome(home)
		Expect(execute("rollback", "--dry-run", "--app", "unsupported")).To(MatchError(ContainSubstring("unsupported install method")))
		assertUnchanged(before)
	})

	It("leaves existing plugin binaries untouched and does not run them during root preview initialization", func() {
		pluginDir := devexpaths.ForHome(home).Plugins()
		Expect(os.MkdirAll(pluginDir, 0o700)).To(Succeed())
		plugin := filepath.Join(pluginDir, "devex-package-manager-apt")
		Expect(os.WriteFile(plugin, []byte("#!/bin/sh\nprintf plugin >> \"$DEVEX_TEST_COMMAND_RECORD\"\nexit 91\n"), 0o700)).To(Succeed())
		before := snapshotPreviewHome(home)
		Expect(execute("rollback", "--dry-run", "--list")).To(Succeed())
		assertUnchanged(before)
	})

	It("skips bootstrap before a non-install command even in a fresh home", func() {
		freshHome := testhost.TempDir(GinkgoT())
		testhelper.SetProfileEnv(GinkgoT(), freshHome)
		before := snapshotPreviewHome(freshHome)
		root := commands.NewRootCmd("test", mocks.NewMockRepository(), config.CrossPlatformSettings{})
		root.SetArgs([]string{"rollback", "--dry-run", "--list"})
		Expect(root.Execute()).To(Succeed())
		Expect(snapshotPreviewHome(freshHome)).To(Equal(before))
	})

	It("honors dry-run from the configuration file before plugin bootstrap", func() {
		configPath := filepath.Join(home, "preview.yaml")
		Expect(os.WriteFile(configPath, []byte("dry-run: true\n"), 0o600)).To(Succeed())
		before := snapshotPreviewHome(home)
		Expect(execute("rollback", "--config", configPath, "--list")).To(Succeed())
		assertUnchanged(before)
	})

	It("propagates cancellation before uninstall discovery", func() {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		root := commands.NewRootCmd("test", repo, settings)
		root.SetContext(ctx)
		root.SetArgs([]string{"uninstall", "--dry-run", "--app", "preview-app"})
		before := snapshotPreviewHome(home)
		Expect(root.Execute()).To(MatchError(context.Canceled))
		assertUnchanged(before)
	})

	It("propagates cancellation before rollback discovery", func() {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		root := commands.NewRootCmd("test", repo, settings)
		root.SetContext(ctx)
		root.SetArgs([]string{"rollback", "--dry-run", "--app", "preview-app"})
		before := snapshotPreviewHome(home)
		Expect(root.Execute()).To(MatchError(context.Canceled))
		assertUnchanged(before)
	})

	It("still executes uninstall when preview is explicitly disabled", func() {
		installer := &recordingInstaller{}
		useRecordingInstaller(installer)
		Expect(execute("uninstall", "--dry-run=false", "--offline", "--force", "--app", "preview-app", "--keep-config", "--keep-data")).To(Succeed())
		Expect(installer.uninstallCommands).To(Equal([]string{"preview-remove"}))
		Expect(repo.writes).To(Equal([]string{"delete:preview-app", "set:installed-app-definition:preview-app", "set:installed-app-receipt:preview-app", "set:installed-app-lifecycle:preview-app"}))
		app, err := repo.GetApp("preview-app")
		Expect(err).NotTo(HaveOccurred())
		Expect(app).To(BeNil())
		Expect(out.String()).NotTo(ContainSubstring("Would uninstall"))
	})

	It("still attempts rollback execution when preview is explicitly disabled", func() {
		Expect(os.MkdirAll(filepath.Join(devexpaths.ForHome(home).Backups(), "preview-app_20261030_120000"), 0o700)).To(Succeed())
		Expect(execute("rollback", "--dry-run=false", "--offline", "--force", "--app", "preview-app")).To(MatchError(ContainSubstring("failed to reinstall application")))
		Expect(record).NotTo(BeAnExistingFile())
		Expect(out.String()).NotTo(ContainSubstring("Would reinstall"))
	})
})

var _ = Describe("DEVEX_DRY_RUN and config dry-run propagation", func() {
	var (
		home     string
		settings config.CrossPlatformSettings
		out      bytes.Buffer
		errOut   bytes.Buffer
	)

	const existingAppYAML = `name: existing-app
description: Existing test app
category: development
install:
  - provider: apt
    platforms:
      - linux
    apt:
      packages:
        - existing-app
`

	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		home = testhost.TempDir(GinkgoT())
		testhelper.SetProfileEnv(GinkgoT(), home)
		for _, key := range []string{"DEVEX_DRY_RUN", "DEVEX_CONFIG", "DEVEX_TEAM_CONFIG_DIR", "DEVEX_ADD_DRY_RUN"} {
			GinkgoT().Setenv(key, "")
			Expect(os.Unsetenv(key)).To(Succeed())
		}
		settings = config.CrossPlatformSettings{
			HomeDir: home,
			ApplicationOverrides: []types.CrossPlatformApp{{
				Name:        "sample-app",
				Description: "Sample test app",
				Category:    "development",
				Install: []types.InstallOption{{
					Provider:  "apt",
					Platforms: []string{"linux"},
					Config:    map[string]any{"packages": []string{"sample-app"}},
				}},
			}},
		}
		existingPath := filepath.Join(settings.GetConfigDir(), "applications", "development", "existing-app.yaml")
		Expect(os.MkdirAll(filepath.Dir(existingPath), 0o700)).To(Succeed())
		Expect(os.WriteFile(existingPath, []byte(existingAppYAML), 0o600)).To(Succeed())
		out.Reset()
		errOut.Reset()
	})

	execute := func(args ...string) error {
		out.Reset()
		errOut.Reset()
		cmd := commands.NewRootCmd("test", mocks.NewMockRepository(), settings)
		cmd.SetOut(&out)
		cmd.SetErr(&errOut)
		cmd.SetArgs(args)
		return cmd.Execute()
	}

	It("previews add without modifying config files when DEVEX_DRY_RUN=true", func() {
		GinkgoT().Setenv("DEVEX_DRY_RUN", "true")
		// The flag is the only add-specific setting that can turn a preview off.
		GinkgoT().Setenv("DEVEX_ADD_DRY_RUN", "false")
		before := snapshotPreviewHome(settings.GetConfigDir())

		Expect(execute("add", "sample-app", "--yes")).To(Succeed())
		Expect(out.String()).To(ContainSubstring("Would add: sample-app"))
		Expect(errOut.String()).To(ContainSubstring("Configuration preview: add sample-app"))
		Expect(snapshotPreviewHome(settings.GetConfigDir())).To(Equal(before))
	})

	It("previews remove without modifying config files when DEVEX_DRY_RUN=true", func() {
		GinkgoT().Setenv("DEVEX_DRY_RUN", "true")
		before := snapshotPreviewHome(settings.GetConfigDir())

		Expect(execute("remove", "existing-app")).To(Succeed())
		Expect(out.String()).To(ContainSubstring("Would remove application 'existing-app'"))
		Expect(snapshotPreviewHome(settings.GetConfigDir())).To(Equal(before))
	})

	It("previews add and remove when dry-run: true is set in config.yaml", func() {
		cfgPath := filepath.Join(devexpaths.ForHome(home).Config, "config.yaml")
		Expect(os.MkdirAll(filepath.Dir(cfgPath), 0o700)).To(Succeed())
		Expect(os.WriteFile(cfgPath, []byte("dry-run: true\n"), 0o600)).To(Succeed())
		before := snapshotPreviewHome(settings.GetConfigDir())

		Expect(execute("add", "sample-app", "--yes")).To(Succeed())
		Expect(out.String()).To(ContainSubstring("Would add: sample-app"))
		Expect(snapshotPreviewHome(settings.GetConfigDir())).To(Equal(before))

		Expect(execute("remove", "existing-app")).To(Succeed())
		Expect(out.String()).To(ContainSubstring("Would remove application 'existing-app'"))
		Expect(snapshotPreviewHome(settings.GetConfigDir())).To(Equal(before))
	})

	It("applies add and remove when --dry-run=false overrides DEVEX_DRY_RUN=true", func() {
		GinkgoT().Setenv("DEVEX_DRY_RUN", "true")

		Expect(execute("add", "sample-app", "--yes", "--dry-run=false")).To(Succeed())
		Expect(out.String()).To(ContainSubstring("Added: sample-app"))
		addedPath := filepath.Join(settings.GetConfigDir(), "applications", "development", "sample-app.yaml")
		Expect(addedPath).To(BeAnExistingFile())

		Expect(execute("remove", "existing-app", "--no-backup", "--offline", "--dry-run=false")).To(Succeed())
		Expect(out.String()).To(ContainSubstring("Successfully removed 'existing-app'"))
		existingPath := filepath.Join(settings.GetConfigDir(), "applications", "development", "existing-app.yaml")
		Expect(existingPath).NotTo(BeAnExistingFile())
	})

	It("writes nothing on devcontainer generate when DEVEX_DRY_RUN=true", func() {
		GinkgoT().Setenv("DEVEX_DRY_RUN", "true")
		projectDir := GinkgoT().TempDir()
		before := snapshotPreviewHome(projectDir)

		Expect(execute("devcontainer", "generate", "--dir", projectDir, "--apps", "sample-app")).To(Succeed())
		Expect(out.String()).To(ContainSubstring("Would write"))
		Expect(snapshotPreviewHome(projectDir)).To(Equal(before))
	})

	DescribeTable("previews recover --execute without resetting the configuration",
		func(env string, extraArgs ...string) {
			GinkgoT().Setenv("DEVEX_DRY_RUN", env)
			before := snapshotPreviewHome(home)

			args := []string{"recover", "--execute", "reset-config-defaults", "--error", "invalid yaml: failed to parse config", "--operation", "config"}
			var err error
			stdout := sdktest.CaptureStdout(GinkgoT(), func() {
				err = execute(append(args, extraArgs...)...)
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(stdout).To(ContainSubstring("Would execute recovery option: Reset to Default Configuration"))
			Expect(snapshotPreviewHome(home)).To(Equal(before))
		},
		Entry("with --dry-run", "", "--dry-run"),
		Entry("with DEVEX_DRY_RUN=true", "true"),
	)

	DescribeTable("propagates DEVEX_DRY_RUN=true to every affected command's dry-run flag without marking it Changed",
		func(cmdPath []string, extraArgs []string) {
			GinkgoT().Setenv("DEVEX_DRY_RUN", "true")

			root := commands.NewRootCmd("test", mocks.NewMockRepository(), settings)
			target, _, err := root.Find(cmdPath)
			Expect(err).NotTo(HaveOccurred())

			var gotValue string
			var gotChanged bool
			target.Args = cobra.ArbitraryArgs
			target.RunE = func(cmd *cobra.Command, _ []string) error {
				flag := cmd.Flags().Lookup("dry-run")
				Expect(flag).NotTo(BeNil())
				gotValue = flag.Value.String()
				gotChanged = flag.Changed
				return nil
			}
			root.SetOut(&out)
			root.SetErr(&errOut)
			root.SetArgs(append(append([]string{}, cmdPath...), extraArgs...))
			Expect(root.Execute()).To(Succeed())
			Expect(gotValue).To(Equal("true"))
			Expect(gotChanged).To(BeFalse())

			// Explicit --dry-run=false must still override DEVEX_DRY_RUN=true.
			viper.Reset()
			rootOverride := commands.NewRootCmd("test", mocks.NewMockRepository(), settings)
			targetOverride, _, err := rootOverride.Find(cmdPath)
			Expect(err).NotTo(HaveOccurred())
			targetOverride.Args = cobra.ArbitraryArgs
			targetOverride.RunE = func(cmd *cobra.Command, _ []string) error {
				flag := cmd.Flags().Lookup("dry-run")
				Expect(flag).NotTo(BeNil())
				gotValue = flag.Value.String()
				gotChanged = flag.Changed
				return nil
			}
			rootOverride.SetOut(&out)
			rootOverride.SetErr(&errOut)
			overrideArgs := append(append([]string{}, cmdPath...), extraArgs...)
			overrideArgs = append(overrideArgs, "--offline", "--dry-run=false")
			rootOverride.SetArgs(overrideArgs)
			Expect(rootOverride.Execute()).To(Succeed())
			Expect(gotValue).To(Equal("false"))
			Expect(gotChanged).To(BeTrue())
		},
		Entry("add", []string{"add"}, []string{"docker"}),
		Entry("add --custom", []string{"add"}, []string{"--custom"}),
		Entry("remove", []string{"remove"}, []string{"docker"}),
		Entry("remove --template", []string{"remove"}, []string{"--template", "demo"}),
		Entry("cache cleanup", []string{"cache", "cleanup"}, nil),
		Entry("detect apply", []string{"detect", "apply"}, nil),
		Entry("devcontainer generate", []string{"devcontainer", "generate"}, nil),
		Entry("dotfiles sync", []string{"dotfiles", "sync"}, nil),
		Entry("dotfiles rollback", []string{"dotfiles", "rollback"}, nil),
		Entry("agent install-skill", []string{"agent", "install-skill"}, nil),
		Entry("agent skills add", []string{"agent", "skills", "add"}, nil),
		Entry("agent skills update", []string{"agent", "skills", "update"}, nil),
		Entry("agent skills remove", []string{"agent", "skills", "remove"}, nil),
	)
})
