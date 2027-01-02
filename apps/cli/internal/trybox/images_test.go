package trybox

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/platform"
)

var _ = Describe("ImageFor and image table", func() {
	DescribeTable("direct supported images",
		func(distro, version, arch, wantRef, wantName string) {
			choice, err := ImageFor(platform.DetectionResult{
				OS:           "linux",
				Distribution: distro,
				Version:      version,
				Architecture: arch,
				Libc:         platform.LibcGlibc,
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(choice.StandIn).To(BeFalse())
			Expect(choice.System).To(Equal(wantName))
			Expect(choice.Image.Ref).To(Equal(wantRef))
			Expect(choice.Image.Name).To(Equal(wantName))
			Expect(choice.Image.Packages).NotTo(BeEmpty())
		},
		Entry("Ubuntu 24.04 amd64", "ubuntu", "24.04", "amd64", "docker.io/library/ubuntu:24.04", "Ubuntu 24.04"),
		Entry("Ubuntu 24.04 arm64", "ubuntu", "24.04", "arm64", "docker.io/library/ubuntu:24.04", "Ubuntu 24.04"),
		Entry("Ubuntu 26.04 amd64", "ubuntu", "26.04", "amd64", "docker.io/library/ubuntu:26.04", "Ubuntu 26.04"),
		Entry("Ubuntu 26.04 arm64", "ubuntu", "26.04", "arm64", "docker.io/library/ubuntu:26.04", "Ubuntu 26.04"),
		Entry("Debian 12 amd64", "debian", "12", "amd64", "docker.io/library/debian:12", "Debian 12"),
		Entry("Debian 12 arm64", "debian", "12", "arm64", "docker.io/library/debian:12", "Debian 12"),
		Entry("Debian 13 amd64", "debian", "13", "amd64", "docker.io/library/debian:13", "Debian 13"),
		Entry("Debian 13 arm64", "debian", "13", "arm64", "docker.io/library/debian:13", "Debian 13"),
		Entry("Fedora 44 amd64", "fedora", "44", "amd64", "docker.io/library/fedora:44", "Fedora 44"),
		Entry("Fedora 44 arm64", "fedora", "44", "arm64", "docker.io/library/fedora:44", "Fedora 44"),
		Entry("Fedora 45 amd64", "fedora", "45", "amd64", "docker.io/library/fedora:45", "Fedora 45"),
		Entry("Fedora 45 arm64", "fedora", "45", "arm64", "docker.io/library/fedora:45", "Fedora 45"),
		Entry("CentOS Stream 9 amd64", "centos", "9", "amd64", "quay.io/centos/centos:stream9", "CentOS Stream 9"),
		Entry("CentOS Stream 9 arm64", "centos", "9", "arm64", "quay.io/centos/centos:stream9", "CentOS Stream 9"),
		Entry("CentOS Stream 10 amd64", "centos", "10", "amd64", "quay.io/centos/centos:stream10", "CentOS Stream 10"),
		Entry("CentOS Stream 10 arm64", "centos", "10", "arm64", "quay.io/centos/centos:stream10", "CentOS Stream 10"),
		Entry("openSUSE Leap 16.0 amd64", "opensuse-leap", "16.0", "amd64", "docker.io/opensuse/leap:16.0", "openSUSE Leap 16.0"),
		Entry("openSUSE Leap 16.0 arm64", "opensuse-leap", "16.0", "arm64", "docker.io/opensuse/leap:16.0", "openSUSE Leap 16.0"),
		Entry("openSUSE Leap 16.1 amd64", "opensuse-leap", "16.1", "amd64", "docker.io/opensuse/leap:16.1", "openSUSE Leap 16.1"),
		Entry("openSUSE Leap 16.1 arm64", "opensuse-leap", "16.1", "arm64", "docker.io/opensuse/leap:16.1", "openSUSE Leap 16.1"),
		Entry("openSUSE Tumbleweed amd64", "opensuse-tumbleweed", "20261229", "amd64", "docker.io/opensuse/tumbleweed:latest", "openSUSE Tumbleweed"),
		Entry("openSUSE Tumbleweed arm64", "opensuse-tumbleweed", "20261229", "arm64", "docker.io/opensuse/tumbleweed:latest", "openSUSE Tumbleweed"),
		Entry("Arch Linux amd64", "arch", "20261227.0.654923", "amd64", "docker.io/library/archlinux:base", "Arch Linux"),
	)

	DescribeTable("stand-in related systems",
		func(computer platform.DetectionResult, wantRef, wantSystem string) {
			choice, err := ImageFor(computer)
			Expect(err).NotTo(HaveOccurred())
			Expect(choice.StandIn).To(BeTrue())
			Expect(choice.Image.Ref).To(Equal(wantRef))
			Expect(choice.System).To(Equal(wantSystem))
		},
		Entry("Linux Mint 22 -> Ubuntu 24.04",
			platform.DetectionResult{
				OS: "linux", Distribution: "linuxmint", Version: "22",
				DistributionLike: []string{"ubuntu", "debian"}, UbuntuRelease: "24.04", Architecture: "amd64",
			},
			"docker.io/library/ubuntu:24.04", "Linux Mint 22",
		),
		Entry("LMDE 6 -> Debian 12",
			platform.DetectionResult{
				OS: "linux", Distribution: "linuxmint", Version: "6",
				DistributionLike: []string{"debian"}, DebianRelease: "12", Architecture: "amd64",
			},
			"docker.io/library/debian:12", "Linux Mint 6",
		),
		Entry("Pop!_OS 24.04 -> Ubuntu 24.04",
			platform.DetectionResult{
				OS: "linux", Distribution: "pop", Version: "24.04",
				DistributionLike: []string{"ubuntu", "debian"}, Architecture: "amd64",
			},
			"docker.io/library/ubuntu:24.04", "Pop!_OS 24.04",
		),
		Entry("KDE neon 24.04 -> Ubuntu 24.04",
			platform.DetectionResult{
				OS: "linux", Distribution: "neon", Version: "24.04",
				DistributionLike: []string{"ubuntu"}, Architecture: "amd64",
			},
			"docker.io/library/ubuntu:24.04", "KDE neon 24.04",
		),
		Entry("Raspbian 12 -> Debian 12",
			platform.DetectionResult{
				OS: "linux", Distribution: "raspbian", Version: "12",
				DistributionLike: []string{"debian"}, Architecture: "arm64",
			},
			"docker.io/library/debian:12", "Raspbian 12",
		),
		Entry("RHEL 9.4 -> CentOS Stream 9",
			platform.DetectionResult{
				OS: "linux", Distribution: "rhel", Version: "9.4",
				DistributionLike: []string{"fedora"}, Architecture: "amd64",
			},
			"quay.io/centos/centos:stream9", "RHEL 9.4",
		),
		Entry("Rocky Linux 9.5 -> CentOS Stream 9",
			platform.DetectionResult{
				OS: "linux", Distribution: "rocky", Version: "9.5",
				DistributionLike: []string{"rhel", "centos", "fedora"}, Architecture: "arm64",
			},
			"quay.io/centos/centos:stream9", "Rocky Linux 9.5",
		),
		Entry("AlmaLinux 10.0 -> CentOS Stream 10",
			platform.DetectionResult{
				OS: "linux", Distribution: "almalinux", Version: "10.0",
				DistributionLike: []string{"rhel", "centos", "fedora"}, Architecture: "amd64",
			},
			"quay.io/centos/centos:stream10", "AlmaLinux 10.0",
		),
	)

	DescribeTable("unsupported systems are refused and list supported systems",
		func(computer platform.DetectionResult) {
			_, err := ImageFor(computer)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("Ubuntu 24.04/26.04"))
			Expect(err.Error()).To(ContainSubstring("Debian 12/13"))
			Expect(err.Error()).To(ContainSubstring("Fedora 44/45"))
			Expect(err.Error()).To(ContainSubstring("CentOS Stream 9/10"))
			Expect(err.Error()).To(ContainSubstring("Arch Linux"))
		},
		Entry("macOS", platform.DetectionResult{OS: "darwin", Architecture: "arm64"}),
		Entry("Windows", platform.DetectionResult{OS: "windows", Architecture: "amd64"}),
		Entry("Alpine", platform.DetectionResult{OS: "linux", Distribution: "alpine", Version: "3.21", Libc: platform.LibcMusl, Architecture: "amd64"}),
		Entry("musl on otherwise matching name", platform.DetectionResult{OS: "linux", Distribution: "ubuntu", Version: "24.04", Libc: platform.LibcMusl, Architecture: "amd64"}),
		Entry("Manjaro", platform.DetectionResult{OS: "linux", Distribution: "manjaro", DistributionLike: []string{"arch"}, Architecture: "amd64"}),
		Entry("Arch on arm64", platform.DetectionResult{OS: "linux", Distribution: "arch", Architecture: "arm64"}),
		Entry("Ubuntu on 386", platform.DetectionResult{OS: "linux", Distribution: "ubuntu", Version: "24.04", Architecture: "386"}),
		Entry("Ubuntu 22.04 does not fall back to Debian", platform.DetectionResult{OS: "linux", Distribution: "ubuntu", Version: "22.04", DebianRelease: "12", Architecture: "amd64"}),
		Entry("Debian 11", platform.DetectionResult{OS: "linux", Distribution: "debian", Version: "11", Architecture: "amd64"}),
		Entry("Debian testing/sid", platform.DetectionResult{OS: "linux", Distribution: "debian", Version: "testing", Architecture: "amd64"}),
		Entry("Fedora 43", platform.DetectionResult{OS: "linux", Distribution: "fedora", Version: "43", Architecture: "amd64"}),
		Entry("RHEL 8.10", platform.DetectionResult{OS: "linux", Distribution: "rhel", Version: "8.10", Architecture: "amd64"}),
		Entry("Linux Mint 21 (Ubuntu 22.04 base) does not fall back to Debian", platform.DetectionResult{
			OS: "linux", Distribution: "linuxmint", Version: "21",
			DistributionLike: []string{"ubuntu", "debian"}, UbuntuRelease: "22.04", DebianRelease: "12", Architecture: "amd64",
		}),
		Entry("Kali rolling", platform.DetectionResult{
			OS: "linux", Distribution: "kali", Version: "2024.4",
			DistributionLike: []string{"debian"}, Architecture: "amd64",
		}),
		Entry("Kali even if version collides with Debian 12", platform.DetectionResult{
			OS: "linux", Distribution: "kali", Version: "12",
			DistributionLike: []string{"debian"}, DebianRelease: "12", Architecture: "amd64",
		}),
		Entry("Debian testing derivative with empty DebianRelease", platform.DetectionResult{
			OS: "linux", Distribution: "siduction", Version: "rolling",
			DistributionLike: []string{"debian"}, Architecture: "amd64",
		}),
	)

	It("returns independent copies so callers cannot mutate the image table", func() {
		choice, err := ImageFor(platform.DetectionResult{
			OS: "linux", Distribution: "ubuntu", Version: "24.04", Architecture: "amd64",
		})
		Expect(err).NotTo(HaveOccurred())
		choice.Image.Packages[0] = "tampered"
		choice.Image.Architectures[0] = "tampered"

		again, err := ImageFor(platform.DetectionResult{
			OS: "linux", Distribution: "ubuntu", Version: "24.04", Architecture: "amd64",
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(again.Image.Packages[0]).NotTo(Equal("tampered"))
		Expect(again.Image.Architectures[0]).NotTo(Equal("tampered"))
	})

	It("stays in sync with apps/cli/test/e2e/docker/Dockerfile.* and zypper-setup.sh", func() {
		dockerDir := filepath.Join("..", "..", "test", "e2e", "docker")
		dirFS := os.DirFS(dockerDir)

		entries, err := fs.ReadDir(dirFS, ".")
		Expect(err).NotTo(HaveOccurred())

		e2eZypper, err := fs.ReadFile(dirFS, "zypper-setup.sh")
		Expect(err).NotTo(HaveOccurred())
		Expect(zypperSetupScript).To(Equal(string(e2eZypper)), "embedded zypper-setup.sh drifted from test/e2e/docker/zypper-setup.sh")

		testOnlyPackages := map[string]bool{
			"gnupg2":     true,
			"rpm-build":  true,
			"rpm-sign":   true,
			"sequoia-sq": true,
		}

		tableByRef := make(map[string]Image, len(supportedImages))
		for _, img := range supportedImages {
			tableByRef[img.Ref] = img
		}

		seenRefs := make(map[string]bool, len(supportedImages))
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasPrefix(entry.Name(), "Dockerfile.") {
				continue
			}
			raw, readErr := fs.ReadFile(dirFS, entry.Name())
			Expect(readErr).NotTo(HaveOccurred(), "read %s", entry.Name())
			content := string(raw)

			ref, pkgs := parseE2EDockerfile(content, entry.Name())
			Expect(tableByRef).To(HaveKey(ref), "%s FROM %s missing from supportedImages", entry.Name(), ref)
			seenRefs[ref] = true

			var filtered []string
			for _, pkg := range pkgs {
				if !testOnlyPackages[pkg] {
					filtered = append(filtered, pkg)
				}
			}
			want := slices.Clone(tableByRef[ref].Packages)
			slices.Sort(filtered)
			slices.Sort(want)
			Expect(filtered).To(Equal(want), "%s packages drifted from supportedImages[%s]", entry.Name(), ref)

			if tableByRef[ref].Distribution == "ubuntu" || tableByRef[ref].Distribution == "debian" {
				for _, line := range strings.Split(strings.TrimSpace(aptRetriesConfig), "\n") {
					Expect(content).To(ContainSubstring(line), "%s apt retries drifted", entry.Name())
				}
			}
		}

		Expect(seenRefs).To(HaveLen(len(supportedImages)), "Dockerfile count drifted from supportedImages")
	})
})

func parseE2EDockerfile(content, filename string) (string, []string) {
	GinkgoHelper()
	var fromRef string
	var pkgs []string

	lines := joinDockerfileContinuations(content)
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if rest, ok := strings.CutPrefix(trimmed, "FROM "); ok {
			fields := strings.Fields(rest)
			Expect(fields).NotTo(BeEmpty(), "empty FROM in %s", filename)
			fromRef = normalizeDockerRef(fields[0])
			continue
		}
		if rest, ok := strings.CutPrefix(trimmed, "RUN "); ok {
			if found := extractInstalledPackages(rest); len(found) > 0 {
				pkgs = found
			}
		}
	}
	Expect(fromRef).NotTo(BeEmpty(), "missing FROM in %s", filename)
	Expect(pkgs).NotTo(BeEmpty(), "missing package install RUN in %s", filename)
	return fromRef, pkgs
}

func joinDockerfileContinuations(content string) []string {
	var out []string
	var cur strings.Builder
	for _, raw := range strings.Split(content, "\n") {
		trimmedRight := strings.TrimRight(raw, " \t\r")
		if withoutSlash, ok := strings.CutSuffix(trimmedRight, "\\"); ok {
			cur.WriteString(withoutSlash)
			cur.WriteByte(' ')
			continue
		}
		cur.WriteString(trimmedRight)
		out = append(out, cur.String())
		cur.Reset()
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

func normalizeDockerRef(ref string) string {
	firstSlash := strings.IndexByte(ref, '/')
	if firstSlash < 0 {
		return "docker.io/library/" + ref
	}
	host := ref[:firstSlash]
	if !strings.ContainsAny(host, ".:") && host != "localhost" {
		return "docker.io/" + ref
	}
	return ref
}

func extractInstalledPackages(runCmd string) []string {
	segments := strings.Split(runCmd, "&&")
	for _, seg := range segments {
		fields := strings.Fields(seg)
		if len(fields) == 0 {
			continue
		}
		switch {
		case len(fields) >= 2 && fields[0] == "apt-get" && fields[1] == "install":
			return nonFlagTokens(fields[2:])
		case len(fields) >= 2 && fields[0] == "dnf" && fields[1] == "install":
			return nonFlagTokens(fields[2:])
		case len(fields) >= 2 && fields[0] == "sh" && strings.HasSuffix(fields[1], "zypper-setup.sh"):
			return nonFlagTokens(fields[2:])
		case len(fields) >= 2 && fields[0] == "pacman" && strings.HasPrefix(fields[1], "-S"):
			return nonFlagTokens(fields[2:])
		}
	}
	return nil
}

func nonFlagTokens(tokens []string) []string {
	var out []string
	for _, tok := range tokens {
		if strings.HasPrefix(tok, "-") {
			continue
		}
		out = append(out, tok)
	}
	return out
}
