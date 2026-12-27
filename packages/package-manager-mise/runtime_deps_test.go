package main_test

import (
	"context"
	"debug/elf"
	"encoding/binary"
	"os"
	"path/filepath"
	"runtime"
	"strconv"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	main "github.com/jameswlane/devex/packages/package-manager-mise"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

var _ = Describe("Catalog-declared runtime_deps (#703, #860)", func() {
	var (
		plugin   *main.MisePlugin
		libDir   string
		restores []func()
	)

	nodeWithLibatomic := func() main.MiseItem {
		return main.MiseItem{
			ID:    "Node.js",
			Tools: []main.MiseToolSpec{{Tool: "node", Version: "lts"}},
			RuntimeDeps: []main.MiseRuntimeDep{{
				Library: "libatomic.so.1",
				OS:      "linux",
				Packages: map[string]string{
					"apt":    "libatomic1",
					"dnf":    "libatomic",
					"zypper": "libatomic1",
				},
			}},
		}
	}

	BeforeEach(func() {
		plugin = main.NewMisePlugin()
		plugin.InitLogger(sdk.NewDefaultLogger(false))
		GinkgoT().Setenv("MISE_LOCAL", "0")
		libDir = GinkgoT().TempDir()
		restores = []func(){
			main.SetTargetOS("linux"),
			main.SetLibrarySearchDirs([]string{filepath.Join(libDir, "*")}),
			main.SetLdconfigPaths(nil),
			main.SetNativeELFMachine(elf.EM_X86_64),
		}
	})

	AfterEach(func() {
		for i := len(restores) - 1; i >= 0; i-- {
			restores[i]()
		}
	})

	writeELF := func(path string, machine elf.Machine) {
		header := make([]byte, 64)
		copy(header, elf.ELFMAG)
		header[elf.EI_CLASS] = byte(elf.ELFCLASS64)
		header[elf.EI_DATA] = byte(elf.ELFDATA2LSB)
		header[elf.EI_VERSION] = byte(elf.EV_CURRENT)
		binary.LittleEndian.PutUint16(header[16:], uint16(elf.ET_DYN))
		binary.LittleEndian.PutUint16(header[18:], uint16(machine))
		binary.LittleEndian.PutUint32(header[20:], uint32(elf.EV_CURRENT))
		binary.LittleEndian.PutUint16(header[52:], 64)
		Expect(os.MkdirAll(filepath.Dir(path), 0o755)).To(Succeed())
		Expect(os.WriteFile(path, header, 0o644)).To(Succeed())
	}

	provideLibatomic := func() {
		writeELF(filepath.Join(libDir, "x86_64-linux-gnu", "libatomic.so.1"), elf.EM_X86_64)
	}

	fakeLdconfig := func(path string) {
		if runtime.GOOS == "windows" {
			Skip("the fake ldconfig is a shell script")
		}
		script := filepath.Join(GinkgoT().TempDir(), "ldconfig")
		body := "#!/bin/sh\nprintf '2 libs found in cache\\n\\tlibc.so.6 (libc6,x86-64) => /lib/libc.so.6\\n\\tlibatomic.so.1 (libc6,x86-64) => " + path + "\\n'\n"
		Expect(os.WriteFile(script, []byte(body), 0o755)).To(Succeed())
		restores = append(restores, main.SetLdconfigPaths([]string{script}))
	}

	It("installs declared apt package before mise use on Linux", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "mise", "apt-get")

		_, err := sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandInstall, nodeWithLibatomic()))
		Expect(err).NotTo(HaveOccurred())

		Expect(recorder.Calls("apt-get")).To(Equal([]sdktest.Call{
			{Args: []string{"install", "-y", "libatomic1"}, ElevationRequested: true},
		}))
		Expect(recorder.Calls("mise")).To(Equal([]sdktest.Call{
			{Args: []string{"use", "--global", "node@lts"}},
		}))
	})

	It("refreshes empty apt lists and retries once", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "mise", "apt-get")
		recorder.Script("apt-get", []string{"install", "-y", "libatomic1"}, sdktest.Response{ExitCode: 100})

		_, err := sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandInstall, nodeWithLibatomic()))

		Expect(err).To(MatchError(ContainSubstring("run `sudo apt-get install -y libatomic1` and retry")))
		Expect(recorder.Calls("apt-get")).To(Equal([]sdktest.Call{
			{Args: []string{"install", "-y", "libatomic1"}, ElevationRequested: true},
			{Args: []string{"update"}, ElevationRequested: true},
			{Args: []string{"install", "-y", "libatomic1"}, ElevationRequested: true},
		}))
		Expect(recorder.Calls("mise")).To(BeEmpty())
	})

	It("does not run apt-get update or retry when offline", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "mise", "apt-get")
		recorder.Script("apt-get", []string{"install", "-y", "libatomic1"}, sdktest.Response{ExitCode: 100})

		req := sdktest.NewRequest(sdk.CommandInstall).
			Item(nodeWithLibatomic()).
			Options(sdk.RequestOptions{Offline: true}).
			Build()
		_, err := sdktest.RunProvider(context.Background(), plugin, req)

		Expect(err).To(MatchError(ContainSubstring("run `sudo apt-get install -y libatomic1` and retry")))
		Expect(recorder.Calls("apt-get")).To(Equal([]sdktest.Call{
			{Args: []string{"install", "-y", "libatomic1"}, ElevationRequested: true},
		}))
		Expect(recorder.Calls("mise")).To(BeEmpty())
	})

	It("uses dnf package on Fedora", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "mise", "dnf")

		_, err := sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandInstall, nodeWithLibatomic()))
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("dnf")).To(Equal([]sdktest.Call{
			{Args: []string{"install", "-y", "libatomic"}, ElevationRequested: true},
		}))
	})

	It("skips the system package when the declared library is already present", func() {
		provideLibatomic()
		recorder := sdktest.NewRecorder(GinkgoT(), "mise", "apt-get")

		_, err := sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandInstall, nodeWithLibatomic()))
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("apt-get")).To(BeEmpty())
		Expect(recorder.Calls("mise")).To(HaveLen(1))
	})

	It("skips Linux-only runtime_deps on macOS", func() {
		restores = append(restores, main.SetTargetOS("darwin"))
		recorder := sdktest.NewRecorder(GinkgoT(), "mise", "apt-get")

		_, err := sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandInstall, nodeWithLibatomic()))
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("apt-get")).To(BeEmpty())
	})

	It("ignores a library built for another architecture", func() {
		writeELF(filepath.Join(libDir, "i386-linux-gnu", "libatomic.so.1"), elf.EM_386)
		recorder := sdktest.NewRecorder(GinkgoT(), "mise", "apt-get")

		_, err := sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandInstall, nodeWithLibatomic()))
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("apt-get")).To(HaveLen(1))
	})

	It("ignores an x32 library on 64-bit hosts", func() {
		if strconv.IntSize != 64 {
			Skip("the ELF class check applies to 64-bit builds")
		}
		path := filepath.Join(libDir, "x32", "libatomic.so.1")
		writeELF(path, elf.EM_X86_64)
		data, err := os.ReadFile(path)
		Expect(err).NotTo(HaveOccurred())
		data[elf.EI_CLASS] = byte(elf.ELFCLASS32)
		Expect(os.WriteFile(path, data, 0o644)).To(Succeed())

		recorder := sdktest.NewRecorder(GinkgoT(), "mise", "apt-get")
		_, err = sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandInstall, nodeWithLibatomic()))
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("apt-get")).To(HaveLen(1))
	})

	It("finds the library via ldconfig when outside standard search directories", func() {
		optPath := filepath.Join(GinkgoT().TempDir(), "opt", "libatomic.so.1")
		writeELF(optPath, elf.EM_X86_64)
		fakeLdconfig(optPath)
		recorder := sdktest.NewRecorder(GinkgoT(), "mise", "apt-get")

		_, err := sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandInstall, nodeWithLibatomic()))
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("apt-get")).To(BeEmpty())
	})

	It("does not install any native packages when no runtime_deps are declared", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "mise", "apt-get")

		_, err := sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandInstall, main.MiseItem{
			ID:    "Node.js",
			Tools: []main.MiseToolSpec{{Tool: "node", Version: "lts"}},
		}))
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("apt-get")).To(BeEmpty())
	})

	It("rejects invalid runtime_deps declarations", func() {
		_, err := sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandInstall, main.MiseItem{
			ID:    "Bad",
			Tools: []main.MiseToolSpec{{Tool: "node", Version: "lts"}},
			RuntimeDeps: []main.MiseRuntimeDep{{
				Library:  "../evil.so",
				Packages: map[string]string{"apt": "libatomic1"},
			}},
		}))
		Expect(err).To(MatchError(ContainSubstring("invalid runtime_deps library")))
	})
})
