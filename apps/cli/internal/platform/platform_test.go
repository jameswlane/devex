package platform

import (
	"os"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// Mock implementations for testing
type MockRuntimeProvider struct {
	goos   string
	goarch string
}

func (m MockRuntimeProvider) GOOS() string   { return m.goos }
func (m MockRuntimeProvider) GOARCH() string { return m.goarch }

type MockFileSystemProvider struct {
	files map[string][]byte
	stats map[string]bool
}

func (m MockFileSystemProvider) ReadFile(filename string) ([]byte, error) {
	if content, exists := m.files[filename]; exists {
		return content, nil
	}
	return nil, os.ErrNotExist
}

func (m MockFileSystemProvider) Stat(name string) (os.FileInfo, error) {
	if exists := m.stats[name]; exists {
		// Return a minimal mock file info
		return &mockFileInfo{name: name}, nil
	}
	return nil, os.ErrNotExist
}

type mockFileInfo struct {
	name string
}

func (m *mockFileInfo) Name() string       { return m.name }
func (m *mockFileInfo) Size() int64        { return 0 }
func (m *mockFileInfo) Mode() os.FileMode  { return 0 }
func (m *mockFileInfo) ModTime() time.Time { return time.Time{} }
func (m *mockFileInfo) IsDir() bool        { return false }
func (m *mockFileInfo) Sys() interface{}   { return nil }

// linuxSession is a DetectPlatform entry with one variable set and no os-release file.
func linuxSession(name, key, value, desktop string) TableEntry {
	return Entry(name, "linux", "amd64", func() {
		os.Clearenv()
		os.Setenv(key, value)
	}, "", DetectionResult{OS: "linux", DesktopEnv: desktop, Distribution: "unknown", Version: "unknown", Architecture: "amd64"})
}

var _ = Describe("Platform Detection", func() {
	DescribeTable("checks session names before falling back to process detection", func(ctx SpecContext, xdg, session, expected string) {
		GinkgoT().Setenv("XDG_CURRENT_DESKTOP", xdg)
		GinkgoT().Setenv("DESKTOP_SESSION", session)
		GinkgoT().Setenv("GDMSESSION", "")
		GinkgoT().Setenv("KDE_SESSION_VERSION", "")
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())
		host := &Platform{OS: "linux"}
		NewDetector().detectDesktopEnvironmentContext(ctx, host)
		Expect(host.DesktopEnv).To(Equal(expected))
	}, Entry("generic", "", "default", "unknown"), Entry("lightdm", "", "lightdm-xsession", "unknown"),
		Entry("ubuntu", "", "ubuntu", "unknown"), Entry("xsession", "", "xsession", "unknown"),
		Entry("Budgie", "Budgie:GNOME", "", "budgie"))

	Describe("DetectPlatform", func() {
		DescribeTable("platform detection scenarios",
			func(mockOS, mockArch string, setupEnv func(), osRelease string, expected DetectionResult) {
				// Setup environment. Some entries clear it, so put it back for
				// the specs that run later.
				environ := os.Environ()
				DeferCleanup(func() {
					os.Clearenv()
					for _, entry := range environ {
						// Windows also lists per-drive entries with no name.
						if key, value, _ := strings.Cut(entry, "="); key != "" {
							Expect(os.Setenv(key, value)).To(Succeed())
						}
					}
				})
				setupEnv()

				// Create mock providers
				mockRuntime := MockRuntimeProvider{
					goos:   mockOS,
					goarch: mockArch,
				}

				mockFS := MockFileSystemProvider{
					files: make(map[string][]byte),
					stats: make(map[string]bool),
				}

				if osRelease != "" {
					mockFS.files["/etc/os-release"] = []byte(osRelease)
				}

				// Create detector with mocks
				detector := NewPlatformDetectorWithProviders(mockRuntime, mockFS)
				result := detector.Detect()

				Expect(result).To(Equal(expected))
			},
			linuxSession("Linux with a generic session", "DESKTOP_SESSION", "default", "unknown"),
			linuxSession("Linux with Budgie before GNOME", "XDG_CURRENT_DESKTOP", "Budgie:GNOME", "budgie"),
			linuxSession("Linux with an LXQt session", "XDG_CURRENT_DESKTOP", "LXQt", "lxqt"),
			linuxSession("Linux with a distribution name before GNOME", "DESKTOP_SESSION", "ubuntu:GNOME", "gnome"),
			linuxSession("Linux with a Plasma Wayland session", "DESKTOP_SESSION", "plasmawayland", "kde"),
			linuxSession("Linux with a Budgie session", "DESKTOP_SESSION", "budgie-desktop", "budgie"),
			Entry("Linux with GNOME",
				"linux", "amd64",
				func() {
					os.Setenv("XDG_CURRENT_DESKTOP", "GNOME")
					os.Setenv("GNOME_DESKTOP_SESSION_ID", "1")
				},
				"",
				DetectionResult{
					OS:           "linux",
					DesktopEnv:   "gnome",
					Distribution: "unknown",
					Version:      "unknown",
					Architecture: "amd64",
				},
			),
			Entry("Linux Ubuntu",
				"linux", "amd64",
				func() { os.Clearenv() },
				`NAME="Ubuntu"
VERSION="22.04.3 LTS (Jammy Jellyfish)"
ID=ubuntu
ID_LIKE=debian
PRETTY_NAME="Ubuntu 22.04.3 LTS"
VERSION_ID="22.04"`,
				DetectionResult{
					OS:               "linux",
					DesktopEnv:       "unknown",
					Distribution:     "ubuntu",
					DistributionLike: []string{"debian"},
					Version:          "22.04",
					Architecture:     "amd64",
				},
			),
			Entry("macOS",
				"darwin", "arm64",
				func() { os.Clearenv() },
				"",
				DetectionResult{
					OS:           "darwin",
					DesktopEnv:   "darwin",
					Distribution: "",
					Version:      "",
					Architecture: "arm64",
				},
			),
			Entry("Windows",
				"windows", "amd64",
				func() { os.Clearenv() },
				"",
				DetectionResult{
					OS:           "windows",
					DesktopEnv:   "windows",
					Distribution: "",
					Version:      "",
					Architecture: "amd64",
				},
			),
		)
	})

	Describe("IsSupported", func() {
		DescribeTable("platform support scenarios",
			func(mockOS string, expected bool) {
				mockRuntime := MockRuntimeProvider{goos: mockOS}
				mockFS := MockFileSystemProvider{
					files: make(map[string][]byte),
					stats: make(map[string]bool),
				}

				detector := NewPlatformDetectorWithProviders(mockRuntime, mockFS)
				result := detector.IsSupported()

				Expect(result).To(Equal(expected))
			},
			Entry("Linux is supported", "linux", true),
			Entry("macOS is supported", "darwin", true),
			Entry("Windows is supported", "windows", true),
			Entry("FreeBSD is not supported", "freebsd", false),
		)
	})

	Describe("detectDistribution", func() {
		DescribeTable("distribution detection scenarios",
			func(mockOS string, osRelease string, fileStats map[string]bool, expectedDistribution string) {
				mockRuntime := MockRuntimeProvider{goos: mockOS}
				mockFS := MockFileSystemProvider{
					files: make(map[string][]byte),
					stats: make(map[string]bool),
				}

				if osRelease != "" {
					mockFS.files["/etc/os-release"] = []byte(osRelease)
				}

				for file, exists := range fileStats {
					mockFS.stats[file] = exists
				}

				detector := NewPlatformDetectorWithProviders(mockRuntime, mockFS)
				result := detector.detectDistribution()

				Expect(result).To(Equal(expectedDistribution))
			},
			Entry("Ubuntu via os-release",
				"linux",
				`NAME="Ubuntu"
ID=ubuntu
VERSION_ID="22.04"`,
				nil,
				"ubuntu",
			),
			Entry("Debian via fallback file",
				"linux",
				"",
				map[string]bool{"/etc/debian_version": true},
				"debian",
			),
			Entry("Arch via fallback file",
				"linux",
				"",
				map[string]bool{"/etc/arch-release": true},
				"arch",
			),
			Entry("Non-Linux OS",
				"darwin",
				"",
				nil,
				"",
			),
			Entry("Unknown Linux",
				"linux",
				"",
				nil,
				"unknown",
			),
		)
	})
})

var _ = Describe("Distribution ancestry", func() {
	DescribeTable("reads ID_LIKE without changing ID", func(release string, expected []string) {
		detector := NewPlatformDetectorWithProviders(MockRuntimeProvider{goos: "linux"}, MockFileSystemProvider{files: map[string][]byte{"/etc/os-release": []byte(release)}})
		result := detector.Detect()
		Expect(result.Distribution).To(Equal("linuxmint"))
		Expect(result.DistributionLike).To(Equal(expected))
	},
		Entry("quoted parents", "ID=linuxmint\nID_LIKE=\"ubuntu debian\"", []string{"ubuntu", "debian"}),
		Entry("single parent", "ID=linuxmint\nID_LIKE=ubuntu", []string{"ubuntu"}),
		Entry("single-quoted parents", "ID='linuxmint'\nID_LIKE='ubuntu debian'", []string{"ubuntu", "debian"}),
		Entry("unknown ancestry", "ID=linuxmint", []string(nil)),
	)
})

var _ = Describe("Libc detection", func() {
	DescribeTable("reads /usr/bin/ldd on Linux",
		func(goos string, ldd string, expected string) {
			mockFS := MockFileSystemProvider{files: map[string][]byte{}, stats: map[string]bool{}}
			if ldd != "" {
				mockFS.files["/usr/bin/ldd"] = []byte(ldd)
			}
			detector := NewPlatformDetectorWithProviders(MockRuntimeProvider{goos: goos, goarch: "amd64"}, mockFS)
			Expect(detector.Detect().Libc).To(Equal(expected))
		},
		Entry("Alpine musl ldd", "linux", "#!/bin/sh\nexec /lib/ld-musl-x86_64.so.1 --list \"$@\"\n", LibcMusl),
		Entry("glibc ldd", "linux", "#! /bin/bash\n# Copyright (C) 1996-2024 Free Software Foundation, Inc.\n# This file is part of the GNU C Library.\n", LibcGlibc),
		Entry("no ldd", "linux", "", ""),
		Entry("unrecognized ldd", "linux", "#!/bin/sh\necho hi\n", ""),
		Entry("macOS ignores ldd", "darwin", "GNU C Library", ""),
	)
})

var _ = Describe("Parent release detection", func() {
	DescribeTable("reads UbuntuRelease from UBUNTU_CODENAME and DebianRelease from /etc/debian_version",
		func(goos, osRelease, debianVersion, wantUbuntu, wantDebian string) {
			mockFS := MockFileSystemProvider{files: map[string][]byte{}, stats: map[string]bool{}}
			if osRelease != "" {
				mockFS.files["/etc/os-release"] = []byte(osRelease)
			}
			if debianVersion != "" {
				mockFS.files["/etc/debian_version"] = []byte(debianVersion)
			}
			detector := NewPlatformDetectorWithProviders(MockRuntimeProvider{goos: goos, goarch: "amd64"}, mockFS)
			result := detector.Detect()
			Expect(result.UbuntuRelease).To(Equal(wantUbuntu))
			Expect(result.DebianRelease).To(Equal(wantDebian))
		},
		Entry("Linux Mint 22.3",
			"linux",
			"ID=linuxmint\nID_LIKE=\"ubuntu debian\"\nVERSION_ID=\"22.3\"\nUBUNTU_CODENAME=\"noble\"\n",
			"trixie/sid\n",
			"24.04", "",
		),
		Entry("LMDE 7",
			"linux",
			"ID=linuxmint\nID_LIKE=debian\nVERSION_ID=\"7\"\nDEBIAN_CODENAME=trixie\n",
			"13.0\n",
			"", "13",
		),
		Entry("Ubuntu 26.04",
			"linux",
			"ID=ubuntu\nID_LIKE=debian\nVERSION_ID=\"26.04\"\nUBUNTU_CODENAME=resolute\n",
			"forky/sid\n",
			"26.04", "",
		),
		Entry("Parrot 7.5",
			"linux",
			"ID=parrot\nID_LIKE=debian\nVERSION_ID=\"7.5\"\n",
			"13.6\n",
			"", "13",
		),
		Entry("Kali",
			"linux",
			"ID=kali\nID_LIKE=debian\nVERSION_ID=\"2026.4\"\n",
			"kali-rolling\n",
			"", "",
		),
		Entry("non-Linux ignores Linux release files",
			"darwin",
			"ID=linuxmint\nUBUNTU_CODENAME=noble\n",
			"13.0\n",
			"", "",
		),
	)

	DescribeTable("ReleaseForCodename maps Debian and Ubuntu codenames",
		func(codename, wantDistro, wantVersion string, wantOK bool) {
			distro, version, ok := ReleaseForCodename(codename)
			Expect(ok).To(Equal(wantOK))
			Expect(distro).To(Equal(wantDistro))
			Expect(version).To(Equal(wantVersion))
		},
		Entry("buster", "buster", "debian", "10", true),
		Entry("bullseye", "bullseye", "debian", "11", true),
		Entry("bookworm", "bookworm", "debian", "12", true),
		Entry("trixie", "trixie", "debian", "13", true),
		Entry("forky", "forky", "debian", "14", true),
		Entry("case-insensitive", "Trixie", "debian", "13", true),
		Entry("jammy", "jammy", "ubuntu", "22.04", true),
		Entry("noble", "noble", "ubuntu", "24.04", true),
		Entry("resolute", "resolute", "ubuntu", "26.04", true),
		Entry("unknown codename", "sid", "", "", false),
	)

	DescribeTable("IsKnownRelease checks Debian and Ubuntu release numbers",
		func(distro, version string, want bool) {
			Expect(IsKnownRelease(distro, version)).To(Equal(want))
		},
		Entry("debian 12", "debian", "12", true),
		Entry("debian 13", "debian", "13", true),
		Entry("debian unknown", "debian", "99", false),
		Entry("debian point release not normalized", "debian", "13.8", false),
		Entry("ubuntu 24.04", "ubuntu", "24.04", true),
		Entry("ubuntu 26.04", "ubuntu", "26.04", true),
		Entry("ubuntu unknown", "ubuntu", "99.04", false),
		Entry("other distro", "fedora", "42", false),
	)
})
