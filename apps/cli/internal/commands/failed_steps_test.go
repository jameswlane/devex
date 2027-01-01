package commands

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
)

// removableInstaller finds every package installed and removes it.
type removableInstaller struct{}

func (removableInstaller) Install(string, types.Repository) error   { return nil }
func (removableInstaller) Uninstall(string, types.Repository) error { return nil }
func (removableInstaller) IsInstalled(string) (bool, error)         { return true, nil }

var _ = Describe("Failed uninstall and rollback steps", func() {
	const systemdDown = "System has not been booted with systemd as init system (PID 1). Can't operate."
	var home, bin, calls string

	script := func(name, body string) {
		GinkgoHelper()
		if runtime.GOOS == "windows" {
			Skip("the fake commands need a shell")
		}
		folder, err := os.OpenRoot(bin)
		Expect(err).NotTo(HaveOccurred())
		defer func() { _ = folder.Close() }()
		Expect(folder.WriteFile(name, []byte("#!/bin/sh\n"+body), 0o700)).To(Succeed())
	}

	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		home = testhost.TempDir(GinkgoT())
		testhelper.SetProfileEnv(GinkgoT(), home)
		bin = GinkgoT().TempDir()
		calls = filepath.Join(GinkgoT().TempDir(), "calls")
		GinkgoT().Setenv("PATH", bin)
	})

	// host gives the machine a systemctl that knows only units, a map of unit
	// name to the name systemd files it under, and that refuses the calls in
	// refused, such as "stop nginx.service".
	host := func(units map[string]string, refused ...string) {
		GinkgoHelper()
		show, refuse := "", ""
		for name, id := range units {
			show += fmt.Sprintf("%s) printf 'Id=%s\\nLoadState=loaded\\nActiveState=active\\n' ;;\n", name, id)
		}
		for _, call := range refused {
			refuse += fmt.Sprintf("'systemctl %s') echo 'Access denied' >&2; exit 4 ;;\n", call)
		}
		script("systemctl", "for unit; do :; done\ncase \"$unit\" in\n"+show+
			"*) printf 'Id=%s\\nLoadState=not-found\\nActiveState=inactive\\n' \"$unit\" ;;\nesac\n")
		script("sudo", "echo \"$*\" >> '"+calls+"'\ncase \"$*\" in\n"+refuse+"*) ;;\nesac\n")
	}
	called := func() []string {
		GinkgoHelper()
		data, err := fs.ReadFile(os.DirFS(filepath.Dir(calls)), filepath.Base(calls))
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		Expect(err).NotTo(HaveOccurred())
		return strings.Split(strings.TrimSpace(string(data)), "\n")
	}
	app := func(name string) types.AppConfig {
		return types.AppConfig{BaseConfig: types.BaseConfig{Name: name}, InstallMethod: "apt", UninstallCommand: name}
	}
	// printed returns what run writes to standard output.
	printed := func(run func()) string {
		GinkgoHelper()
		read, write, err := os.Pipe()
		Expect(err).NotTo(HaveOccurred())
		stdout := os.Stdout
		os.Stdout = write
		defer func() { os.Stdout = stdout }()
		done := make(chan string)
		go func() {
			data, _ := io.ReadAll(read)
			done <- string(data)
		}()
		run()
		Expect(write.Close()).To(Succeed())
		return <-done
	}
	uninstall := func(name string, opts uninstallExecution) (string, *mocks.MockRepository, error) {
		GinkgoHelper()
		previous := getUninstallInstaller
		getUninstallInstaller = func(context.Context, string) types.BaseInstaller { return removableInstaller{} }
		defer func() { getUninstallInstaller = previous }()
		repo := mocks.NewMockRepository()
		Expect(repo.AddApp(name)).To(Succeed())
		opts.force = true
		var err error
		output := printed(func() {
			err = executeUninstall(context.Background(), []types.AppConfig{app(name)}, nil, opts, repo, io.Discard, io.Discard)
		})
		return output, repo, err
	}

	DescribeTable("runs systemctl once for each unit the host has", func(name string, units map[string]string, expected []string) {
		host(units)
		config := app(name)
		Expect(stopAppServices(context.Background(), &config)).To(Succeed())
		Expect(restartAppServices(context.Background(), &config)).To(Succeed())
		want := make([]string, 0, 4*len(expected))
		for _, verb := range []string{"stop", "disable", "enable", "start"} {
			for _, unit := range expected {
				want = append(want, "systemctl "+verb+" "+unit)
			}
		}
		Expect(called()).To(ConsistOf(want))
	},
		Entry("one of two alternatives", "mysql", map[string]string{"mysqld.service": "mysqld.service"}, []string{"mysqld.service"}),
		Entry("both alternatives", "apache2", map[string]string{"apache2.service": "apache2.service", "httpd.service": "httpd.service"}, []string{"apache2.service", "httpd.service"}),
		Entry("an alias, which systemctl enable refuses", "redis", map[string]string{"redis.service": "redis-server.service", "redis-server.service": "redis-server.service"}, []string{"redis-server.service"}),
		Entry("only aliases", "mysql", map[string]string{"mysql.service": "mariadb.service", "mysqld.service": "mariadb.service"}, []string{"mariadb.service"}),
		Entry("no unit", "redis", nil, nil),
	)

	It("needs systemctl only on a host that runs systemd", func() {
		if runtime.GOOS == "windows" {
			Skip("systemd does not run on Windows")
		}
		previous := systemdRuntimeDir
		DeferCleanup(func() { systemdRuntimeDir = previous })
		config := app("nginx")
		systemdRuntimeDir = filepath.Join(home, "absent")
		Expect(stopAppServices(context.Background(), &config)).To(Succeed())
		Expect(restartAppServices(context.Background(), &config)).To(Succeed())

		systemdRuntimeDir = home
		Expect(restartAppServices(context.Background(), &config)).To(MatchError("could not check nginx.service: systemctl is not on PATH"))
		other := app("devex-spec-app")
		Expect(restartAppServices(context.Background(), &other)).To(Succeed(), "it has no services")
	})

	It("runs systemctl directly as root on a host without sudo", func() {
		previous := runningAsRoot
		runningAsRoot = func() bool { return true }
		DeferCleanup(func() { runningAsRoot = previous })
		script("systemctl", "[ \"$1\" = show ] && { printf 'Id=nginx.service\\nLoadState=loaded\\n'; exit; }\necho \"$*\" >> '"+calls+"'\n")
		config := app("nginx")
		Expect(stopAppServices(context.Background(), &config)).To(Succeed())
		Expect(called()).To(Equal([]string{"stop nginx.service", "disable nginx.service"}))
	})

	DescribeTable("names a unit systemctl refuses", func(verb string, step func(context.Context, *types.AppConfig) error) {
		host(map[string]string{"nginx.service": "nginx.service"}, verb+" nginx.service")
		config := app("nginx")
		err := step(context.Background(), &config)
		Expect(err).To(MatchError(ContainSubstring("could not " + verb + " nginx.service: exit status 4: Access denied")))
		Expect(called()).To(HaveLen(2), "the other step still runs")
		var exit *exec.ExitError
		Expect(errors.As(err, &exit)).To(BeFalse(), "DevEx would exit with systemctl's code")
	},
		Entry("stop", "stop", stopAppServices), Entry("disable", "disable", stopAppServices),
		Entry("enable", "enable", restartAppServices), Entry("start", "start", restartAppServices),
	)

	DescribeTable("without a running systemd", func(list string, expected ...string) {
		script("systemctl", "[ \"$1\" = list-unit-files ] || { echo \""+systemdDown+"\" >&2; exit 1; }\nfor unit; do :; done\n"+list)
		script("sudo", "echo \""+systemdDown+"\" >&2\nexit 1\n")
		config := app("redis")
		err := restartAppServices(context.Background(), &config)
		if len(expected) == 0 {
			Expect(err).NotTo(HaveOccurred())
			return
		}
		for _, text := range expected {
			Expect(err).To(MatchError(ContainSubstring(text)))
		}
	},
		Entry("names a unit that is installed", "[ \"$unit\" = redis.service ] && echo 'redis.service enabled'\n", "could not start redis.service"),
		Entry("ignores units that are not", "exit 1\n"),
		Entry("reports units it cannot look up", "echo 'Failed to connect to bus' >&2; exit 1\n", "could not check redis.service: systemctl list-unit-files: exit status 1: Failed to connect to bus", "could not check redis-server.service"),
	)

	It("fails an uninstall whose service could not be stopped", func() {
		host(map[string]string{"nginx.service": "nginx.service"}, "stop nginx.service")
		output, repo, err := uninstall("nginx", uninstallExecution{stopServices: true})
		Expect(err).To(MatchError(ContainSubstring("nginx: failed to stop services: could not stop nginx.service")))
		Expect(output).To(ContainSubstring("Failed to stop services: could not stop nginx.service"))
		Expect(output).To(ContainSubstring("Uninstall finished with errors!"))
		Expect(output).NotTo(ContainSubstring("Uninstall complete!"))
		Expect(repo.GetApp("nginx")).Error().To(HaveOccurred(), "the application itself is gone")
	})

	It("completes an uninstall on a host that has only one of the alternative units", func() {
		host(map[string]string{"httpd.service": "httpd.service"}, "stop apache2.service", "disable apache2.service")
		output, _, err := uninstall("apache2", uninstallExecution{stopServices: true})
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(ContainSubstring("Uninstall complete!"))
	})

	Context("when cleaning up system files", func() {
		It("names each file it could not remove and fails the uninstall", func() {
			if runtime.GOOS == "windows" || os.Geteuid() == 0 {
				Skip("a read-only folder does not stop root or Windows")
			}
			applications := filepath.Join(home, ".local/share/applications")
			icons := filepath.Join(home, ".local/share/icons")
			files := []string{filepath.Join(applications, "devex-spec-app.desktop"), filepath.Join(icons, "devex-spec-app.png")}
			for _, file := range files {
				Expect(os.MkdirAll(filepath.Dir(file), 0o700)).To(Succeed())
				Expect(os.WriteFile(file, nil, 0o600)).To(Succeed())
				Expect(os.Chmod(filepath.Dir(file), 0o500)).To(Succeed())
				DeferCleanup(os.Chmod, filepath.Dir(file), os.FileMode(0o700))
			}
			output, _, err := uninstall("devex-spec-app", uninstallExecution{cleanupSystem: true})
			for _, file := range files {
				Expect(err).To(MatchError(ContainSubstring("failed to remove " + file)))
				Expect(output).To(ContainSubstring("failed to remove " + file))
			}
			Expect(output).NotTo(ContainSubstring("Cleaned up system files"))
			Expect(output).NotTo(ContainSubstring("Uninstall complete!"))
		})

		It("does not count absent files or a missing icon cache tool as failures", func() {
			output, _, err := uninstall("devex-spec-app", uninstallExecution{cleanupSystem: true})
			Expect(err).NotTo(HaveOccurred())
			Expect(output).To(ContainSubstring("Cleaned up system files"))
		})

		It("reports a failed icon cache refresh only after removing an icon from the theme", func() {
			previous := hicolorIcons
			hicolorIcons = filepath.Join(home, "hicolor")
			DeferCleanup(func() { hicolorIcons = previous })
			icon := filepath.Join(hicolorIcons, "devex-spec-app.png")
			addIcon := func() {
				GinkgoHelper()
				Expect(os.MkdirAll(hicolorIcons, 0o700)).To(Succeed())
				Expect(os.WriteFile(icon, nil, 0o600)).To(Succeed())
			}
			config := app("devex-spec-app")
			addIcon()
			Expect(cleanupSystemFiles(context.Background(), &config)).To(Succeed(), "the tool is not installed")
			Expect(icon).NotTo(BeAnExistingFile())

			script("gtk-update-icon-cache", "echo 'Permission denied' >&2\nexit 1\n")
			Expect(cleanupSystemFiles(context.Background(), &config)).To(Succeed(), "the theme did not change")

			addIcon()
			Expect(cleanupSystemFiles(context.Background(), &config)).To(MatchError(ContainSubstring("failed to update the icon cache in " + hicolorIcons)))
		})
	})

	Context("when rolling back", func() {
		var backup string

		rollback := func(restore bool) (string, error) {
			GinkgoHelper()
			settings := config.CrossPlatformSettings{}
			settings.Terminal.Utilities = []types.CrossPlatformApp{{
				Name: "nginx", Description: "Web server", Category: "Utilities",
				Install: []types.InstallOption{{Provider: "apt", Config: map[string]any{"packages": []string{"nginx"}}}},
			}}
			var err error
			output := printed(func() {
				err = runRollback(context.Background(), "nginx", true, restore, restore, mocks.NewMockRepository(), settings, &bytes.Buffer{})
			})
			return output, err
		}

		BeforeEach(func() {
			DeferCleanup(types.PinCatalogOSForTesting("linux"))
			paths := sdk.PathsForHome(home)
			backup = filepath.Join(paths.Backups(), "nginx_20261030_120000")
			Expect(os.MkdirAll(backup, 0o700)).To(Succeed())
			Expect(os.WriteFile(filepath.Join(backup, "backup_info.txt"), nil, 0o600)).To(Succeed())
			Expect(os.MkdirAll(paths.Plugins(), 0o700)).To(Succeed())
			bin = paths.Plugins()
			script("devex-plugin-package-manager-apt", `if [ "$1" = --plugin-info ]; then
 echo '{"name":"package-manager-apt","api_version":2,"version":"1.0.0","commands":[{"name":"install"}],"schemas":["item"]}'
 exit 0
fi
read -r request < "$2"
case "$request" in *'"command":"schema"'*)
 echo '{"type":"result","item":"schema","status":"installed","data":{"properties":{"item":{"type":"object"}}}}' > "$4"
 exit 0 ;;
esac
echo '{"type":"result","item":"nginx","status":"installed"}' > "$4"
`)
			bin = os.Getenv("PATH")
			boot, err := bootstrap.NewPluginBootstrap(true)
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(installers.SetPluginBootstrapForTesting(boot))
		})

		It("reports a service that could not be started", func() {
			host(map[string]string{"nginx.service": "nginx.service"}, "start nginx.service")
			output, err := rollback(false)
			Expect(err).To(MatchError(ContainSubstring("could not start nginx.service")))
			Expect(output).To(ContainSubstring("Application reinstalled successfully"))
			Expect(output).To(ContainSubstring("Failed to restart services: could not start nginx.service"))
			Expect(output).To(ContainSubstring("Rollback finished with errors!"))
			Expect(output).NotTo(ContainSubstring("Services checked and started"))
			Expect(output).NotTo(ContainSubstring("Rollback completed successfully!"))
		})

		It("reports files it could not restore, and still starts the service", func() {
			host(map[string]string{"nginx.service": "nginx.service"})
			Expect(os.Remove(filepath.Join(backup, "backup_info.txt"))).To(Succeed())
			output, err := rollback(true)
			Expect(err).To(MatchError(And(ContainSubstring("failed to restore config files"), ContainSubstring("failed to restore data files"))))
			Expect(output).To(ContainSubstring("Services checked and started if needed"))
			Expect(output).NotTo(ContainSubstring("Rollback completed successfully!"))
		})

		It("succeeds when every step does", func() {
			host(map[string]string{"nginx.service": "nginx.service"})
			output, err := rollback(true)
			Expect(err).NotTo(HaveOccurred())
			Expect(output).To(ContainSubstring("Rollback completed successfully!"))
		})
	})
})
