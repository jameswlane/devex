package main_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"

	main "github.com/jameswlane/devex/packages/package-manager-curlpipe"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Recording the user PATH entries an install script adds (#970)", func() {
	const (
		bin   = `C:\Users\[dev] é\.local\bin`
		other = `%USERPROFILE%\go\bin`
	)
	var (
		recorder *sdktest.Recorder
		reads    []string
		readErr  error
		read     int
	)

	// The first value is the PATH before the script runs, the second after it.
	userPath := func(before, after string) { reads, read = []string{before, after}, 0 }
	install := func(scope string) error {
		req := sdktest.NewRequest(sdk.CommandInstall).Scope(scope).Item(main.CurlpipeItem{
			DownloadItemBase: sdk.DownloadItemBase{ID: "mise"},
			URL:              "https://mise.run/powershell",
			InstalledBinary:  "mise",
		}).Build()
		_, err := sdktest.RunProvider(context.Background(), main.NewCurlpipePlugin(), req)
		return err
	}
	record := func() string {
		file, err := main.UserPathRecord("mise")
		Expect(err).NotTo(HaveOccurred())
		return file
	}
	recorded := func() string {
		data, err := os.ReadFile(record())
		Expect(err).NotTo(HaveOccurred())
		return string(data)
	}

	BeforeEach(func() {
		DeferCleanup(main.SetTargetOS("windows"))
		state := GinkgoT().TempDir()
		GinkgoT().Setenv("DEVEX_STATE_DIR", state)
		readErr = nil
		DeferCleanup(main.SetUserPath(func() (string, error) {
			value := reads[min(read, len(reads)-1)]
			read++
			return value, readErr
		}))
		recorder = sdktest.NewRecorder(GinkgoT(), "curl", "powershell.exe")
		recorder.Fallback("curl", sdktest.Response{Stdout: "200 "})
		sdktest.CloseStdin(GinkgoT())
		GinkgoT().Setenv("DEVEX_UNATTENDED", "1")
		Expect(record()).To(Equal(filepath.Join(state, "user-path", "mise.txt")))
	})

	It("records only the new entry", func() {
		userPath(other+";", bin+";"+other+";")
		Expect(install("user")).To(Succeed())
		Expect(recorded()).To(Equal(bin + "\n"))
	})

	It("records nothing for an entry that was already there", func() {
		userPath(bin+";"+other, bin+";"+other)
		Expect(install("user")).To(Succeed())
		Expect(record()).NotTo(BeAnExistingFile())
	})

	It("keeps the entry of an earlier install when a reinstall adds none", func() {
		userPath(other, bin+";"+other)
		Expect(install("user")).To(Succeed())
		userPath(bin+";"+other, bin+";"+other)
		Expect(install("user")).To(Succeed())
		Expect(recorded()).To(Equal(bin + "\n"))
		userPath(other, bin+`;C:\second;`+other)
		Expect(install("user")).To(Succeed())
		Expect(recorded()).To(Equal(bin + "\n" + `C:\second` + "\n"))
	})

	It("records the entry of a script that fails after adding it", func() {
		recorder.Fallback("powershell.exe", sdktest.Response{ExitCode: 1})
		userPath("", bin)
		Expect(install("user")).NotTo(Succeed())
		Expect(recorded()).To(Equal(bin + "\n"))
	})

	It("installs without a record when the PATH can't be read", func() {
		readErr = errors.New("access denied")
		userPath("", bin)
		Expect(install("user")).To(Succeed())
		Expect(record()).NotTo(BeAnExistingFile())
	})

	It("installs when the record can't be written", func() {
		Expect(os.WriteFile(filepath.Dir(record()), nil, 0o600)).To(Succeed())
		userPath("", bin)
		Expect(install("user")).To(Succeed())
	})

	It("doesn't record an entry the user added while the script was downloading", func() {
		original := sdk.NewCommandContext
		DeferCleanup(func() { sdk.NewCommandContext = original })
		userPath(other, bin+";"+other)
		sdk.NewCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
			if name == "curl" {
				userPath(bin+";"+other, bin+";"+other)
			}
			return original(ctx, name, args...)
		}
		Expect(install("user")).To(Succeed())
		Expect(record()).NotTo(BeAnExistingFile())
	})

	It("doesn't read the PATH for scripts outside the user scope", func() {
		userPath("", bin)
		_ = install("system")
		Expect(read).To(BeZero())
	})
})
