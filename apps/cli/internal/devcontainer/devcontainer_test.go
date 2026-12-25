package devcontainer_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/devcontainer"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

func apt(name string, packages ...string) types.CrossPlatformApp {
	pkgs := []string{name}
	if len(packages) > 0 {
		pkgs = packages
	}
	return types.CrossPlatformApp{Name: name, Install: []types.InstallOption{{
		Provider: "apt", Platforms: []string{"linux"},
		Config: map[string]any{"packages": pkgs},
	}}}
}

var _ = Describe("Devcontainer generation", func() {
	It("maps runtimes to Features and plain apt packages to one layer", func() {
		result, err := devcontainer.Generate([]types.CrossPlatformApp{{Name: "Go"}, {Name: "node.js"}, apt("curl"), apt("ripgrep"), apt("tools", "jq")}, devcontainer.Options{})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Features).To(Equal([]string{"ghcr.io/devcontainers/features/go:1", "ghcr.io/devcontainers/features/node:1"}))
		Expect(result.AptPackages).To(Equal([]string{"curl", "jq", "ripgrep"}))
		Expect(result.Skipped).To(BeEmpty())
		Expect(result.Dockerfile).To(ContainSubstring("FROM " + devcontainer.DefaultImage))
		Expect(result.Dockerfile).To(ContainSubstring("apt-get install -y --no-install-recommends"))
		Expect(result.Spec.RemoteUser).To(Equal("vscode"))
	})

	DescribeTable("leaves host-only applications out with the reason",
		func(app types.CrossPlatformApp, reason string) {
			result, err := devcontainer.Generate([]types.CrossPlatformApp{app}, devcontainer.Options{})
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Skipped).To(ConsistOf(devcontainer.Skipped{App: app.Name, Reason: reason}))
			Expect(result.AptPackages).To(BeEmpty())
		},
		Entry("GUI application", apt("Ghostty"), "desktop application"),
		Entry("desktop-specific", types.CrossPlatformApp{Name: "ext", DesktopEnvironments: []string{"gnome"}, Install: []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"ext"}}}}}, "desktop application"),
		Entry("flatpak", types.CrossPlatformApp{Name: "f", Install: []types.InstallOption{{Provider: "flatpak", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"org.x"}}}}}, "desktop application (flatpak)"),
		Entry("snap", types.CrossPlatformApp{Name: "s", Install: []types.InstallOption{{Provider: "snap", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"s"}}}}}, "snap packages need snapd, which containers do not run"),
		Entry("third-party repository", types.CrossPlatformApp{Name: "r", Install: []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"r"}, "sources": []map[string]any{{"name": "r", "uri": "https://example.invalid/apt"}}}}}}, "needs a third-party apt repository; add the repository to the Dockerfile yourself"),
		Entry("hooks", types.CrossPlatformApp{Name: "h", Install: []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Hooks: types.Hooks{PostInstall: []types.InstallCommand{{Shell: "echo"}}}, Config: map[string]any{"packages": []string{"h"}}}}}, "has setup hooks that DevEx runs on the host"),
		Entry("other installer", types.CrossPlatformApp{Name: "m", Install: []types.InstallOption{{Provider: "curlpipe", Platforms: []string{"linux"}, Config: map[string]any{"url": "https://x"}}}}, "installed with curlpipe; add it to the Dockerfile or a Feature yourself"),
		Entry("no Linux definition", types.CrossPlatformApp{Name: "mac"}, "no Linux install definition"),
		Entry("macOS-only definition", types.CrossPlatformApp{Name: "macapp", Install: []types.InstallOption{{Provider: "brew", Platforms: []string{"macos"}, Config: map[string]any{"packages": []string{"macapp"}}}}}, "no Linux install definition"),
		Entry("shell syntax in the command", apt("weird", "pkg && rm -rf /"), "its apt install command is not a plain package list"),
	)

	Describe("base image platform detection", func() {
		BeforeEach(func() {
			DeferCleanup(types.PinCatalogArchForTesting("amd64"))
		})

		DescribeTable("parses distribution, release, and architecture from image references",
			func(image string, want platform.DetectionResult) {
				Expect(devcontainer.ImagePlatform(image)).To(Equal(want))
			},
			Entry("default image", devcontainer.DefaultImage, platform.DetectionResult{OS: "linux", Distribution: "ubuntu", DistributionLike: []string{"debian"}, Version: "24.04", Architecture: "amd64"}),
			Entry("debian slim", "debian:12-slim", platform.DetectionResult{OS: "linux", Distribution: "debian", Version: "12", Architecture: "amd64"}),
			Entry("debian point release", "debian:13.8", platform.DetectionResult{OS: "linux", Distribution: "debian", Version: "13", Architecture: "amd64"}),
			Entry("ubuntu release", "ubuntu:24.04", platform.DetectionResult{OS: "linux", Distribution: "ubuntu", DistributionLike: []string{"debian"}, Version: "24.04", Architecture: "amd64"}),
			Entry("debian arm64v8 namespace", "arm64v8/debian:12", platform.DetectionResult{OS: "linux", Distribution: "debian", Version: "12", Architecture: "arm64"}),
			Entry("full registry ubuntu", "public.ecr.aws/docker/library/ubuntu:24.04", platform.DetectionResult{OS: "linux", Distribution: "ubuntu", DistributionLike: []string{"debian"}, Version: "24.04", Architecture: "amd64"}),
			Entry("registry port with tag", "localhost:5000/debian:12", platform.DetectionResult{OS: "linux", Distribution: "debian", Version: "12", Architecture: "amd64"}),
			Entry("registry port without tag", "localhost:5000/debian", platform.DetectionResult{OS: "linux", Distribution: "debian", Architecture: "amd64"}),
			Entry("tag with digest", "debian:12@sha256:0123456789abcdef0123456789abcdef", platform.DetectionResult{OS: "linux", Distribution: "debian", Version: "12", Architecture: "amd64"}),
			Entry("digest without tag", "debian@sha256:0123456789abcdef0123456789abcdef", platform.DetectionResult{OS: "linux", Distribution: "debian", Architecture: "amd64"}),
			Entry("mixed case", "Debian:Trixie", platform.DetectionResult{OS: "linux", Distribution: "debian", Version: "13", Architecture: "amd64"}),
			Entry("codename in node tag", "node:24-trixie", platform.DetectionResult{OS: "linux", Distribution: "debian", Version: "13", Architecture: "amd64"}),
			Entry("codename in python tag", "python:3.13-slim-bookworm", platform.DetectionResult{OS: "linux", Distribution: "debian", Version: "12", Architecture: "amd64"}),
			Entry("codename in base tag", "base:noble", platform.DetectionResult{OS: "linux", Distribution: "ubuntu", DistributionLike: []string{"debian"}, Version: "24.04", Architecture: "amd64"}),
			Entry("codename in buildpack-deps tag", "buildpack-deps:jammy-curl", platform.DetectionResult{OS: "linux", Distribution: "ubuntu", DistributionLike: []string{"debian"}, Version: "22.04", Architecture: "amd64"}),
			Entry("base debian-12", "base:debian-12", platform.DetectionResult{OS: "linux", Distribution: "debian", Version: "12", Architecture: "amd64"}),
			Entry("base debian12", "base:debian12", platform.DetectionResult{OS: "linux", Distribution: "debian", Version: "12", Architecture: "amd64"}),
			Entry("base ubuntu-24.04", "base:ubuntu-24.04", platform.DetectionResult{OS: "linux", Distribution: "ubuntu", DistributionLike: []string{"debian"}, Version: "24.04", Architecture: "amd64"}),
			Entry("base ubuntu22.04", "base:ubuntu22.04", platform.DetectionResult{OS: "linux", Distribution: "ubuntu", DistributionLike: []string{"debian"}, Version: "22.04", Architecture: "amd64"}),
			Entry("base prefixed ubuntu-24.04", "base:1.2.3-ubuntu-24.04", platform.DetectionResult{OS: "linux", Distribution: "ubuntu", DistributionLike: []string{"debian"}, Version: "24.04", Architecture: "amd64"}),
			Entry("base versionless ubuntu", "base:ubuntu", platform.DetectionResult{OS: "linux", Distribution: "ubuntu", DistributionLike: []string{"debian"}, Architecture: "amd64"}),
			Entry("debian latest", "debian:latest", platform.DetectionResult{OS: "linux", Distribution: "debian", Architecture: "amd64"}),
			Entry("debian no tag", "debian", platform.DetectionResult{OS: "linux", Distribution: "debian", Architecture: "amd64"}),
			Entry("debian stable", "debian:stable", platform.DetectionResult{OS: "linux", Distribution: "debian", Architecture: "amd64"}),
			Entry("debian testing", "debian:testing", platform.DetectionResult{OS: "linux", Distribution: "debian", Architecture: "amd64"}),
			Entry("debian sid", "debian:sid", platform.DetectionResult{OS: "linux", Distribution: "debian", Architecture: "amd64"}),
			Entry("debian date tag", "debian:20261218", platform.DetectionResult{OS: "linux", Distribution: "debian", Architecture: "amd64"}),
			Entry("debian unknown release number", "debian:99", platform.DetectionResult{OS: "linux", Distribution: "debian", Architecture: "amd64"}),
			Entry("ubuntu rolling", "ubuntu:rolling", platform.DetectionResult{OS: "linux", Distribution: "ubuntu", DistributionLike: []string{"debian"}, Architecture: "amd64"}),
			Entry("plain number on other repo node:24", "node:24", platform.DetectionResult{OS: "linux"}),
			Entry("plain number on other repo go:1.24", "go:1.24", platform.DetectionResult{OS: "linux"}),
			Entry("unknown image ghcr.io/acme/dev:1", "ghcr.io/acme/dev:1", platform.DetectionResult{OS: "linux"}),
			Entry("unknown image base:latest", "mcr.microsoft.com/devcontainers/base:latest", platform.DetectionResult{OS: "linux"}),
			Entry("arch tag token on an unknown image", "ghcr.io/acme/dev:1-arm64", platform.DetectionResult{OS: "linux", Architecture: "arm64"}),
			Entry("amd64 namespace", "amd64/debian:12", platform.DetectionResult{OS: "linux", Distribution: "debian", Version: "12", Architecture: "amd64"}),
			Entry("arm32v7 namespace", "arm32v7/debian:12", platform.DetectionResult{OS: "linux", Distribution: "debian", Version: "12", Architecture: "arm"}),
			Entry("i386 namespace", "i386/debian:12", platform.DetectionResult{OS: "linux", Distribution: "debian", Version: "12", Architecture: "386"}),
			Entry("arch tag token arm64", "ghcr.io/acme/dev:debian-12-arm64", platform.DetectionResult{OS: "linux", Distribution: "debian", Version: "12", Architecture: "arm64"}),
			Entry("arch tag token arm64v8", "ghcr.io/acme/dev:debian-12-arm64v8", platform.DetectionResult{OS: "linux", Distribution: "debian", Version: "12", Architecture: "arm64"}),
			Entry("arch tag token amd64", "ghcr.io/acme/dev:debian-12-amd64", platform.DetectionResult{OS: "linux", Distribution: "debian", Version: "12", Architecture: "amd64"}),
		)

		Describe("install option selection for --image", func() {
			versionedApp := types.CrossPlatformApp{
				Name: "LazyGit",
				Install: []types.InstallOption{
					{
						Provider:  "curlpipe",
						Platforms: []string{"debian@<13", "ubuntu@<25.10", "linux"},
						Config:    map[string]any{"url": "https://example.invalid/install.sh"},
					},
					{
						Provider:  "apt",
						Platforms: []string{"debian@>=13", "ubuntu@>=25.10"},
						Config:    map[string]any{"packages": []string{"lazygit"}},
					},
				},
			}

			DescribeTable("picks version-constrained apt options when the image satisfies them",
				func(image string, wantIncluded bool) {
					result, err := devcontainer.Generate([]types.CrossPlatformApp{versionedApp}, devcontainer.Options{Image: image})
					Expect(err).NotTo(HaveOccurred())
					if wantIncluded {
						Expect(result.Included).To(ConsistOf("LazyGit"))
						Expect(result.AptPackages).To(ConsistOf("lazygit"))
						Expect(result.Skipped).To(BeEmpty())
					} else {
						Expect(result.Included).To(BeEmpty())
						Expect(result.AptPackages).To(BeEmpty())
						Expect(result.Skipped).To(ConsistOf(devcontainer.Skipped{
							App:    "LazyGit",
							Reason: "installed with curlpipe; add it to the Dockerfile or a Feature yourself",
						}))
					}
				},
				Entry("debian:13 includes apt", "debian:13", true),
				Entry("node:24-trixie includes apt", "node:24-trixie", true),
				Entry("ubuntu:26.04 includes apt", "ubuntu:26.04", true),
				Entry("debian:12 skips curlpipe", "debian:12", false),
				Entry("default image skips curlpipe", "", false),
				Entry("unknown image skips curlpipe", "ghcr.io/acme/dev:1", false),
			)

			It("uses a debian-only option on Debian and reports a base-image mismatch on an unknown image", func() {
				debianOnly := types.CrossPlatformApp{
					Name: "debtool",
					Install: []types.InstallOption{{
						Provider:  "apt",
						Platforms: []string{"debian"},
						Config:    map[string]any{"packages": []string{"debtool"}},
					}},
				}

				onDebian, err := devcontainer.Generate([]types.CrossPlatformApp{debianOnly}, devcontainer.Options{Image: "debian:12"})
				Expect(err).NotTo(HaveOccurred())
				Expect(onDebian.Included).To(ConsistOf("debtool"))
				Expect(onDebian.AptPackages).To(ConsistOf("debtool"))

				onUnknown, err := devcontainer.Generate([]types.CrossPlatformApp{debianOnly}, devcontainer.Options{Image: "ghcr.io/acme/dev:1"})
				Expect(err).NotTo(HaveOccurred())
				Expect(onUnknown.Included).To(BeEmpty())
				Expect(onUnknown.Skipped).To(ConsistOf(devcontainer.Skipped{
					App:    "debtool",
					Reason: "no install option matches base image ghcr.io/acme/dev:1; add it to the Dockerfile yourself",
				}))
			})

			It("includes an apt option targeting both debian and ubuntu on an unknown image", func() {
				both := types.CrossPlatformApp{
					Name: "common",
					Install: []types.InstallOption{{
						Provider:  "apt",
						Platforms: []string{"debian", "ubuntu"},
						Config:    map[string]any{"packages": []string{"common"}},
					}},
				}

				result, err := devcontainer.Generate([]types.CrossPlatformApp{both}, devcontainer.Options{Image: "ghcr.io/acme/dev:1"})
				Expect(err).NotTo(HaveOccurred())
				Expect(result.Included).To(ConsistOf("common"))
				Expect(result.AptPackages).To(ConsistOf("common"))
				Expect(result.Skipped).To(BeEmpty())
			})

			It("finds the option shared by debian and ubuntu behind a debian-only one on an unknown image", func() {
				app := types.CrossPlatformApp{
					Name: "shared",
					Install: []types.InstallOption{
						{Provider: "apt", Platforms: []string{"debian"}, Config: map[string]any{"packages": []string{"debian-name"}}},
						{ID: "apt-shared", Provider: "apt", Platforms: []string{"debian", "ubuntu"}, Config: map[string]any{"packages": []string{"shared-name"}}},
					},
				}

				result, err := devcontainer.Generate([]types.CrossPlatformApp{app}, devcontainer.Options{Image: "ghcr.io/acme/dev:1"})
				Expect(err).NotTo(HaveOccurred())
				Expect(result.AptPackages).To(ConsistOf("shared-name"))
				Expect(app.Install).To(HaveLen(2))
			})

			It("uses image architecture over host architecture for debian/arm64-only options", func() {
				armOnly := types.CrossPlatformApp{
					Name: "armtool",
					Install: []types.InstallOption{{
						Provider:  "apt",
						Platforms: []string{"debian/arm64"},
						Config:    map[string]any{"packages": []string{"armtool"}},
					}},
				}

				onArm, err := devcontainer.Generate([]types.CrossPlatformApp{armOnly}, devcontainer.Options{Image: "arm64v8/debian:12"})
				Expect(err).NotTo(HaveOccurred())
				Expect(onArm.Included).To(ConsistOf("armtool"))
				Expect(onArm.AptPackages).To(ConsistOf("armtool"))

				onAmd, err := devcontainer.Generate([]types.CrossPlatformApp{armOnly}, devcontainer.Options{Image: "debian:12"})
				Expect(err).NotTo(HaveOccurred())
				Expect(onAmd.Included).To(BeEmpty())
				Expect(onAmd.Skipped).To(ConsistOf(devcontainer.Skipped{
					App:    "armtool",
					Reason: "no install option matches base image debian:12; add it to the Dockerfile yourself",
				}))
			})
		})
	})

	It("rejects invalid image references", func() {
		_, err := devcontainer.Generate(nil, devcontainer.Options{Image: "ubuntu; rm -rf /"})
		Expect(err).To(MatchError(ContainSubstring("invalid image")))
		Expect(devcontainer.ValidateImage("mcr.microsoft.com/devcontainers/base:debian-12")).To(Succeed())
	})

	It("validates the devcontainer.json it writes", func() {
		result, err := devcontainer.Generate([]types.CrossPlatformApp{{Name: "Rust"}}, devcontainer.Options{Name: "demo"})
		Expect(err).NotTo(HaveOccurred())
		data, err := result.Marshal()
		Expect(err).NotTo(HaveOccurred())
		Expect(devcontainer.Validate(data)).To(Succeed())
		Expect(devcontainer.Validate([]byte(`{"name":"x","build":{"dockerfile":"Dockerfile"},"features":{"ghcr.io/evil/feature:1":{}},"remoteUser":"vscode"}`))).To(MatchError(ContainSubstring("unknown feature")))
		Expect(devcontainer.Validate([]byte(`{"name":"x","build":{"dockerfile":"Dockerfile"},"mounts":["source=/,target=/host"],"remoteUser":"vscode"}`))).To(HaveOccurred())
		Expect(devcontainer.Validate([]byte(`{"build":{}}`))).To(HaveOccurred())
	})

	Describe("the remote user", func() {
		DescribeTable("is checked and created in the Dockerfile on every base image",
			func(options devcontainer.Options, user string) {
				result, err := devcontainer.Generate([]types.CrossPlatformApp{apt("curl")}, options)
				Expect(err).NotTo(HaveOccurred())
				Expect(result.Spec.RemoteUser).To(Equal(user))
				Expect(result.Dockerfile).To(ContainSubstring("if ! id -u " + user + " "))
				Expect(result.Dockerfile).To(ContainSubstring("--user-group " + user))
				// A base image may default to a non-root USER; apt needs root.
				Expect(strings.Index(result.Dockerfile, "USER root")).To(BeNumerically("<", strings.Index(result.Dockerfile, "apt-get")))
			},
			Entry("default image", devcontainer.Options{}, "vscode"),
			Entry("official image that ships vscode", devcontainer.Options{Image: "mcr.microsoft.com/devcontainers/base:debian-12"}, "vscode"),
			Entry("official javascript-node image, which ships node, not vscode", devcontainer.Options{Image: "mcr.microsoft.com/devcontainers/javascript-node:24-trixie"}, "vscode"),
			Entry("official javascript-node image with its own user", devcontainer.Options{Image: "mcr.microsoft.com/devcontainers/javascript-node:24-trixie", RemoteUser: "node"}, "node"),
			Entry("plain Debian", devcontainer.Options{Image: "debian:12-slim"}, "vscode"),
			Entry("plain Ubuntu", devcontainer.Options{Image: "ubuntu:24.04"}, "vscode"),
			Entry("another user on the default image", devcontainer.Options{RemoteUser: "dev"}, "dev"),
		)

		It("rejects root and malformed user names", func() {
			for _, user := range []string{"root", "Bad", "a b", "x;rm -rf /"} {
				_, err := devcontainer.Generate(nil, devcontainer.Options{RemoteUser: user})
				Expect(err).To(MatchError(ContainSubstring("invalid remote user")), user)
			}
		})
	})

	Context("in a disposable container", Label("docker"), func() {
		BeforeEach(func(ctx SpecContext) {
			if _, err := exec.LookPath("docker"); err != nil {
				Skip("docker is not installed")
			}
			out, err := exec.CommandContext(ctx, "docker", "info", "--format", "{{.OSType}}").Output()
			if err != nil {
				Skip("docker is not running")
			}
			if strings.TrimSpace(string(out)) != "linux" {
				Skip("docker daemon is not configured for Linux containers")
			}
		})
		// cleanup runs docker with a fresh, bounded context: the spec's own
		// context is already cancelled when cleanup runs.
		cleanup := func(args ...string) {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			_ = exec.CommandContext(ctx, "docker", args...).Run()
		}

		DescribeTable("builds the generated Dockerfile and runs a tool as the declared remote user",
			func(ctx SpecContext, image string) {
				result, err := devcontainer.Generate([]types.CrossPlatformApp{apt("curl")}, devcontainer.Options{Image: image})
				Expect(err).NotTo(HaveOccurred())
				data, err := result.Marshal()
				Expect(err).NotTo(HaveOccurred())
				var spec devcontainer.Spec
				Expect(json.Unmarshal(data, &spec)).To(Succeed())
				Expect(spec.RemoteUser).NotTo(BeEmpty())

				dir := GinkgoT().TempDir()
				Expect(os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte(result.Dockerfile), 0o600)).To(Succeed())
				tag := fmt.Sprintf("devex-devcontainer-test:%d", time.Now().UnixNano())
				DeferCleanup(cleanup, "rmi", "-f", tag)
				output, err := exec.CommandContext(ctx, "docker", "build", "-q", "-t", tag, dir).CombinedOutput()
				Expect(err).NotTo(HaveOccurred(), string(output))
				output, err = exec.CommandContext(ctx, "docker", "run", "--rm", "--user", spec.RemoteUser, tag, "sh", "-c", "id -un && curl --version").CombinedOutput()
				Expect(err).NotTo(HaveOccurred(), string(output))
				Expect(string(output)).To(HavePrefix(spec.RemoteUser + "\n"))
				Expect(string(output)).To(ContainSubstring("curl"))
			},
			Entry("default image", SpecTimeout(15*time.Minute), devcontainer.DefaultImage),
			Entry("custom Debian image", SpecTimeout(15*time.Minute), "debian:12-slim"),
			Entry("official image whose user is not vscode", SpecTimeout(15*time.Minute), "mcr.microsoft.com/devcontainers/javascript-node:24-trixie"),
		)

		DescribeTable("starts through the Dev Container CLI and executes as the remote user",
			func(ctx SpecContext, apps []types.CrossPlatformApp, image string) {
				if _, err := exec.LookPath("devcontainer"); err != nil {
					Skip("the devcontainer CLI is not installed")
				}
				result, err := devcontainer.Generate(apps, devcontainer.Options{Image: image})
				Expect(err).NotTo(HaveOccurred())
				data, err := result.Marshal()
				Expect(err).NotTo(HaveOccurred())
				workspace := GinkgoT().TempDir()
				Expect(os.MkdirAll(filepath.Join(workspace, ".devcontainer"), 0o755)).To(Succeed())
				Expect(os.WriteFile(filepath.Join(workspace, ".devcontainer", "devcontainer.json"), data, 0o600)).To(Succeed())
				Expect(os.WriteFile(filepath.Join(workspace, ".devcontainer", "Dockerfile"), []byte(result.Dockerfile), 0o600)).To(Succeed())
				DeferCleanup(func() {
					ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
					defer cancel()
					ids, _ := exec.CommandContext(ctx, "docker", "ps", "-aq", "--filter", "label=devcontainer.local_folder="+workspace).Output()
					for _, id := range strings.Fields(string(ids)) {
						cleanup("rm", "-f", id)
					}
				})
				output, err := exec.CommandContext(ctx, "devcontainer", "up", "--workspace-folder", workspace).CombinedOutput()
				Expect(err).NotTo(HaveOccurred(), string(output))
				output, err = exec.CommandContext(ctx, "devcontainer", "exec", "--workspace-folder", workspace, "id", "-un").CombinedOutput()
				Expect(err).NotTo(HaveOccurred(), string(output))
				Expect(strings.TrimSpace(string(output))).To(HaveSuffix(result.Spec.RemoteUser))
			},
			Entry("default image with a Feature", SpecTimeout(20*time.Minute), []types.CrossPlatformApp{{Name: "git"}, apt("curl")}, devcontainer.DefaultImage),
			Entry("custom Debian image with a Feature", SpecTimeout(20*time.Minute), []types.CrossPlatformApp{{Name: "git"}, apt("curl")}, "debian:12-slim"),
		)
	})
})
