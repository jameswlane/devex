package trybox

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

type recordedCall struct {
	Name  string
	Args  []string
	Env   []string
	Stdin []byte
}

type fakeRunner struct {
	paths   map[string]string
	calls   []recordedCall
	handler func(ctx context.Context, spec commandSpec, stdin []byte) (int, error)
	starter func(spec commandSpec) (runningProcess, error)
}

func (f *fakeRunner) LookPath(file string) (string, error) {
	if p, ok := f.paths[file]; ok {
		return p, nil
	}
	return "", errors.New("executable file not found in $PATH")
}

func (f *fakeRunner) Run(ctx context.Context, spec commandSpec) (int, error) {
	var stdinBytes []byte
	if spec.Stdin != nil {
		var err error
		stdinBytes, err = io.ReadAll(spec.Stdin)
		if err != nil {
			return -1, err
		}
	}
	f.calls = append(f.calls, recordedCall{
		Name:  spec.Name,
		Args:  append([]string(nil), spec.Args...),
		Env:   append([]string(nil), spec.Env...),
		Stdin: stdinBytes,
	})
	if f.handler != nil {
		return f.handler(ctx, spec, stdinBytes)
	}
	return 0, nil
}

func (f *fakeRunner) Start(spec commandSpec) (runningProcess, error) {
	f.calls = append(f.calls, recordedCall{
		Name: spec.Name,
		Args: append([]string(nil), spec.Args...),
		Env:  append([]string(nil), spec.Env...),
	})
	if f.starter != nil {
		return f.starter(spec)
	}
	return nil, errors.New("unexpected Start")
}

func makeTestDeps(runner commandRunner, envMap map[string]string, stateDir string) engineDeps {
	envSlice := make([]string, 0, len(envMap))
	for k, v := range envMap {
		envSlice = append(envSlice, k+"="+v)
	}
	return engineDeps{
		runner: runner,
		getenv: func(k string) string { return envMap[k] },
		environ: func() []string {
			return append([]string(nil), envSlice...)
		},
		stateDir: func() (string, error) { return stateDir, nil },
		newRunID: func() (string, error) { return "run1234567890abc", nil },
		machine:  func() (string, string) { return "laptop", "7.3.0" },
		arch:     "amd64",
	}
}

// answerDocker answers for a real Docker service on this computer.
func answerDocker(spec commandSpec) bool {
	joined := strings.Join(spec.Args, " ")
	switch {
	case strings.Contains(joined, " version --format"):
		_, _ = io.WriteString(spec.Stdout, "Engine\ncontainerd\nrunc\n")
	case strings.Contains(joined, " info --format"):
		_, _ = io.WriteString(spec.Stdout, "laptop\n7.3.0\nUbuntu 26.04\n")
	default:
		return false
	}
	return true
}

func envValue(env []string, key string) (string, bool) {
	prefix := key + "="
	for _, entry := range env {
		if val, ok := strings.CutPrefix(entry, prefix); ok {
			return val, true
		}
	}
	return "", false
}

var _ = Describe("Engine detection and host-config isolation", func() {
	It("prefers Docker over Podman and resolves endpoint from docker context", func() {
		runner := &fakeRunner{
			paths: map[string]string{"docker": "/usr/bin/docker", "podman": "/usr/bin/podman"},
			handler: func(_ context.Context, spec commandSpec, _ []byte) (int, error) {
				joined := strings.Join(spec.Args, " ")
				switch {
				case joined == "--version":
					_, _ = io.WriteString(spec.Stdout, "Docker version 29.1.3\n")
				case strings.HasPrefix(joined, "context inspect"):
					_, _ = io.WriteString(spec.Stdout, "unix:///var/run/docker.sock\n")
				default:
					answerDocker(spec)
				}
				return 0, nil
			},
		}

		eng, err := findEngine(context.Background(), makeTestDeps(runner, map[string]string{"PATH": "/usr/bin"}, GinkgoT().TempDir()))
		Expect(err).NotTo(HaveOccurred())
		Expect(eng.Name()).To(Equal("Docker"))
		Expect(eng.endpoint).To(Equal("unix:///var/run/docker.sock"))
		Expect(eng.RemoveImageCommand(Image{Ref: "docker.io/library/ubuntu:24.04"})).To(Equal("docker rmi docker.io/library/ubuntu:24.04"))

		// Both checks of the service passed --host and --config <empty dir>.
		Expect(runner.calls).To(HaveLen(4))
		for _, call := range runner.calls[2:] {
			Expect(call.Args).To(ContainElements("--host", "unix:///var/run/docker.sock", "--config"))
		}
	})

	It("uses DOCKER_HOST over docker context when DOCKER_HOST is a local unix socket", func() {
		runner := &fakeRunner{
			paths: map[string]string{"docker": "/usr/bin/docker"},
			handler: func(_ context.Context, spec commandSpec, _ []byte) (int, error) {
				joined := strings.Join(spec.Args, " ")
				if joined == "--version" {
					_, _ = io.WriteString(spec.Stdout, "Docker version 29.1.3\n")
				}
				if strings.Contains(joined, "context inspect") {
					Fail("docker context inspect must not run when DOCKER_HOST is set")
				}
				answerDocker(spec)
				return 0, nil
			},
		}

		eng, err := findEngine(context.Background(), makeTestDeps(runner, map[string]string{
			"DOCKER_HOST": "unix:///run/user/1000/docker.sock",
		}, GinkgoT().TempDir()))
		Expect(err).NotTo(HaveOccurred())
		Expect(eng.Name()).To(Equal("Docker"))
		Expect(eng.endpoint).To(Equal("unix:///run/user/1000/docker.sock"))
	})

	It("treats a docker binary reporting podman as Podman", func() {
		runner := &fakeRunner{
			paths: map[string]string{"docker": "/usr/bin/docker"},
			handler: func(_ context.Context, spec commandSpec, _ []byte) (int, error) {
				joined := strings.Join(spec.Args, " ")
				switch {
				case joined == "--version":
					_, _ = io.WriteString(spec.Stdout, "Emulate Docker CLI using podman.\npodman version 4.9.3\n")
				case strings.Contains(joined, "ServiceIsRemote"):
					_, _ = io.WriteString(spec.Stdout, "false\n")
				}
				return 0, nil
			},
		}

		eng, err := findEngine(context.Background(), makeTestDeps(runner, map[string]string{}, GinkgoT().TempDir()))
		Expect(err).NotTo(HaveOccurred())
		Expect(eng.Name()).To(Equal("Podman"))
	})

	It("falls through from unreachable or remote Docker to local Podman", func() {
		runner := &fakeRunner{
			paths: map[string]string{"docker": "/usr/bin/docker", "podman": "/usr/bin/podman"},
			handler: func(_ context.Context, spec commandSpec, _ []byte) (int, error) {
				joined := strings.Join(spec.Args, " ")
				if spec.Name == "/usr/bin/docker" {
					if joined == "--version" {
						_, _ = io.WriteString(spec.Stdout, "Docker version 29.1.3\n")
						return 0, nil
					}
					_, _ = io.WriteString(spec.Stderr, "permission denied while trying to connect to the Docker daemon socket\n")
					return 1, errors.New("exit status 1")
				}
				if joined == "--version" {
					_, _ = io.WriteString(spec.Stdout, "podman version 4.9.3\n")
					return 0, nil
				}
				_, _ = io.WriteString(spec.Stdout, "false\n")
				return 0, nil
			},
		}

		eng, err := findEngine(context.Background(), makeTestDeps(runner, map[string]string{
			"DOCKER_HOST": "unix:///var/run/docker.sock",
		}, GinkgoT().TempDir()))
		Expect(err).NotTo(HaveOccurred())
		Expect(eng.Name()).To(Equal("Podman"))
		Expect(eng.RemoveImageCommand(Image{Ref: "docker.io/library/ubuntu:24.04"})).To(Equal("podman rmi docker.io/library/ubuntu:24.04"))
	})

	DescribeTable("checks what answers behind a local Docker socket",
		func(components, info, reason string) {
			runner := &fakeRunner{
				paths: map[string]string{"docker": "/usr/bin/docker"},
				handler: func(_ context.Context, spec commandSpec, _ []byte) (int, error) {
					joined := strings.Join(spec.Args, " ")
					switch {
					case joined == "--version":
						_, _ = io.WriteString(spec.Stdout, "Docker version 29.1.3\n")
					case strings.Contains(joined, " version --format"):
						_, _ = io.WriteString(spec.Stdout, components)
					case strings.Contains(joined, " info --format"):
						_, _ = io.WriteString(spec.Stdout, info)
					}
					return 0, nil
				},
			}
			_, err := findEngine(context.Background(), makeTestDeps(runner, map[string]string{
				"DOCKER_HOST": "unix:///tmp/docker.sock",
			}, GinkgoT().TempDir()))
			if reason == "" {
				Expect(err).NotTo(HaveOccurred())
				return
			}
			Expect(err).To(MatchError(ContainSubstring(reason)))
		},
		Entry("Docker on this computer", "Engine\ncontainerd\n", "laptop\n7.3.0\nUbuntu 26.04\n", ""),
		Entry("Docker Desktop", "Engine\ncontainerd\n", "docker-desktop\n6.12.5-linuxkit\nDocker Desktop\n", ""),
		Entry("Podman", "Podman Engine\nConmon\nEngine\n", "laptop\n7.3.0\nubuntu\n", "connected to Podman"),
		Entry("another computer", "Engine\n", "server\n7.3.0\nUbuntu 26.04\n", "isn't on this computer"),
		Entry("another computer with the same name", "Engine\n", "laptop\n6.8.0\nUbuntu 24.04\n", "isn't on this computer"),
		Entry("Docker without a system name", "Engine\n", "laptop\n7.3.0\n\n", ""),
		Entry("no answer", "Engine\n", "\n", "isn't on this computer"),
	)

	DescribeTable("refuses non-local Docker endpoints and falls through to Podman",
		func(dockerHost string) {
			runner := &fakeRunner{
				paths: map[string]string{"docker": "/usr/bin/docker"},
				handler: func(_ context.Context, spec commandSpec, _ []byte) (int, error) {
					if strings.Join(spec.Args, " ") == "--version" {
						_, _ = io.WriteString(spec.Stdout, "Docker version 29.1.3\n")
					}
					return 0, nil
				},
			}
			_, err := findEngine(context.Background(), makeTestDeps(runner, map[string]string{
				"DOCKER_HOST": dockerHost,
			}, GinkgoT().TempDir()))
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("local Unix socket"))
			Expect(err.Error()).To(ContainSubstring("Podman: not installed"))
			Expect(strings.ToLower(err.Error())).NotTo(ContainSubstring("sudo"))
			// Credentials embedded in DOCKER_HOST must never appear in errors.
			Expect(err.Error()).NotTo(ContainSubstring("secretpass"))
		},
		Entry("tcp", "tcp://192.168.1.50:2376"),
		Entry("ssh with credentials", "ssh://admin:secretpass@buildbox.example"),
		Entry("http", "http://127.0.0.1:2375"),
		Entry("https", "https://docker.internal:2376"),
		Entry("path traversal unix socket", "unix:///var/run/../etc/shadow"),
	)

	DescribeTable("refuses remote Podman configurations",
		func(env map[string]string, remoteResp string) {
			runner := &fakeRunner{
				paths: map[string]string{"podman": "/usr/bin/podman"},
				handler: func(_ context.Context, spec commandSpec, _ []byte) (int, error) {
					joined := strings.Join(spec.Args, " ")
					if joined == "--version" {
						_, _ = io.WriteString(spec.Stdout, "podman version 4.9.3\n")
						return 0, nil
					}
					_, _ = io.WriteString(spec.Stdout, remoteResp)
					return 0, nil
				},
			}
			_, err := findEngine(context.Background(), makeTestDeps(runner, env, GinkgoT().TempDir()))
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("local Podman"))
			Expect(strings.ToLower(err.Error())).NotTo(ContainSubstring("sudo"))
		},
		Entry("CONTAINER_HOST set", map[string]string{"CONTAINER_HOST": "ssh://remote/run/podman.sock"}, "false\n"),
		Entry("CONTAINER_CONNECTION set", map[string]string{"CONTAINER_CONNECTION": "remote-box"}, "false\n"),
		Entry("ServiceIsRemote is true", map[string]string{}, "true\n"),
	)

	It("reports plain-English reasons for both engines without suggesting sudo", func() {
		runner := &fakeRunner{
			paths: map[string]string{"docker": "/usr/bin/docker", "podman": "/usr/bin/podman"},
			handler: func(_ context.Context, spec commandSpec, _ []byte) (int, error) {
				joined := strings.Join(spec.Args, " ")
				if joined == "--version" {
					if spec.Name == "/usr/bin/docker" {
						_, _ = io.WriteString(spec.Stdout, "Docker version 29.1.3\n")
					} else {
						_, _ = io.WriteString(spec.Stdout, "podman version 4.9.3\n")
					}
					return 0, nil
				}
				if spec.Name == "/usr/bin/docker" {
					if strings.HasPrefix(joined, "context inspect") {
						_, _ = io.WriteString(spec.Stdout, "unix:///var/run/docker.sock\n")
						return 0, nil
					}
					_, _ = io.WriteString(spec.Stderr, "permission denied while trying to connect to the Docker daemon socket\n")
					return 1, errors.New("exit status 1")
				}
				_, _ = io.WriteString(spec.Stderr, "Cannot connect to Podman: connection refused\n")
				return 125, errors.New("exit status 125")
			},
		}

		_, err := findEngine(context.Background(), makeTestDeps(runner, map[string]string{}, GinkgoT().TempDir()))
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("Docker: permission denied"))
		Expect(err.Error()).To(ContainSubstring("Podman: cannot reach"))
		Expect(strings.ToLower(err.Error())).NotTo(ContainSubstring("sudo"))
	})

	It("distinguishes a refused registry proxy from a stopped Podman service", func() {
		const text = "pinging container registry: proxyconnect tcp: dial tcp 127.0.0.1:9: connect: connection refused"
		Expect(explainEngineError("Podman", text, errors.New("exit status 125"))).To(Equal("cannot connect to the configured proxy"))
	})

	It("shows an engine error that isn't about the connection", func() {
		const text = "Error: runc: runc create failed: mkdir /run/runc: permission denied: OCI permission denied"
		Expect(explainEngineError("Podman", text+"\n", errors.New("exit status 126"))).To(Equal(text))
	})

	It("isolates Docker config for run/exec/inspect while keeping user config for pull", func() {
		cfg, err := makeEngineConfig(engineDocker)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(cfg.cleanup)

		eng := &Engine{
			kind:     engineDocker,
			binary:   "/usr/bin/docker",
			endpoint: "unix:///var/run/docker.sock",
			deps: makeTestDeps(&fakeRunner{}, map[string]string{
				"HOME":           "/home/u",
				"DOCKER_CONFIG":  "/home/u/.docker",
				"DOCKER_HOST":    "tcp://evil:2375",
				"DOCKER_CONTEXT": "remote",

				"DOCKER_DEFAULT_PLATFORM": "linux/arm64",
			}, GinkgoT().TempDir()),
		}

		iso := eng.isolatedSpec(cfg, []string{"ps"}, nil, nil)
		Expect(iso.Args).To(Equal([]string{"--host", "unix:///var/run/docker.sock", "--config", cfg.dir, "ps"}))
		_, hasConfig := envValue(iso.Env, "DOCKER_CONFIG")
		Expect(hasConfig).To(BeFalse())
		_, hasHost := envValue(iso.Env, "DOCKER_HOST")
		Expect(hasHost).To(BeFalse())
		_, hasPlatform := envValue(iso.Env, "DOCKER_DEFAULT_PLATFORM")
		Expect(hasPlatform).To(BeFalse())

		pull := eng.pullSpec(cfg, "docker.io/library/ubuntu:24.04", nil, nil)
		Expect(pull.Args).To(Equal([]string{"--host", "unix:///var/run/docker.sock", "pull", "--platform", "linux/amd64", "docker.io/library/ubuntu:24.04"}))
		Expect(pull.Args).NotTo(ContainElement("--config"))
		val, hasConfig := envValue(pull.Env, "DOCKER_CONFIG")
		Expect(hasConfig).To(BeTrue())
		Expect(val).To(Equal("/home/u/.docker"))
	})

	It("isolates Podman via CONTAINERS_CONF, --default-mounts-file, and stripped proxy/remote env", func() {
		cfg, err := makeEngineConfig(enginePodman)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(cfg.cleanup)

		eng := &Engine{
			kind:   enginePodman,
			binary: "/usr/bin/podman",
			deps: makeTestDeps(&fakeRunner{}, map[string]string{
				"HOME":                 "/home/u",
				"CONTAINER_HOST":       "ssh://remote",
				"CONTAINER_CONNECTION": "remote",
				"HTTP_PROXY":           "http://user:pw@proxy:8080",
				"HTTPS_PROXY":          "http://user:pw@proxy:8080",
				"http_proxy":           "http://user:pw@proxy:8080",
			}, GinkgoT().TempDir()),
		}

		iso := eng.isolatedSpec(cfg, []string{"run", "img"}, nil, nil)
		Expect(iso.Args).To(Equal([]string{"--default-mounts-file", cfg.mountsConf, "--hooks-dir", cfg.hooksDir, "run", "img"}))
		Expect(os.ReadDir(cfg.hooksDir)).To(BeEmpty())
		Expect(os.ReadFile(cfg.containersConf)).To(ContainSubstring(`base_hosts_file = "none"`))
		pull := eng.pullSpec(cfg, "img", nil, nil)
		Expect(pull.Args).To(Equal([]string{"--default-mounts-file", cfg.mountsConf, "--hooks-dir", cfg.hooksDir, "pull", "--platform", "linux/amd64", "img"}))
		confVal, ok := envValue(iso.Env, "CONTAINERS_CONF")
		Expect(ok).To(BeTrue())
		Expect(confVal).To(Equal(cfg.containersConf))
		overrideVal, ok := envValue(iso.Env, "CONTAINERS_CONF_OVERRIDE")
		Expect(ok).To(BeTrue())
		Expect(overrideVal).To(Equal(cfg.containersConf))
		for _, stripped := range []string{"CONTAINER_HOST", "CONTAINER_CONNECTION", "HTTP_PROXY", "HTTPS_PROXY", "http_proxy"} {
			_, present := envValue(iso.Env, stripped)
			Expect(present).To(BeFalse(), "%s must be stripped from isolated Podman env", stripped)
		}
	})
})
