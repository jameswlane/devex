package types_test

import (
	"context"
	"os/exec"
	"runtime"

	"github.com/jameswlane/devex/apps/cli/internal/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gopkg.in/yaml.v3"
)

var _ = Describe("Structured package configuration", func() {
	It("decodes structured YAML and preserves fields in legacy conversions", func() {
		var app types.CrossPlatformApp
		Expect(yaml.Unmarshal([]byte(`name: editor
install:
  - provider: snap
    snap:
      packages: [nvim, ghostty]
      options:
        flags: [--classic, --channel=latest/edge]
`), &app)).To(Succeed())
		Expect(app.Validate()).To(Succeed())
		legacy := app.ToLegacyAppConfig()
		Expect(legacy.Validate()).To(Succeed())
		Expect(legacy.Packages).To(Equal([]string{"nvim", "ghostty"}))
		Expect(legacy.Options).To(Equal([]string{"--classic", "--channel=latest/edge"}))
		Expect(legacy.PackageQueryCommand()).To(Equal("snap install 'nvim' 'ghostty'"))
	})
	It("renders literal structured arguments safely for the streaming installer", func() {
		if runtime.GOOS == "windows" {
			Skip("POSIX sh argument quoting test requires sh")
		}
		literal := `track with spaces;$(printf injected)'"`
		opt := types.InstallOption{
			Provider: "snap",
			Config: map[string]any{
				"packages": []string{"nvim"},
				"options":  map[string]any{"flags": []string{"--channel", literal}},
			},
		}
		arguments, err := opt.ShellPackageArguments()
		Expect(err).NotTo(HaveOccurred())
		output, err := exec.CommandContext(context.Background(), "sh", "-c", "printf '%s\\n' "+arguments).Output()
		Expect(err).NotTo(HaveOccurred())
		Expect(string(output)).To(Equal("--channel=" + literal + "\nnvim\n"))
	})
	It("adapts setup's docker run command to the docker plugin's install argv (#698)", func() {
		request, err := types.ResolvePackageInstall("docker", "docker run -d --name postgres16 --restart unless-stopped -p 127.0.0.1:5432:5432 -e POSTGRES_HOST_AUTH_METHOD=trust postgres:16", nil, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(request.Packages).To(Equal([]string{"postgres:16"}))
		Expect(request.Options).To(Equal([]string{"-d", "--name=postgres16", "--restart=unless-stopped", "-p=127.0.0.1:5432:5432", "-e=POSTGRES_HOST_AUTH_METHOD=trust"}))
		_, err = types.ResolvePackageInstall("docker", "docker exec postgres16", nil, nil)
		Expect(err).To(MatchError(ContainSubstring("manager executable requires")))
		_, err = types.ResolvePackageInstall("docker", "docker run --privileged postgres:16", nil, nil)
		Expect(err).To(MatchError(ContainSubstring("unsupported docker package option")))
	})
	DescribeTable("takes the words after a docker run image as the container's command (#1476)",
		func(command string, options []string, want types.PackageInstallRequest) {
			request, err := types.ResolvePackageInstall("docker", command, nil, options)
			Expect(err).NotTo(HaveOccurred())
			Expect(request).To(Equal(want))
		},
		Entry("one word", "docker run ghcr.io/corp/app:1 true", nil,
			types.PackageInstallRequest{Packages: []string{"ghcr.io/corp/app:1"}, Command: []string{"true"}}),
		Entry("flags and a quoted word", `docker run -d --name web app:1 serve --name other -p 80 "two words"`, []string{"--restart=always"},
			types.PackageInstallRequest{
				Packages: []string{"app:1"},
				Options:  []string{"-d", "--name=web", "--restart=always"},
				Command:  []string{"serve", "--name", "other", "-p", "80", "two words"},
			}),
		Entry("removal still names every container", "docker remove web cache", nil,
			types.PackageInstallRequest{Packages: []string{"web", "cache"}}),
	)
	DescribeTable("keeps text that is special only to a shell in a package list (#1524)",
		func(method, command string, want []string) {
			request, err := types.ResolvePackageInstall(method, command, nil, nil)
			Expect(err).NotTo(HaveOccurred())
			Expect(request.Packages).To(Equal(want))
			request, err = types.ReadPackageInstall(method, command, nil, nil)
			Expect(err).NotTo(HaveOccurred())
			Expect(request.Packages).To(Equal(want))
		},
		Entry("minimum version", "dnf", "git>=2.40", []string{"git>=2.40"}),
		Entry("quoted minimum version", "dnf", `"git >= 2.40" curl`, []string{"git >= 2.40", "curl"}),
		Entry("exact version first, like an assignment", "apt", "bc=1.07.1-3ubuntu4 curl", []string{"bc=1.07.1-3ubuntu4", "curl"}),
		Entry("shell keywords", "apt", "time", []string{"time"}),
		Entry("keyword before another package", "apt", "time if", []string{"time", "if"}),
		Entry("glob", "apt", "python3-* lib?", []string{"python3-*", "lib?"}),
		Entry("extras", "pip", "uvicorn[standard] 'black[jupyter]'", []string{"uvicorn[standard]", "black[jupyter]"}),
		Entry("tilde version", "npm", "left-pad@~1.3 ~local", []string{"left-pad@~1.3", "~local"}),
		Entry("braces", "apt", "lib{a,b}", []string{"lib{a,b}"}),
		Entry("private-use character", "apt", "cli\ue041 git>=2", []string{"cli\ue041", "git>=2"}),
		Entry("hash", "apt", "a #b c#d", []string{"a", "#b", "c#d"}),
	)

	DescribeTable("refuses shell operators and expansions in a package list",
		func(command string) {
			_, err := types.ResolvePackageInstall("apt", command, nil, nil)
			Expect(err).To(HaveOccurred())
			_, err = types.ReadPackageInstall("apt", command, nil, nil)
			Expect(err).To(HaveOccurred())
		},
		Entry("list", "git && curl"),
		Entry("semicolon", "git; curl"),
		Entry("pipe", "git | curl"),
		Entry("background", "git & curl"),
		Entry("line break", "git\ncurl"),
		Entry("carriage return", "git\rcurl"),
		Entry("variable", "git $PACKAGE"),
		Entry("braced variable", "git ${PACKAGE}"),
		Entry("command substitution", "git $(id)"),
		Entry("backticks", "git `id`"),
		Entry("unclosed quote", `git "curl`),
	)

	DescribeTable("reads the image of a docker command that only bash can run (#1524)",
		func(command string, want types.PackageInstallRequest) {
			_, err := types.ResolvePackageInstall("docker", command, nil, nil)
			Expect(err).To(MatchError(types.ErrShellSyntax))
			request, err := types.ReadPackageInstall("docker", command, nil, nil)
			Expect(err).NotTo(HaveOccurred())
			Expect(request).To(Equal(want))
		},
		Entry("tilde and glob", "docker run --name web -v ~/data:/data app:1 ls *.txt",
			types.PackageInstallRequest{Packages: []string{"app:1"}, Options: []string{"--name=web", "-v=~/data:/data"}, Command: []string{"ls", "*.txt"}}),
		Entry("first command of a list", "docker run --name web app:1 && docker run app:2",
			types.PackageInstallRequest{Packages: []string{"app:1"}, Options: []string{"--name=web"}}),
		Entry("first of several lines", "docker run --name web app:1\necho ready",
			types.PackageInstallRequest{Packages: []string{"app:1"}, Options: []string{"--name=web"}}),
	)

	It("refuses to read a docker run command without an image", func() {
		_, err := types.ReadPackageInstall("docker", "docker run --rm --name web", nil, nil)
		Expect(err).To(MatchError(ContainSubstring("names no image")))
	})

	DescribeTable("reads image and known options from docker run commands with unknown options while ResolvePackageInstall still refuses",
		func(command string, want types.PackageInstallRequest) {
			_, err := types.ResolvePackageInstall("docker", command, nil, nil)
			Expect(err).To(HaveOccurred())
			request, err := types.ReadPackageInstall("docker", command, nil, nil)
			Expect(err).NotTo(HaveOccurred())
			Expect(request).To(Equal(want))
		},
		Entry("--rm switch",
			"docker run -d --rm --name rmdb -p 1:1 redis:7",
			types.PackageInstallRequest{Packages: []string{"redis:7"}, Options: []string{"-d", "--name=rmdb", "-p=1:1"}},
		),
		Entry("--rm=true and -it switches with container command",
			"docker run --rm=true -it --init --name box alpine:3 sh -c echo --name not-this",
			types.PackageInstallRequest{Packages: []string{"alpine:3"}, Options: []string{"--name=box"}, Command: []string{"sh", "-c", "echo", "--name", "not-this"}},
		),
		Entry("grouped short switch + value and attached short value",
			"docker run -dp 80:80 -p81:81 -eFOO=bar --hostname myhost --name web redis:7 --rm",
			types.PackageInstallRequest{Packages: []string{"redis:7"}, Options: []string{"-d", "-p=80:80", "-p=81:81", "-e=FOO=bar", "--name=web"}, Command: []string{"--rm"}},
		),
		Entry("unknown value-taking short option -h does not consume image",
			"docker run -h myhost --network host --name rmdb redis:7",
			types.PackageInstallRequest{Packages: []string{"redis:7"}, Options: []string{"--name=rmdb"}},
		),
		Entry("double dash ends options before image",
			"docker run -d --rm --name rmdb -- redis:7 --name ignored",
			types.PackageInstallRequest{Packages: []string{"redis:7"}, Options: []string{"-d", "--name=rmdb"}, Command: []string{"--name", "ignored"}},
		),
		Entry("unknown option combined with shell syntax",
			"docker run -d --rm --name rmdb -v ~/data:/data redis:7 && echo ready",
			types.PackageInstallRequest{Packages: []string{"redis:7"}, Options: []string{"-d", "--name=rmdb", "-v=~/data:/data"}},
		),
	)

	It("keeps several docker images as packages, since docker run would take the second as a command", func() {
		app := types.CrossPlatformApp{Name: "pair", Install: []types.InstallOption{{Provider: "docker", Config: map[string]any{
			"packages": []string{"redis:7", "valkey:8"},
			"options":  map[string]any{"flags": []string{"-d", "--name=cache"}},
		}}}}
		legacy := app.ToLegacyAppConfig()
		Expect(legacy.InstallCommand).To(BeEmpty())
		Expect(legacy.Packages).To(Equal([]string{"redis:7", "valkey:8"}))
		Expect(legacy.Options).To(Equal([]string{"-d", "--name=cache"}))
		request, err := types.ResolvePackageInstall("docker", legacy.PackageQueryCommand(), nil, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(request).To(Equal(types.PackageInstallRequest{Packages: legacy.Packages, Options: []string{"--name=cache"}}))
	})
	It("uses winget catalog scope in status and removal selectors unless overridden", func() {
		for _, tc := range []struct {
			flags []string
			want  string
		}{{nil, "system"}, {[]string{"--scope", "user"}, "user"}} {
			app := types.CrossPlatformApp{Name: "Editor", Install: []types.InstallOption{{Provider: "winget", Scope: "system", Config: map[string]any{"packages": []string{"Microsoft.VisualStudioCode"}, "options": map[string]any{"flags": tc.flags}}}}}
			cfg := app.ToLegacyAppConfig()
			for _, cmd := range []string{cfg.PackageQueryCommand(), cfg.WithKindSelector("Microsoft.VisualStudioCode")} {
				req, err := types.ResolvePackageInstall("winget", cmd, nil, nil)
				Expect(err).NotTo(HaveOccurred())
				Expect(req.Options).To(Equal([]string{"--scope=" + tc.want}))
			}
		}
	})
	It("passes a winget install scope as a plugin option", func() {
		request, err := types.ResolvePackageInstall("winget", "winget install --scope machine Docker.DockerDesktop", nil, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(request.Options).To(Equal([]string{"--scope=machine"}))
		Expect(request.Packages).To(Equal([]string{"Docker.DockerDesktop"}))
		request, err = types.ResolvePackageInstall("winget", "", []string{"Git.Git"}, []string{"--scope=user"})
		Expect(err).NotTo(HaveOccurred())
		Expect(request.Options).To(Equal([]string{"--scope=user"}))
		_, err = types.ResolvePackageInstall("winget", "Git.Git --scope global", nil, nil)
		Expect(err).To(MatchError(ContainSubstring("winget option --scope must be user or machine")))
		_, err = types.ResolvePackageInstall("winget", "Git.Git --force", nil, nil)
		Expect(err).To(MatchError(ContainSubstring("unsupported winget package option")))
	})
	It("queries an rpm app by its uninstall_command package name, not its .rpm file (#421)", func() {
		config := types.AppConfig{InstallMethod: "rpm", InstallCommand: "/opt/pkgs/tool-1.0-1.x86_64.rpm", UninstallCommand: "tool"}
		Expect(config.PackageQueryCommand()).To(Equal("tool"))
		config.UninstallCommand = ""
		Expect(config.PackageQueryCommand()).To(Equal("/opt/pkgs/tool-1.0-1.x86_64.rpm"))
	})
	It("keeps the zypper pattern selection for install, removal and queries", func() {
		config := types.AppConfig{InstallMethod: "zypper", Packages: []string{"devel_basis"}, Options: []string{"-t", "pattern"}}
		Expect(config.PackageQueryCommand()).To(Equal("zypper install '--type=pattern' 'devel_basis'"))
		request, err := types.ResolvePackageInstall("zypper", "-t pattern devel_basis", nil, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(request).To(Equal(types.PackageInstallRequest{Packages: []string{"devel_basis"}, Options: []string{"--type=pattern"}}))
		arguments, err := types.InstallOption{
			Provider: "zypper",
			Config: map[string]any{
				"packages": []string{"devel_basis"},
				"options":  map[string]any{"flags": []string{"--type=pattern"}},
			},
		}.ShellPackageArguments()
		Expect(err).NotTo(HaveOccurred())
		Expect(arguments).To(Equal("'--type=pattern' 'devel_basis'"))
	})
	DescribeTable("rejects zypper selections the plugin cannot honor",
		func(command, message string) {
			_, err := types.ResolvePackageInstall("zypper", command, nil, nil)
			Expect(err).To(MatchError(ContainSubstring(message)))
		},
		Entry("unknown type", "--type product openSUSE", "must be package or pattern"),
		Entry("missing value", "devel_basis -t", "requires a value"),
		Entry("other zypper option", "--no-recommends git", "unsupported zypper package option"),
	)
	DescribeTable("accepts a version relation only for a system package manager",
		func(provider, pkg string, accepted bool) {
			request, err := types.ResolvePackageInstall(provider, "", []string{pkg}, nil)
			if accepted {
				Expect(err).NotTo(HaveOccurred())
				Expect(request.Packages).To(Equal([]string{pkg}))
				return
			}
			Expect(err).To(MatchError(ContainSubstring("invalid package identifier")))
		},
		Entry("dnf", "dnf", "git>=2.40", true),
		Entry("dnf with spaces", "dnf", "git >= 1:2.40-1.el9", true),
		Entry("zypper", "zypper", "git>=2.40", true),
		Entry("pacman", "pacman", "git<3", true),
		Entry("npm, whose Windows shim runs through cmd.exe", "npm", "prettier>=3", false),
		Entry("a redirect without a version", "dnf", "git>", false),
		Entry("a redirect to a path", "dnf", "git>/etc/passwd", false),
		Entry("an append", "dnf", "git>>out", false),
		Entry("a second command after the version", "dnf", "git>=2.40;id", false),
		Entry("a substitution in the name", "dnf", "$(id)>=2.40", false),
		Entry("an option before the relation", "dnf", "--root>=2.40", false),
	)
	It("validates options across all install entries", func() {
		app := types.CrossPlatformApp{
			Name: "editor",
			Install: []types.InstallOption{
				{Provider: "snap", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"nvim"}}},
				{ID: "snap-edge", Provider: "snap", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"nvim"}, "options": map[string]any{"flags": []string{"--channel"}}}},
			},
		}
		Expect(app.Validate()).To(HaveOccurred())
	})
})
