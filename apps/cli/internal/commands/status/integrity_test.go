package status

import (
	"context"
	"os"
	"path/filepath"
	"runtime"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
)

var _ = Describe("File integrity", func() {
	var home string

	check := func(name string) []string {
		return CheckFileIntegrity(context.Background(), &types.AppConfig{BaseConfig: types.BaseConfig{Name: name}, InstallMethod: "apt"})
	}
	setMode := func(path string, mode os.FileMode) { Expect(os.Chmod(path, mode)).To(Succeed()) }
	// create makes an empty file and the folders leading to it.
	create := func(path string) {
		GinkgoHelper()
		Expect(os.MkdirAll(filepath.Dir(path), 0o700)).To(Succeed())
		Expect(os.WriteFile(path, nil, 0o600)).To(Succeed())
	}
	script := func(dir, name, body string) {
		GinkgoHelper()
		create(filepath.Join(dir, name))
		Expect(os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body+"\n"), 0o600)).To(Succeed())
		setMode(filepath.Join(dir, name), 0o700)
	}

	BeforeEach(func() {
		if runtime.GOOS == "windows" {
			Skip("checks Unix paths and permissions")
		}
		home = GinkgoT().TempDir()
		testhost.SetHome(GinkgoT(), home)
		for _, name := range []string{"GIT_CONFIG_GLOBAL", "XDG_CONFIG_HOME", "GOPATH", "JENKINS_HOME"} {
			GinkgoT().Setenv(name, "")
		}
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())
		previous := hostRoot
		hostRoot = GinkgoT().TempDir()
		DeferCleanup(func() { hostRoot = previous })
	})

	DescribeTable("reports a file as missing only when it doesn't exist (#1517)", func(app, file, issue string) {
		Expect(check(app)).To(ContainElement(issue))

		create(hostRoot + file)
		Expect(check(app)).NotTo(ContainElement(issue))

		if os.Geteuid() == 0 {
			Skip("root may enter every folder")
		}
		dir := filepath.Dir(hostRoot + file)
		setMode(dir, 0)
		DeferCleanup(setMode, dir, os.FileMode(0o700))
		Expect(check(app)).NotTo(ContainElement(issue))
	},
		Entry("Redis", "redis", "/etc/redis/redis.conf", "Redis configuration file not found"),
		Entry("MySQL", "mysql", "/etc/mysql/my.cnf", "MySQL configuration file not found"),
		Entry("Apache", "apache2", "/etc/apache2/apache2.conf", "Apache configuration file not found"),
		Entry("PostgreSQL", "postgresql", "/var/lib/postgresql", "PostgreSQL directory missing: /var/lib/postgresql"),
		Entry("Nginx", "nginx", "/etc/nginx/nginx.conf", "Nginx path missing: /etc/nginx/nginx.conf"),
		Entry("Docker", "docker", "/var/run/docker.sock", "Critical Docker file missing: /var/run/docker.sock"),
	)

	DescribeTable("does the same for files in the home folder (#1517)", func(app, file, issue string) {
		hostRoot = ""
		Expect(check(app)).To(ContainElement(issue))

		create(filepath.Join(home, file))
		Expect(check(app)).NotTo(ContainElement(issue))

		if os.Geteuid() == 0 {
			Skip("root may enter every folder")
		}
		dir := filepath.Dir(filepath.Join(home, file))
		setMode(dir, 0)
		DeferCleanup(setMode, dir, os.FileMode(0o700))
		Expect(check(app)).NotTo(ContainElement(issue))
	},
		Entry("Git", "git", ".gitconfig", "Git configuration file missing (~/.gitconfig)"),
		Entry("Git's XDG file", "git", ".config/git/config", "Git configuration file missing (~/.gitconfig)"),
		Entry("Jenkins", "jenkins", ".jenkins", "Jenkins home directory missing"),
		Entry("npm", "node", ".npm", "NPM cache directory not initialized"),
		Entry("pip", "python", ".cache/pip", "Python pip cache directory not initialized"),
		Entry("Go", "go", "go", "Go workspace directory missing"),
	)

	It("looks for the Git configuration where GIT_CONFIG_GLOBAL points", func() {
		hostRoot = ""
		create(filepath.Join(home, ".gitconfig"))
		custom := filepath.Join(home, "custom")
		GinkgoT().Setenv("GIT_CONFIG_GLOBAL", custom)
		issue := "Git configuration file missing (" + custom + ")"
		Expect(check("git")).To(ContainElement(issue))
		create(custom)
		Expect(check("git")).NotTo(ContainElement(issue))
	})

	DescribeTable("accepts PostgreSQL's folder on other distributions", func(dir string) {
		Expect(check("postgresql")).To(HaveLen(2))
		create(hostRoot + dir + "/data")
		Expect(check("postgresql")).To(BeEmpty())
	},
		Entry("Fedora and openSUSE", "/var/lib/pgsql"),
		Entry("Arch", "/var/lib/postgres"),
	)

	It("looks for Jenkins where its packages and JENKINS_HOME put it", func() {
		missing := ContainElement("Jenkins home directory missing")
		Expect(check("jenkins")).To(missing)
		create(hostRoot + "/var/lib/jenkins/config.xml")
		Expect(check("jenkins")).To(ConsistOf("Jenkins file/directory missing: secrets", "Jenkins file/directory missing: plugins"))
		GinkgoT().Setenv("JENKINS_HOME", "/srv/jenkins")
		Expect(check("jenkins")).To(missing)
		create(hostRoot + "/srv/jenkins/config.xml")
		Expect(check("jenkins")).NotTo(missing)
	})

	Describe("server configuration tests", func() {
		var sbin string
		const (
			alert  = `echo 'nginx: [alert] could not open error log file: open() "/var/log/nginx/error.log" failed (13: Permission denied)' >&2; `
			syntax = "Nginx configuration syntax error"
			health = "Nginx configuration test failed"
		)

		BeforeEach(func() {
			sbin = GinkgoT().TempDir()
			previous := SbinDir
			SbinDir = sbin
			DeferCleanup(func() { SbinDir = previous })
		})
		healthOf := func(name string) string {
			return RunHealthCheck(context.Background(), &types.AppConfig{BaseConfig: types.BaseConfig{Name: name}, InstallMethod: "apt"})
		}

		DescribeTable("calls the nginx configuration broken only when nginx says so", func(nginx string, valid bool) {
			script(sbin, "nginx", nginx)
			if valid {
				Expect(check("nginx")).NotTo(ContainElement(syntax))
				Expect(healthOf("nginx")).To(Equal("healthy"))
			} else {
				Expect(check("nginx")).To(ContainElement(syntax))
				Expect(healthOf("nginx")).To(Equal(health))
			}
		},
			Entry("a valid one", "exit 0", true),
			Entry("a user who may not write the PID file", alert+`echo '[emerg] 1#1: open() "/run/nginx.pid" failed (13: Permission denied)' >&2; exit 1`, true),
			Entry("a user who may not read a TLS key", `echo '[emerg] 1#1: cannot load certificate key "/etc/ssl/private/a.key": BIO_new_file() failed (SSL: error:8000000D:system library::Permission denied:calling fopen)' >&2; exit 1`, true),
			Entry("a syntax error, seen by a user who may not open the log", alert+`echo '[emerg] 1#1: unknown directive "bogus" in /etc/nginx/nginx.conf:1' >&2; exit 1`, false),
			Entry("a failure without a reason", "exit 1", false),
		)

		It("doesn't call the Apache configuration broken when this user may not look at a TLS key", func() {
			if os.Geteuid() == 0 {
				Skip("root may enter every folder")
			}
			create(hostRoot + "/etc/apache2/apache2.conf")
			key := filepath.Join(GinkgoT().TempDir(), "private", "a.key")
			script(sbin, "apache2ctl", `echo "SSLCertificateKeyFile: file '`+key+`' does not exist or is empty" >&2; exit 1`)
			Expect(check("apache2")).To(ContainElement("Apache configuration syntax error"))

			create(key)
			setMode(filepath.Dir(key), 0)
			DeferCleanup(setMode, filepath.Dir(key), os.FileMode(0o700))
			Expect(check("apache2")).To(BeEmpty())
			Expect(healthOf("apache2")).To(Equal("healthy"))
		})

		It("prefers the server on PATH", func() {
			script(sbin, "nginx", "exit 1")
			bin := GinkgoT().TempDir()
			script(bin, "nginx", "exit 0")
			GinkgoT().Setenv("PATH", bin)
			Expect(healthOf("nginx")).To(Equal("healthy"))
		})

		DescribeTable("finds Apache's own command in a folder that isn't on PATH", func(command string) {
			create(hostRoot + "/etc/apache2/apache2.conf")
			script(sbin, command, "exit 1")
			Expect(check("apache2")).To(ContainElement("Apache configuration syntax error"))
			Expect(healthOf("apache2")).To(Equal("Apache configuration test failed"))
			script(sbin, command, "exit 0")
			Expect(check("apache2")).To(BeEmpty())
			Expect(healthOf("apache2")).To(Equal("healthy"))
		},
			Entry("on Debian", "apache2ctl"), Entry("on Fedora", "httpd"),
		)
	})
})
