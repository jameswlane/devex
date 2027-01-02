//go:build e2e

package e2etry_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/trybox"
)

const helperModeEnv = "DEVEX_TRY_E2E_HELPER"

func TestE2ETry(t *testing.T) {
	if mode := os.Getenv(helperModeEnv); mode != "" {
		os.Exit(runHelper(mode))
	}
	RegisterFailHandler(Fail)
	RunSpecs(t, "DevEx trybox real-engine E2E suite")
}

func runHelper(mode string) int {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	switch mode {
	case "isolation":
		return runIsolationHelper(ctx)
	case "fedora-sudo":
		return runFedoraSudoHelper(ctx)
	case "keep":
		return runKeepHelper(ctx)
	case "kill-stage":
		return runKillStageHelper(ctx)
	default:
		_, _ = fmt.Fprintf(os.Stderr, "unknown helper mode: %s\n", mode)
		return 2
	}
}

// expectedEngine fails when DevEx picks another engine than the one under test.
func expectedEngine(ctx context.Context) (*trybox.Engine, error) {
	eng, err := trybox.FindEngine(ctx)
	if err != nil {
		return nil, err
	}
	if want := os.Getenv("DEVEX_TRY_EXPECT_ENGINE"); !strings.EqualFold(eng.Name(), want) {
		return nil, fmt.Errorf("expected engine %s, got %s", want, eng.Name())
	}
	return eng, nil
}

func runIsolationHelper(ctx context.Context) int {
	eng, err := expectedEngine(ctx)
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "FindEngine: %v\n", err)
		return 1
	}
	choice, err := trybox.ImageFor(platform.DetectionResult{
		OS: "linux", Distribution: "ubuntu", Version: "24.04", Architecture: runtime.GOARCH,
	})
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "ImageFor: %v\n", err)
		return 1
	}

	canaryPrefix := os.Getenv("DEVEX_TRY_CANARY_PREFIX")
	hostSrc := os.Getenv("DEVEX_TRY_HOST_FILE")
	opts := trybox.Options{
		Image: choice.Image,
		Files: []trybox.File{
			{Path: trybox.Dir + "/copied-root.txt", Source: hostSrc, Mode: 0o644, Owned: false},
			{Path: trybox.Home + "/.config/devex/nested/user.txt", Data: []byte("user-owned-data\n"), Mode: 0o600, Owned: true},
		},
		Env: map[string]string{
			"DEVEX_TRY_EXPECTED": "only-this-value",
		},
		Progress: os.Stdout,
		Log:      os.Stderr,
	}

	box, err := eng.Start(ctx, opts)
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "Start: %v\n", err)
		return 1
	}
	defer func() {
		if closeErr := box.Close(); closeErr != nil {
			_, _ = fmt.Fprintf(os.Stderr, "Close: %v\n", closeErr)
		}
	}()

	checkScript := fmt.Sprintf(`set -eu
[ "$(id -u)" = "1000" ]
[ "$(whoami)" = "devex" ]
[ "$(pwd)" = "/home/devex" ]
[ "$(sudo -n id -u)" = "0" ]
if touch %s/should-fail 2>/dev/null; then
	echo "ERROR: Dir was writable by devex" >&2
	exit 10
fi
printf 'probe-ok\n' > %s/probe.txt
[ "$(cat %s/copied-root.txt)" = "root-file-content" ]
[ "$(stat -c '%%u:%%a' %s/copied-root.txt)" = "0:644" ]
[ "$(cat %s/.config/devex/nested/user.txt)" = "user-owned-data" ]
[ "$(stat -c '%%u:%%a' %s/.config/devex/nested/user.txt)" = "1000:600" ]
[ "$(stat -c '%%u' %s/.config/devex/nested)" = "1000" ]
[ "${DEVEX_TRY_EXPECTED:-}" = "only-this-value" ]
for bad in HTTP_PROXY HTTPS_PROXY http_proxy https_proxy AWS_ACCESS_KEY_ID GH_TOKEN LEAKED_PODMAN_CONF; do
	eval "val=\${$bad:-}"
	if [ -n "$val" ]; then
		echo "ERROR: leaked env var $bad" >&2
		exit 11
	fi
done
if env | grep -F %q >/dev/null 2>&1; then
	echo "ERROR: canary found in env" >&2
	exit 12
fi
for badpath in /leaked-volume /var/run/docker.sock /run/docker.sock /var/run/podman/podman.sock /run/podman/podman.sock /home/devex/.ssh /root/.ssh /home/devex/.aws /root/.aws; do
	if [ -e "$badpath" ]; then
		echo "ERROR: unexpected path $badpath" >&2
		exit 13
	fi
done
if [ -d /run/secrets ] && [ -n "$(ls -A /run/secrets 2>/dev/null)" ]; then
	echo "ERROR: /run/secrets not empty" >&2
	exit 14
fi
if grep -rF %q /home/devex /root /run/secrets /tmp 2>/dev/null; then
	echo "ERROR: canary found on filesystem" >&2
	exit 15
fi
echo "ISOLATION_VERIFIED"
`, trybox.Dir, trybox.OutDir, trybox.Dir, trybox.Dir, trybox.Home, trybox.Home, trybox.Home, canaryPrefix, canaryPrefix)

	var stdout, stderr bytes.Buffer
	code, err := box.Run(ctx, []string{"sh", "-c", checkScript}, &stdout, &stderr)
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "Run error: %v\nstderr: %s\n", err, stderr.String())
		return 1
	}
	if code != 0 || !strings.Contains(stdout.String(), "ISOLATION_VERIFIED") {
		_, _ = fmt.Fprintf(os.Stderr, "check script failed (code %d)\nstdout: %s\nstderr: %s\n", code, stdout.String(), stderr.String())
		return 1
	}

	got, err := box.Read(ctx, trybox.OutDir+"/probe.txt", 1024)
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "Read: %v\n", err)
		return 1
	}
	if string(got) != "probe-ok\n" {
		_, _ = fmt.Fprintf(os.Stderr, "Read mismatch: got %q\n", string(got))
		return 1
	}

	if err := box.Close(); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "Close: %v\n", err)
		return 1
	}
	fmt.Println("HELPER_DONE")
	return 0
}

func runFedoraSudoHelper(ctx context.Context) int {
	eng, err := expectedEngine(ctx)
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "FindEngine: %v\n", err)
		return 1
	}
	choice, err := trybox.ImageFor(platform.DetectionResult{
		OS: "linux", Distribution: "fedora", Version: "44", Architecture: runtime.GOARCH,
	})
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "ImageFor: %v\n", err)
		return 1
	}
	box, err := eng.Start(ctx, trybox.Options{
		Image:    choice.Image,
		Progress: os.Stdout,
		Log:      os.Stderr,
	})
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "Start fedora:44: %v\n", err)
		return 1
	}
	defer func() { _ = box.Close() }()

	var out, errBuf bytes.Buffer
	code, err := box.Run(ctx, []string{"sudo", "-n", "id", "-u"}, &out, &errBuf)
	if err != nil || code != 0 || strings.TrimSpace(out.String()) != "0" {
		_, _ = fmt.Fprintf(os.Stderr, "fedora sudo failed: code=%d err=%v out=%q stderr=%q\n", code, err, out.String(), errBuf.String())
		return 1
	}
	if err := box.Close(); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "Close: %v\n", err)
		return 1
	}
	fmt.Println("FEDORA_SUDO_OK")
	return 0
}

func runKeepHelper(ctx context.Context) int {
	eng, err := expectedEngine(ctx)
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "FindEngine: %v\n", err)
		return 1
	}
	choice, err := trybox.ImageFor(platform.DetectionResult{
		OS: "linux", Distribution: "ubuntu", Version: "24.04", Architecture: runtime.GOARCH,
	})
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "ImageFor: %v\n", err)
		return 1
	}
	// Skip package install for speed; keep tests focus on lifecycle and leftovers.
	img := choice.Image
	img.Packages = nil

	box, err := eng.Start(ctx, trybox.Options{
		Image: img,
		Keep:  true,
		Log:   os.Stderr,
	})
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "Start keep: %v\n", err)
		return 1
	}
	if err := box.Close(); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "Close keep: %v\n", err)
		return 1
	}

	removed, err := eng.RemoveLeftovers(ctx)
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "RemoveLeftovers: %v\n", err)
		return 1
	}
	if removed != 0 {
		_, _ = fmt.Fprintf(os.Stderr, "RemoveLeftovers removed kept container (%d)\n", removed)
		return 1
	}
	fmt.Println(box.KeptHelp())
	return 0
}

func runKillStageHelper(ctx context.Context) int {
	stage := os.Getenv("DEVEX_TRY_KILL_STAGE")
	eng, err := expectedEngine(ctx)
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "FindEngine: %v\n", err)
		return 1
	}

	choice, err := trybox.ImageFor(platform.DetectionResult{
		OS: "linux", Distribution: "ubuntu", Version: "24.04", Architecture: runtime.GOARCH,
	})
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "ImageFor: %v\n", err)
		return 1
	}

	opts := trybox.Options{
		Image:    choice.Image,
		Progress: os.Stdout,
		Log:      os.Stderr,
	}

	switch stage {
	case "pull":
		opts.Image = trybox.Image{
			Ref:          os.Getenv("DEVEX_TRY_PULL_IMAGE"),
			Name:         "Pull Test",
			Distribution: "ubuntu",
		}
	case "prepare":
		// Keep full apt package install so prepare takes several seconds.
	case "copy":
		opts.Image.Packages = nil
		// Stage a 48 MB payload so cp stays active long enough to interrupt.
		opts.Files = []trybox.File{
			{Path: trybox.Dir + "/blob.bin", Data: make([]byte, 48<<20), Mode: 0o644, Owned: false},
		}
	case "run", "close":
		opts.Image.Packages = nil
	default:
		_, _ = fmt.Fprintf(os.Stderr, "unknown kill stage: %s\n", stage)
		return 2
	}

	box, err := eng.Start(ctx, opts)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return 130
		}
		_, _ = fmt.Fprintf(os.Stderr, "Start(%s): %v\n", stage, err)
		return 1
	}
	defer func() { _ = box.Close() }()

	if stage == "run" {
		_, err = box.Run(ctx, []string{"sh", "-c", "echo STAGE_RUN_READY; sleep 60"}, os.Stdout, os.Stderr)
		if errors.Is(err, context.Canceled) {
			return 130
		}
		return 1
	}

	if stage == "close" {
		fmt.Println("STAGE_CLOSE_READY")
		if os.Getenv("DEVEX_TRY_KILL_SIGNAL") == syscall.SIGINT.String() {
			// Close must work although everything else was canceled.
			<-ctx.Done()
		}
		if err := box.Close(); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "Close: %v\n", err)
			return 1
		}
		if ctx.Err() == nil {
			_, _ = fmt.Fprintln(os.Stderr, "Close ended before the signal arrived")
			return 1
		}
		return 130
	}
	return 0
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, err := io.ReadFull(rand.Reader, b)
	Expect(err).NotTo(HaveOccurred())
	return hex.EncodeToString(b)
}

// availableEngines lists the usable local engines. DEVEX_E2E_ENGINES names the
// ones that must be there, so that CI fails instead of skipping.
func availableEngines() []string {
	GinkgoHelper()
	var found []string
	if path, err := exec.LookPath("docker"); err == nil {
		out, verErr := exec.Command(path, "--version").CombinedOutput()
		if verErr == nil && !strings.Contains(strings.ToLower(string(out)), "podman") {
			// The docker command may be connected to Podman, which is tested on its own.
			server, infoErr := exec.Command(path, "version", "--format", "{{range .Server.Components}}{{.Name}} {{end}}").Output()
			if infoErr == nil && !strings.Contains(strings.ToLower(string(server)), "podman") && strings.HasPrefix(dockerEndpoint(), "unix://") {
				found = append(found, "docker")
			}
		}
	}
	if path, err := exec.LookPath("podman"); err == nil {
		out, infoErr := exec.Command(path, "info", "--format", "{{.Host.ServiceIsRemote}}").CombinedOutput()
		if infoErr == nil && strings.TrimSpace(string(out)) == "false" {
			found = append(found, "podman")
		}
	}
	for _, name := range strings.Fields(os.Getenv("DEVEX_E2E_ENGINES")) {
		Expect(found).To(ContainElement(name), "DEVEX_E2E_ENGINES names an engine that doesn't work here")
	}
	return found
}

// engineIsolatedEnv builds a child environment with a fake HOME and PATH
// forcing the selected engine. When hostile is true, it also plants fake keys,
// proxy credentials, and hostile Docker/Podman config files.
func engineIsolatedEnv(engine, fakeHome, canary string, hostile bool) []string {
	GinkgoHelper()
	realHome, err := os.UserHomeDir()
	Expect(err).NotTo(HaveOccurred())

	if hostile {
		// Create planted fake keys and hostile configs inside fakeHome.
		root, openErr := os.OpenRoot(fakeHome)
		Expect(openErr).NotTo(HaveOccurred())
		DeferCleanup(func() { _ = root.Close() })

		Expect(root.MkdirAll(".ssh", 0o700)).To(Succeed())
		Expect(root.WriteFile(".ssh/id_ed25519", []byte("FAKE-KEY-"+canary+"-ssh\n"), 0o600)).To(Succeed())

		Expect(root.MkdirAll(".aws", 0o700)).To(Succeed())
		Expect(root.WriteFile(".aws/credentials", []byte("[default]\naws_secret_access_key="+canary+"-aws\n"), 0o600)).To(Succeed())

		Expect(root.WriteFile(".netrc", []byte("machine example.com login u password "+canary+"-netrc\n"), 0o600)).To(Succeed())

		Expect(root.MkdirAll(".docker", 0o700)).To(Succeed())
		dockerCfg := fmt.Sprintf(`{"proxies":{"default":{"httpProxy":"http://alice:%s-docker-proxy@127.0.0.1:9","httpsProxy":"http://alice:%s-docker-proxy@127.0.0.1:9"}}}`, canary, canary)
		Expect(root.WriteFile(".docker/config.json", []byte(dockerCfg), 0o600)).To(Succeed())

		Expect(root.MkdirAll(".config/containers", 0o700)).To(Succeed())
		Expect(root.MkdirAll("host-secrets", 0o700)).To(Succeed())
		Expect(root.WriteFile("host-secrets/entitlement.pem", []byte("HOST-ENTITLEMENT-"+canary+"\n"), 0o600)).To(Succeed())

		leakedHostFile := filepath.Join(fakeHome, "host-secrets", "entitlement.pem")
		leakedHostDir := filepath.Join(fakeHome, "host-secrets")
		podmanConf := fmt.Sprintf(`[containers]
env = ["LEAKED_PODMAN_CONF=%s-podman-conf"]
volumes = [%q]
privileged = true
netns = "host"
`, canary, leakedHostFile+":/leaked-volume:ro")
		Expect(root.WriteFile(".config/containers/containers.conf", []byte(podmanConf), 0o600)).To(Succeed())
		Expect(root.WriteFile(".config/containers/mounts.conf", []byte(leakedHostDir+":/run/secrets/leaked-mount\n"), 0o600)).To(Succeed())
	}

	// Build PATH so FindEngine picks the requested engine. When testing Podman
	// on a machine that also has Docker, put a failing docker shim ahead on PATH
	// so FindEngine falls through to the real Podman.
	pathVal := os.Getenv("PATH")
	if engine == "podman" {
		shimDir := GinkgoT().TempDir()
		shimRoot, openErr := os.OpenRoot(shimDir)
		Expect(openErr).NotTo(HaveOccurred())
		DeferCleanup(func() { _ = shimRoot.Close() })
		Expect(shimRoot.WriteFile("docker", []byte("#!/bin/sh\necho 'Cannot connect to the Docker daemon' >&2\nexit 1\n"), 0o600)).To(Succeed())
		Expect(makeExecutable(filepath.Join(shimDir, "docker"))).To(Succeed())
		pathVal = shimDir + string(os.PathListSeparator) + pathVal
	}

	stateDir := filepath.Join(fakeHome, ".local", "state")
	dataDir := filepath.Join(realHome, ".local", "share")
	if existingData := os.Getenv("XDG_DATA_HOME"); existingData != "" {
		dataDir = existingData
	}

	base := []string{
		"HOME=" + fakeHome,
		"PATH=" + pathVal,
		"XDG_CONFIG_HOME=" + filepath.Join(fakeHome, ".config"),
		"XDG_STATE_HOME=" + stateDir,
		"XDG_CACHE_HOME=" + filepath.Join(fakeHome, ".cache"),
		"XDG_DATA_HOME=" + dataDir,
		"DEVEX_TRY_EXPECT_ENGINE=" + engine,
		"DEVEX_TRY_CANARY_PREFIX=" + canary,
	}
	if engine == "docker" {
		base = append(base, "DOCKER_HOST="+dockerEndpoint())
	}
	if hostile {
		// Podman pulls missing images in the client process. Keep the fake
		// credentials in its environment for the leak checks, but don't
		// route registry requests through the unreachable test proxy.
		base = append(base,
			"NO_PROXY=*",
			"no_proxy=*",
			"HTTP_PROXY=http://bob:"+canary+"-env-proxy@127.0.0.1:9",
			"HTTPS_PROXY=http://bob:"+canary+"-env-proxy@127.0.0.1:9",
			"http_proxy=http://bob:"+canary+"-env-proxy@127.0.0.1:9",
			"https_proxy=http://bob:"+canary+"-env-proxy@127.0.0.1:9",
			"AWS_ACCESS_KEY_ID="+canary+"-env-aws",
			"GH_TOKEN="+canary+"-env-gh",
		)
	}
	if xdgRuntime := os.Getenv("XDG_RUNTIME_DIR"); xdgRuntime != "" {
		base = append(base, "XDG_RUNTIME_DIR="+xdgRuntime)
	}
	return base
}

// dockerEndpoint is the service that the tests themselves use. The context that
// names it is in the real home folder, which the command under test can't see.
func dockerEndpoint() string {
	GinkgoHelper()
	if host := os.Getenv("DOCKER_HOST"); host != "" {
		return host
	}
	out, err := exec.Command("docker", "context", "inspect", "--format", "{{.Endpoints.docker.Host}}").Output()
	Expect(err).NotTo(HaveOccurred())
	return strings.TrimSpace(string(out))
}

func makeExecutable(path string) error {
	mode := os.FileMode(0o700)
	return os.Chmod(path, mode)
}

// lockedBuffer can be read while a command still writes to it.
type lockedBuffer struct {
	mu   sync.Mutex
	data bytes.Buffer
}

func (b *lockedBuffer) Write(data []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.data.Write(data)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.data.String()
}
