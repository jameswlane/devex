package status

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// A check that could not run must not look like one that found nothing (#1666).
var _ = Describe("Checks that can't run", func() {
	var bin string

	app := func(name string) *types.AppConfig {
		return &types.AppConfig{BaseConfig: types.BaseConfig{Name: name}, InstallMethod: "script"}
	}
	security := func(name string) []string { return CheckSecurityAndUpdates(context.Background(), app(name)) }
	logs := func(name string) []string { return AnalyzeApplicationLogs(context.Background(), app(name)) }
	// tool puts a shell script on PATH.
	tool := func(name, body string) {
		GinkgoHelper()
		path := filepath.Join(bin, name)
		Expect(os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o600)).To(Succeed())
		Expect(os.Chmod(path, 0o700)).To(Succeed()) //nolint:gosec // a command must be executable
	}
	file := func(path, content string) string {
		GinkgoHelper()
		Expect(os.MkdirAll(filepath.Dir(hostRoot+path), 0o700)).To(Succeed())
		Expect(os.WriteFile(hostRoot+path, []byte(content), 0o600)).To(Succeed())
		return hostRoot + path
	}
	unreadable := func(path string) {
		GinkgoHelper()
		if os.Geteuid() == 0 {
			Skip("root may read every file")
		}
		Expect(os.Chmod(file(path, "{}"), 0)).To(Succeed())
	}

	BeforeEach(func() {
		if runtime.GOOS == "windows" {
			Skip("uses shell scripts and Unix permissions")
		}
		bin = GinkgoT().TempDir()
		GinkgoT().Setenv("PATH", bin+":/usr/bin:/bin")
		previous := hostRoot
		hostRoot = GinkgoT().TempDir()
		DeferCleanup(func() { hostRoot = previous })
	})

	It("shows what a package query found before it failed, and the reason on one line", func() {
		DeferCleanup(installers.SetProviderPluginInfoForTesting(map[string]sdk.PluginInfo{"apt": {Commands: []sdk.PluginCommand{{Name: sdk.CommandRepositoryStatus}, {Name: sdk.CommandSecurityUpdates}}}}))
		DeferCleanup(installers.SetProviderRequestRunnerForTesting(func(_ context.Context, _ string, req sdk.Request) (sdk.Response, error) {
			if req.Command == sdk.CommandSecurityUpdates {
				return sdk.Response{Results: []sdk.Result{{Item: "git", Status: sdk.StatusPlanned, Data: []byte(`["update"]`)}}}, nil
			}
			resp := sdk.Response{Results: []sdk.Result{{Item: "git", Status: sdk.StatusFailed, Error: "apt broken\nbadly", Data: []byte(`["from a PPA"]`)}}}
			return resp, resp.Err()
		}))
		git := &types.AppConfig{InstallMethod: "apt", Packages: []string{"git"}}
		Expect(CheckRepositoryStatus(context.Background(), git)).To(Equal([]string{"from a PPA", "repository-status failed: git: apt broken badly"}))
		Expect(CheckSecurityAndUpdates(context.Background(), git)).To(Equal([]string{"update"}))
	})

	DescribeTable("gives the reason of a tool that fails", func(name, command, check string) {
		tool(command, "echo 'access denied' >&2; exit 1")
		Expect(security(name)).To(ContainElement("Failed to check " + check + ": access denied"))
	},
		Entry("Docker", "docker", "docker", "Docker security"),
		Entry("MySQL", "mysql", "mysql", "MySQL user accounts"),
		Entry("PostgreSQL", "postgresql", "psql", "PostgreSQL security"),
		Entry("Redis", "redis", "redis-cli", "Redis security"),
	)

	DescribeTable("names a configuration file that this user may not read", func(name, path, check string) {
		Expect(security(name)).To(BeEmpty())
		unreadable(path)
		Expect(security(name)).To(ConsistOf(And(HavePrefix("Failed to check "+check+": "), ContainSubstring(path), ContainSubstring("permission denied"))))
	},
		Entry("Nginx", "nginx", "/etc/nginx/nginx.conf", "Nginx security"),
		Entry("Apache", "apache2", "/etc/apache2/apache2.conf", "Apache security"),
		Entry("SSH", "ssh", "/etc/ssh/sshd_config", "SSH security"),
	)

	DescribeTable("gives the reason of a failed health check", func(name, command, script, expected string) {
		health := func() string { return RunHealthCheck(context.Background(), app(name)) }
		tool(command, "echo PONG")
		Expect(health()).To(Equal("healthy"))
		tool(command, script)
		Expect(health()).To(Equal(expected))
	},
		Entry("on stderr", "docker", "docker", "echo 'permission denied' >&2; exit 1", "Docker daemon not accessible: permission denied"),
		Entry("on stdout", "postgresql", "pg_isready", "echo '/tmp:5432 - no response'; exit 2", "PostgreSQL server not ready: /tmp:5432 - no response"),
		Entry("with exit status 0", "redis", "redis-cli", "echo 'NOAUTH Authentication required.'", "Redis server not responding: redis-cli ping: NOAUTH Authentication required."),
	)

	Describe("performance metrics", func() {
		metrics := func() (*PerformanceMetrics, error) {
			return CollectPerformanceMetrics(context.Background(), app("demo"))
		}

		It("reads them", func() {
			tool("pgrep", "echo 42; echo 43")
			tool("ps", "echo ' 1.5  2048  01:02:03'")
			Expect(metrics()).To(Equal(&PerformanceMetrics{ProcessID: 42, CPUUsage: 1.5, MemoryUsage: 2048 * 1024, Uptime: "01:02:03"}))
		})

		It("reads them with the real tools", func() {
			if _, err := exec.LookPath("pgrep"); err != nil {
				Skip("needs pgrep")
			}
			// No other process may have the name, and pgrep sees 15 letters of it.
			name := fmt.Sprintf("spec%d", os.Getpid())
			tool(name, "sleep 30; :")
			ctx, cancel := context.WithCancel(context.Background())
			process := exec.CommandContext(ctx, filepath.Join(bin, name)) //nolint:gosec // the script above
			Expect(process.Start()).To(Succeed())
			DeferCleanup(func() { cancel(); _ = process.Wait() })
			result, err := CollectPerformanceMetrics(context.Background(), app(name))
			Expect(err).NotTo(HaveOccurred())
			Expect(result.ProcessID).To(Equal(process.Process.Pid))
			Expect(result.MemoryUsage).To(BeNumerically(">", 0))
			Expect(result.Uptime).NotTo(BeEmpty())
		})

		It("has none on a host without pgrep", func() {
			GinkgoT().Setenv("PATH", bin)
			Expect(metrics()).To(BeNil())
		})

		It("prefers the process itself to one that only mentions its name", func() {
			tool("pgrep", `case "$1" in -x) echo 42;; *) echo 7;; esac`)
			tool("ps", `echo "1.0 $2 01:00"`)
			Expect(metrics()).To(HaveField("ProcessID", 42))
		})

		It("finds a process that runs under another name, but not for a language", func() {
			tool("pgrep", `case "$1" in -x) exit 1;; *) echo 7;; esac`)
			tool("ps", `echo "1.0 $2 01:00"`)
			Expect(metrics()).To(HaveField("ProcessID", 7))
			Expect(CollectPerformanceMetrics(context.Background(), app("go"))).To(BeNil())
		})

		DescribeTable("has none without a process", func(pgrep, ps string) {
			tool("pgrep", pgrep)
			tool("ps", ps)
			Expect(metrics()).To(BeNil())
		},
			Entry("none is found", "exit 1", "exit 3"),
			Entry("it ends before ps looks", "echo 42", "exit 1"),
		)

		DescribeTable("gives the reason of a failure", func(pgrep, ps, reason string) {
			tool("pgrep", pgrep)
			tool("ps", ps)
			result, err := metrics()
			Expect(err).To(MatchError(ContainSubstring(reason)))
			Expect(result).To(BeNil())
		},
			Entry("of pgrep", "echo 'pgrep: cannot read /proc' >&2; exit 3", "exit 1", "cannot read /proc"),
			Entry("of pgrep with status 2", "echo 'pgrep: bad pattern' >&2; exit 2", "exit 1", "bad pattern"),
			Entry("of ps", "echo 42", "echo 'ps: unrecognized option: p' >&2; exit 1", "unrecognized option"),
			Entry("unexpected output", "echo 42", "echo PID", "unexpected output of ps"),
		)
	})

	It("says that Docker's daemon.json can't be read", func() {
		unreadable("/etc/docker/daemon.json")
		Expect(CheckFileIntegrity(context.Background(), app("docker"))).To(ContainElement(HavePrefix("Failed to check Docker daemon.json: ")))
	})

	DescribeTable("checks daemon.json as Docker does", func(content string, valid bool) {
		file("/etc/docker/daemon.json", content)
		matcher := ContainElement(HavePrefix("Docker daemon.json is not valid JSON"))
		if valid {
			matcher = Not(matcher)
		}
		Expect(CheckFileIntegrity(context.Background(), app("docker"))).To(matcher)
	},
		Entry("empty", "", true), Entry("blank", " \n", true), Entry("an object", "{}", true), Entry("broken", "{", false),
	)

	DescribeTable("says that a log file can't be read", func(name, path, check string) {
		Expect(logs(name)).To(BeEmpty())
		unreadable(path)
		Expect(logs(name)).To(ConsistOf(And(HavePrefix("Failed to check "+check+" logs: "), ContainSubstring("ermission denied"))))
	},
		Entry("MySQL", "mysql", "/var/log/mysql/error.log", "MySQL"),
		Entry("Nginx", "nginx", "/var/log/nginx/error.log", "Nginx"),
		Entry("Apache", "httpd", "/var/log/httpd/error_log", "Apache"),
	)

	Describe("the service journal", func() {
		all := func() [][]string {
			return [][]string{logs("docker"), logs("postgresql"), logs("redis"), logs("jenkins"), AnalyzeSystemdLogs(context.Background(), "nginx.service")}
		}

		DescribeTable("says once that this user may not read it", func(script string) {
			tool("journalctl", script)
			for _, issues := range all() {
				Expect(issues).To(Equal([]string{"Failed to check service logs: " + errJournalUnreadable.Error()}))
			}
		},
			Entry("other users' entries are left out", `case "$*" in *-q*) ;; *) echo "Hint: You are currently not seeing messages from other users and the system." >&2; echo "-- No entries --";; esac`),
			Entry("no file can be opened", `echo "No journal files were opened due to insufficient permissions." >&2; exit 1`),
		)

		It("gives the reason of another failure", func() {
			tool("journalctl", `echo "Failed to open journal" >&2; exit 1`)
			for _, issues := range all() {
				Expect(issues).To(ConsistOf(And(HavePrefix("Failed to check service logs: "), HaveSuffix("exit status 1: Failed to open journal"))))
			}
		})

		DescribeTable("has nothing to report", func(script string) {
			tool("journalctl", script)
			for _, issues := range all() {
				Expect(issues).To(BeEmpty())
			}
		},
			Entry("without entries", `echo "-- No entries --"`),
			Entry("without a journal", `echo "No journal files were found." >&2; echo "-- No entries --"`),
		)

		It("has nothing to report on a host without systemd", func() {
			GinkgoT().Setenv("PATH", bin)
			for _, issues := range all() {
				Expect(issues).To(BeEmpty())
			}
		})

		It("reads both names of the Redis service", func() {
			tool("journalctl", `case "$*" in *"-u redis.service"*"-u redis-server.service"*) echo "Jan 01 00:00:00 host redis-server[1]: WARNING overcommit";; esac`)
			Expect(logs("redis")).To(Equal([]string{"Redis: WARNING overcommit"}))
		})

		It("counts the errors of Docker that it leaves out", func() {
			tool("journalctl", `for i in 1 2 3 4 5; do echo "Jan 01 00:00:00 host dockerd[1]: error $i"; done`)
			Expect(logs("docker")).To(Equal([]string{"Docker error: error 1", "Docker error: error 2", "Docker error: error 3", "Docker has 2 additional errors in the last hour"}))
		})
	})

	It("recognises an issue that only says a check could not run", func() {
		Expect(CouldNotCheck(FailedCheck("Redis security", errors.New("the server is not running")))).To(BeTrue())
		Expect(CouldNotCheck("repository-status failed: git: snapd is not running")).To(BeTrue())
		Expect(CouldNotCheck("Health check failed: Docker daemon not accessible")).To(BeFalse())
	})
})

var _ = Describe("Security checks", func() {
	check := func(name string) []string {
		return CheckSecurityAndUpdates(context.Background(), &types.AppConfig{BaseConfig: types.BaseConfig{Name: name}, InstallMethod: "script"})
	}
	// prints puts a shell script on PATH that prints text.
	prints := func(command, script string) {
		GinkgoHelper()
		bin := GinkgoT().TempDir()
		Expect(os.WriteFile(filepath.Join(bin, command), []byte("#!/bin/sh\n"+script+"\n"), 0o600)).To(Succeed())
		Expect(os.Chmod(filepath.Join(bin, command), 0o700)).To(Succeed()) //nolint:gosec // a command must be executable
		GinkgoT().Setenv("PATH", bin+":/usr/bin:/bin")
	}

	BeforeEach(func() {
		if runtime.GOOS == "windows" {
			Skip("uses shell scripts")
		}
		previous := hostRoot
		hostRoot = GinkgoT().TempDir()
		DeferCleanup(func() { hostRoot = previous })
	})

	DescribeTable("reads what Docker says about registries", func(config string, insecure bool) {
		prints("docker", `cat <<'JSON'
{"ServerVersion":"29.1.3","SecurityOptions":["name=apparmor"],"RegistryConfig":`+config+`}
JSON`)
		if insecure {
			Expect(check("docker")).To(Equal([]string{"Docker configured with insecure registries"}))
		} else {
			Expect(check("docker")).To(BeEmpty())
		}
	},
		Entry("the defaults", `{"InsecureRegistryCIDRs":["::1/128","127.0.0.0/8"],"IndexConfigs":{"docker.io":{"Secure":true}}}`, false),
		Entry("an insecure host", `{"InsecureRegistryCIDRs":["::1/128","127.0.0.0/8"],"IndexConfigs":{"docker.io":{"Secure":true},"registry.local:5000":{"Secure":false}}}`, true),
		Entry("an insecure network", `{"InsecureRegistryCIDRs":["10.0.0.0/8","127.0.0.0/8"],"IndexConfigs":{"docker.io":{"Secure":true}}}`, true),
	)

	It("does not judge Podman's docker command", func() {
		prints("docker", `echo '{"host":{}}'`)
		Expect(check("docker")).To(ConsistOf(HavePrefix("Failed to check Docker security: ")))
	})

	DescribeTable("reads what Redis says", func(password, bind string, expected ...string) {
		prints("redis-cli", `case "$3" in requirepass) printf '`+password+`\n';; bind) printf '`+bind+`\n';; esac`)
		Expect(check("redis")).To(HaveExactElements(expected))
	},
		Entry("a password is set", `requirepass\nsecret`, `bind\n127.0.0.1 -::1`),
		Entry("no password", `requirepass\n`, `bind\n127.0.0.1`, "Redis authentication not configured"),
		Entry("the default of Redis 7", `requirepass\nsecret`, `bind\n* -::*`, "Redis bound to all interfaces (security risk)"),
		Entry("a password is needed to ask", `NOAUTH Authentication required.\n`, ``,
			"Failed to check Redis security: redis-cli CONFIG GET requirepass: NOAUTH Authentication required."),
	)

	DescribeTable("knows old MySQL versions", func(version string, old bool) {
		prints("mysql", `[ "$1" = --version ] && echo '`+version+`' || true`)
		if old {
			Expect(check("mysql")).To(Equal([]string{"MySQL version may have known security vulnerabilities"}))
		} else {
			Expect(check("mysql")).To(BeEmpty())
		}
	},
		Entry("MySQL 5.6", "mysql  Ver 14.14 Distrib 5.6.51, for Linux (x86_64)", true),
		Entry("MySQL 8", "mysql  Ver 8.0.45-0ubuntu0.24.04.1 for Linux on x86_64 ((Ubuntu))", false),
		Entry("MariaDB 10.5.6", "mysql  Ver 15.1 Distrib 10.5.6-MariaDB, for debian-linux-gnu (x86_64)", false),
	)

	Describe("server configuration files", func() {
		write := func(files map[string]string) {
			GinkgoHelper()
			for path, content := range files {
				Expect(os.MkdirAll(filepath.Dir(hostRoot+path), 0o700)).To(Succeed())
				Expect(os.WriteFile(hostRoot+path, []byte(content), 0o600)).To(Succeed())
			}
		}

		const passwords = "SSH password authentication enabled (prefer key-based)"
		DescribeTable("reads SSH settings as OpenSSH does", func(files map[string]string, expected ...string) {
			write(files)
			Expect(check("ssh")).To(HaveExactElements(expected))
		},
			Entry("comments are not settings", map[string]string{"/etc/ssh/sshd_config": "# PermitRootLogin yes\n#X11Forwarding yes\nPasswordAuthentication no\n"}),
			Entry("passwords are allowed by default", map[string]string{"/etc/ssh/sshd_config": "#PasswordAuthentication no\n"}, passwords),
			Entry("other spellings", map[string]string{"/etc/ssh/sshd_config": "permitrootlogin   yes\nX11Forwarding=yes\nPasswordAuthentication \"no\"\n"},
				"SSH root login is enabled", "SSH X11 forwarding enabled (potential security risk)"),
			Entry("the first value wins, also from an included file", map[string]string{
				"/etc/ssh/sshd_config":                      "Include /etc/ssh/sshd_config.d/*.conf\nPasswordAuthentication yes\nPermitRootLogin no\n",
				"/etc/ssh/sshd_config.d/50-cloud-init.conf": "PasswordAuthentication no\nPermitRootLogin yes",
			}, "SSH root login is enabled"),
			Entry("a Match block allows it for some users", map[string]string{
				"/etc/ssh/sshd_config": "PasswordAuthentication no\nPermitRootLogin no\nMatch User demo\n\tPasswordAuthentication yes\nMatch Address 10.0.0.0/8\n\tPermitRootLogin yes\n",
			}, "SSH root login is enabled", passwords),
			Entry("a Match block forbids it only for some users", map[string]string{
				"/etc/ssh/sshd_config": "Match User demo\n\tPasswordAuthentication no\n",
			}, passwords),
			Entry("a Match block for all", map[string]string{
				"/etc/ssh/sshd_config": "Match User demo\n\tX11Forwarding no\nMatch all\n\tPasswordAuthentication no\n",
			}),
			Entry("a Match block ends with its file", map[string]string{
				"/etc/ssh/sshd_config":             "Include sshd_config.d/*.conf\nPasswordAuthentication no\n",
				"/etc/ssh/sshd_config.d/demo.conf": "Match User demo\n\tX11Forwarding no\n",
			}),
		)

		It("reads the files that Nginx includes", func() {
			headers := "add_header X-Frame-Options DENY;\nadd_header X-Content-Type-Options nosniff;\nadd_header X-XSS-Protection 0;\nadd_header Strict-Transport-Security max-age=1;\n"
			write(map[string]string{
				"/etc/nginx/nginx.conf":            "http {\n\tinclude /etc/nginx/conf.d/*.conf;\n}\n",
				"/etc/nginx/conf.d/security.conf":  "server_tokens off;\ninclude snippets/headers.conf;\n",
				"/etc/nginx/snippets/headers.conf": headers,
			})
			Expect(check("nginx")).To(BeEmpty())
		})

		It("reads the files that Apache includes", func() {
			write(map[string]string{
				"/etc/apache2/apache2.conf":               "IncludeOptional conf-enabled/*.conf\n<Directory /srv>\n\tOptions -Indexes\n</Directory>\n",
				"/etc/apache2/conf-enabled/security.conf": "ServerTokens Prod\nServerSignature Off\n",
			})
			Expect(check("apache2")).To(BeEmpty())
			write(map[string]string{"/etc/apache2/conf-enabled/site.conf": "Options +FollowSymLinks +Indexes\n"})
			Expect(check("apache2")).To(Equal([]string{"Apache directory browsing may be enabled"}))
		})

		It("says that files include each other without end", func() {
			write(map[string]string{"/etc/ssh/sshd_config": "PasswordAuthentication no\nInclude sshd_config\n"})
			Expect(check("ssh")).To(Equal([]string{"Failed to check SSH security: /etc/ssh/sshd_config: more than 16 files include each other"}))
		})

		It("reads a file behind an absolute link", func() {
			write(map[string]string{"/srv/sshd_config": "PasswordAuthentication no\n", "/etc/ssh/other": ""})
			Expect(os.Symlink(hostRoot+"/srv/sshd_config", hostRoot+"/etc/ssh/sshd_config")).To(Succeed())
			Expect(check("ssh")).To(BeEmpty())
		})

		DescribeTable("names an included file or folder that this user may not read", func(path string) {
			if os.Geteuid() == 0 {
				Skip("root may read every file")
			}
			write(map[string]string{
				"/etc/ssh/sshd_config":               "Include sshd_config.d/*.conf\n",
				"/etc/ssh/sshd_config.d/custom.conf": "PermitRootLogin yes\n",
			})
			Expect(os.Chmod(hostRoot+path, 0)).To(Succeed())
			DeferCleanup(os.Chmod, hostRoot+path, os.FileMode(0o700))
			Expect(check("ssh")).To(ConsistOf(And(HavePrefix("Failed to check SSH security: "), ContainSubstring(path+": permission denied"))))
		},
			Entry("file", "/etc/ssh/sshd_config.d/custom.conf"),
			Entry("folder", "/etc/ssh/sshd_config.d"),
		)
	})

	It("ignores comments in pg_hba.conf", func() {
		prints("psql", `case "$*" in "-w "*hba_file*) echo /pg_hba.conf;; "-w "*) echo postgres;; *) exit 2;; esac`)
		write := func(content string) {
			GinkgoHelper()
			Expect(os.WriteFile(hostRoot+"/pg_hba.conf", []byte(content), 0o600)).To(Succeed())
		}
		write("# METHOD can be \"trust\", \"reject\", \"md5\".\n# host all all 0.0.0.0/0 md5\nlocal all all peer\n")
		Expect(check("postgres")).To(BeEmpty())
		write("local all all trust\n")
		Expect(check("postgres")).To(Equal([]string{"PostgreSQL using insecure 'trust' authentication"}))
	})

	It("does not count a setting that is commented out", func() {
		Expect(os.MkdirAll(hostRoot+"/etc/nginx", 0o700)).To(Succeed())
		Expect(os.WriteFile(hostRoot+"/etc/nginx/nginx.conf", []byte("http {\n\t# server_tokens off;\n}\n"), 0o600)).To(Succeed())
		Expect(check("nginx")).To(ContainElement(ContainSubstring("server tokens not disabled")))
	})
})

var _ = Describe("Log entries", func() {
	DescribeTable("knows which ones are from the last hour", func(layout, rest string) {
		now := time.Now()
		if layout == time.RFC3339Nano {
			now = now.UTC()
		}
		Expect(isRecentLogEntry(now.Add(-time.Minute).Format(layout) + rest)).To(BeTrue())
		Expect(isRecentLogEntry(now.Add(-2*time.Hour).Format(layout) + rest)).To(BeFalse())
	},
		Entry("MySQL", time.RFC3339Nano, " 0 [Warning] [MY-010068] [Server] CA certificate is self signed."),
		Entry("MariaDB", "2006-01-02 15:04:05", " 0 [Warning] You need to use --log-bin"),
		Entry("Nginx", "2006/01/02 15:04:05", " [error] 1#1: *1 open() failed"),
		Entry("Apache", "[Mon Jan 02 15:04:05.000000 2006", "] [core:error] [pid 1] AH00126"),
	)

	It("counts an entry without a time as recent", func() {
		Expect(isRecentLogEntry("[Warning] something")).To(BeTrue())
	})

	It("finds the errors of Apache 2.4", func() {
		if runtime.GOOS == "windows" {
			Skip("uses tail")
		}
		previous := hostRoot
		hostRoot = GinkgoT().TempDir()
		DeferCleanup(func() { hostRoot = previous })
		Expect(os.MkdirAll(hostRoot+"/var/log/apache2", 0o700)).To(Succeed())
		Expect(os.WriteFile(hostRoot+"/var/log/apache2/error.log", []byte("[core:error] [pid 1] AH00126: Invalid URI\n[core:notice] fine\n"), 0o600)).To(Succeed())
		Expect(analyzeApacheLogs(context.Background())).To(HaveExactElements(ContainSubstring("AH00126")))
	})
})
