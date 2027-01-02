//go:build e2e

package e2etry_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
)

type outcome struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail"`
}

// tryCommand runs the devex binary in DEVEX_E2E_BINARY with a home folder full
// of planted keys, tokens and engine settings.
func tryCommand(engine string, args ...string) (*exec.Cmd, string, *bytes.Buffer) {
	GinkgoHelper()
	binary := os.Getenv("DEVEX_E2E_BINARY")
	if binary == "" {
		Skip("set DEVEX_E2E_BINARY to a devex binary")
	}
	home := GinkgoT().TempDir()
	cmd := exec.Command(binary, append([]string{"try"}, args...)...)
	cmd.Env = engineIsolatedEnv(engine, home, "trycanary-"+randomHex(6), true)
	// Keep Podman's XDG_DATA_HOME, but never pick up the caller's installed plugins.
	data := filepath.Join(home, ".local", "share", "devex")
	cmd.Env = append(cmd.Env, "DEVEX_DATA_DIR="+data)
	if plugins := os.Getenv("DEVEX_E2E_PLUGINS"); plugins != "" {
		// try copies the plugins used by the plan. Fail if one is missing
		// instead of silently downloading a release inside the container.
		dir, err := filepath.Abs(plugins)
		Expect(err).NotTo(HaveOccurred())
		Expect(dir).To(BeADirectory())
		Expect(os.MkdirAll(data, 0o700)).To(Succeed())
		Expect(os.Symlink(dir, filepath.Join(data, "plugins"))).To(Succeed())
		_, err = testhelper.SeedProviderIndex(cmd.Env)
		Expect(err).NotTo(HaveOccurred())
		cmd.Env = append(cmd.Env, "DEVEX_PLUGIN_REGISTRY_URL=http://127.0.0.1:1")
	}
	owner := ownerLabelForHome(home)
	DeferCleanup(func() { forceRemoveContainers(engine, listContainersByOwner(engine, owner)) })
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	return cmd, home, &out
}

func outcomes(home string) map[string]outcome {
	GinkgoHelper()
	data, err := os.ReadFile(filepath.Join(home, ".local", "state", "devex", "try", "result.json"))
	Expect(err).NotTo(HaveOccurred())
	var groups []outcome
	Expect(json.Unmarshal(data, &groups)).To(Succeed())
	byName := map[string]outcome{}
	for _, g := range groups {
		byName[g.Name] = g
	}
	return byName
}

func homeFiles(home string) []string {
	GinkgoHelper()
	var files []string
	Expect(filepath.WalkDir(home, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() {
			files = append(files, strings.TrimPrefix(path, home+"/"))
		}
		return err
	})).To(Succeed())
	return files
}

var _ = Describe("The devex try command", Label("command"), func() {
	var engines []string
	BeforeEach(func() {
		engines = availableEngines()
		if len(engines) == 0 {
			Skip("no local Docker or Podman engine available on this host")
		}
	})

	It("tells what worked, failed and was not tried, and takes nothing of this computer along", Label("system"), func() {
		for _, engine := range engines {
			By("trying the configuration with " + engine)
			cmd, home, out := tryCommand(engine, "--config", filepath.Join("testdata", "trial.yaml"))
			allowed := filepath.Join(home, "allowed.conf")
			Expect(os.WriteFile(allowed, []byte("color = true\n"), 0o600)).To(Succeed())
			Expect(os.WriteFile(filepath.Join(home, "private.conf"), []byte("name = trycanary-0\n"), 0o600)).To(Succeed())
			cmd.Args = append(cmd.Args, "--allow-file", allowed)
			before := homeFiles(home)

			err := cmd.Run()
			AddReportEntry(engine, out.String())
			var exit *exec.ExitError
			Expect(errors.As(err, &exit)).To(BeTrue(), "one step fails: %v\n%s", err, out)
			Expect(exit.ExitCode()).To(Equal(1), out.String())

			Expect(strings.ToLower(out.String())).To(ContainSubstring("engine: " + engine + "\n"))
			if image := os.Getenv("DEVEX_E2E_IMAGE"); image != "" {
				Expect(out.String()).To(MatchRegexp(`Image: (docker\.io/)?(library/)?%s \(`, regexp.QuoteMeta(image)))
			}
			results := outcomes(home)
			for name, want := range map[string][2]string{
				"try-works":        {"worked", "installed with"},
				"try-spy":          {"worked", "installed with"},
				"try-allowed-file": {"worked", "allowed.conf is present"},
				"Git":              {"worked", "2 settings applied"},
				"try-fails":        {"failed", "devex-try-no-such-package"},
				"try-service":      {"not tried", "service: no systemd in a container (the program itself installed)"},
				"try-login-shell":  {"not tried", "login shell"},
				"try-desktop":      {"not tried", "no desktop"},
				"try-home-file":    {"not tried", "--allow-file"},
				"PostgreSQL":       {"not tried", "runs in Docker"},
			} {
				Expect(results[name].Status).To(Equal(want[0]), "%s: %+v\n%s", name, results[name], out)
				Expect(results[name].Detail).To(ContainSubstring(want[1]), name)
			}
			Expect(out.String()).To(ContainSubstring("This computer was not changed."))
			Expect(out.String()).NotTo(MatchRegexp(`trycanary-[0-9a-f]{6}|real\.person@`))

			Expect(listContainersByOwner(engine, ownerLabelForHome(home))).To(BeEmpty())
			added := []string{}
			for _, file := range homeFiles(home) {
				// Podman keeps its own files below a folder with this name.
				if !strings.Contains(file, "containers/") && !slices.Contains(before, file) {
					added = append(added, file)
				}
			}
			Expect(added).To(ConsistOf(".local/state/devex/try/output.log", ".local/state/devex/try/result.json"))
			log, err := os.ReadFile(filepath.Join(home, ".local", "state", "devex", "try", "output.log"))
			Expect(err).NotTo(HaveOccurred())
			Expect(string(log)).NotTo(MatchRegexp(`trycanary-[0-9a-f]{6}|real\.person@`))
		}
	})

	DescribeTable("leaves no container behind when it's stopped during the installation",
		func(signal syscall.Signal) {
			for _, engine := range engines {
				By(signal.String() + " with " + engine)
				cmd, home, _ := tryCommand(engine, "--config", filepath.Join("testdata", "trial.yaml"))
				out := &lockedBuffer{}
				cmd.Stdout, cmd.Stderr = out, out
				Expect(cmd.Start()).To(Succeed())
				done := make(chan error, 1)
				go func() { done <- cmd.Wait() }()
				Eventually(out.String, 4*time.Minute, 200*time.Millisecond).Should(ContainSubstring("Copying files"))
				owner := ownerLabelForHome(home)
				Expect(listContainersByOwner(engine, owner)).To(HaveLen(1))

				Expect(cmd.Process.Signal(signal)).To(Succeed())
				var err error
				Eventually(done, 40*time.Second).Should(Receive(&err))
				if signal != syscall.SIGKILL {
					var exit *exec.ExitError
					Expect(errors.As(err, &exit)).To(BeTrue(), out.String())
					Expect(exit.ExitCode()).To(Equal(1), out.String())
					Expect(out.String()).To(ContainSubstring("the trial was canceled"))
				}
				Eventually(func() []string { return listContainersByOwner(engine, owner) }, 15*time.Second, 250*time.Millisecond).Should(BeEmpty())
			}
		},
		Entry("Ctrl+C", syscall.SIGINT),
		Entry("a stop signal", syscall.SIGTERM),
		Entry("a closed terminal", syscall.SIGHUP),
		Entry("kill -9", syscall.SIGKILL),
	)

	It("never counts a vendor script that skips its service as worked", Label("vendor"), func() {
		for _, engine := range engines {
			cmd, home, out := tryCommand(engine, "Tailscale")
			err := cmd.Run()
			var exit *exec.ExitError
			Expect(errors.As(err, &exit)).To(BeTrue(), out.String())
			Expect(exit.ExitCode()).To(Equal(3), out.String())
			Expect(strings.ToLower(out.String())).To(ContainSubstring("engine: " + engine + "\n"))
			Expect(outcomes(home)["Tailscale"]).To(And(
				HaveField("Status", "not tried"),
				HaveField("Detail", ContainSubstring("service: no systemd in a container")),
			))
		}
	})
})
