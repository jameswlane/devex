package commands

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	winreg "golang.org/x/sys/windows/registry"
	"gopkg.in/yaml.v3"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"

	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// These specs run the shipped uninstall command in Windows PowerShell, with
// only its registry key replaced, so the account's own PATH is never touched.
var _ = Describe("Removing mise's folder from the user PATH (#970)", Serial, func() {
	const others = `%USERPROFILE%\go\bin;C:\Tools`
	var home, bin, record, keyName, command string

	savePath := func(value string) {
		key, _, err := winreg.CreateKey(winreg.CURRENT_USER, keyName, winreg.ALL_ACCESS)
		Expect(err).NotTo(HaveOccurred())
		defer key.Close()
		Expect(key.SetExpandStringValue("Path", value)).To(Succeed())
	}
	savedPath := func() string {
		key, err := winreg.OpenKey(winreg.CURRENT_USER, keyName, winreg.QUERY_VALUE)
		Expect(err).NotTo(HaveOccurred())
		defer key.Close()
		value, kind, err := key.GetStringValue("Path")
		Expect(err).NotTo(HaveOccurred())
		Expect(kind).To(Equal(uint32(winreg.EXPAND_SZ)))
		return value
	}
	uninstall := func() {
		GinkgoHelper()
		app := types.AppConfig{BaseConfig: types.BaseConfig{Name: "mise"}, InstallMethod: "curlpipe", InstallScope: "user", UninstallCommand: command}
		_, err := uninstallConfiguredApplication(context.Background(), app, nil, nil, false)
		Expect(err).NotTo(HaveOccurred())
		Expect(filepath.Join(bin, "mise.exe")).NotTo(BeAnExistingFile())
	}
	writeRecord := func(entry string) {
		Expect(os.MkdirAll(filepath.Dir(record), 0o750)).To(Succeed())
		Expect(os.WriteFile(record, []byte(entry+"\n"), 0o600)).To(Succeed())
	}

	BeforeEach(func() {
		// DevEx refuses user-scope removals in an elevated terminal, which CI has.
		original := sdk.NewPrivilegeResolver
		DeferCleanup(func() { sdk.NewPrivilegeResolver = original })
		sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
			resolver := original()
			resolver.Elevated = false
			return resolver
		}
		home = filepath.Join(GinkgoT().TempDir(), "[dev] é")
		testhelper.SetProfileEnv(GinkgoT(), home)
		// Windows PowerShell takes $HOME from these, not from USERPROFILE.
		GinkgoT().Setenv("HOMEDRIVE", filepath.VolumeName(home))
		GinkgoT().Setenv("HOMEPATH", strings.TrimPrefix(home, filepath.VolumeName(home)))
		state := filepath.Join(home, "state")
		GinkgoT().Setenv("DEVEX_STATE_DIR", state)
		bin = filepath.Join(home, ".local", "bin")
		record = filepath.Join(state, "user-path", "mise.txt")
		Expect(os.MkdirAll(bin, 0o750)).To(Succeed())
		for _, name := range []string{"mise.exe", "mise-shim.exe"} {
			Expect(os.WriteFile(filepath.Join(bin, name), nil, 0o600)).To(Succeed())
		}

		keyName = fmt.Sprintf(`Software\DevExTest-%d-%d`, os.Getpid(), time.Now().UnixNano())
		DeferCleanup(func() {
			if err := winreg.DeleteKey(winreg.CURRENT_USER, keyName); err != nil {
				Expect(err).To(MatchError(winreg.ErrNotExist))
			}
		})

		data, err := os.ReadFile(filepath.Join("..", "..", "config", "applications", "development", "mise.yaml"))
		Expect(err).NotTo(HaveOccurred())
		var app types.CrossPlatformApp
		Expect(yaml.Unmarshal(data, &app)).To(Succeed())
		DeferCleanup(types.PinCatalogOSForTesting("windows"))
		shipped := app.SelectedOption()
		Expect(shipped.Provider).To(Equal("curlpipe"))
		command = shipped.UninstallCommand()
		Expect(strings.Count(command, "OpenSubKey('Environment'")).To(Equal(1))
		command = strings.Replace(command, "OpenSubKey('Environment'", "OpenSubKey('"+keyName+"'", 1)
	})

	It("removes the entry the installer added once the folder is empty", func() {
		savePath(bin + ";" + others)
		writeRecord(bin)
		uninstall()
		Expect(savedPath()).To(Equal(others))
		Expect(record).NotTo(BeAnExistingFile())
	})

	It("keeps the entry while the folder holds anything else", func() {
		savePath(bin + ";" + others)
		writeRecord(bin)
		Expect(os.WriteFile(filepath.Join(bin, "uv.exe"), nil, 0o600)).To(Succeed())
		uninstall()
		Expect(savedPath()).To(Equal(bin + ";" + others))
		Expect(filepath.Join(bin, "uv.exe")).To(BeAnExistingFile())
	})

	It("keeps an entry the installer didn't add", func() {
		savePath(others + ";" + bin)
		uninstall()
		Expect(savedPath()).To(Equal(others + ";" + bin))

		Expect(os.WriteFile(filepath.Join(bin, "mise.exe"), nil, 0o600)).To(Succeed())
		writeRecord(`C:\Elsewhere`)
		uninstall()
		Expect(savedPath()).To(Equal(others + ";" + bin))
	})

	It("looks for the record where the plugin writes it when DEVEX_STATE_DIR isn't absolute", func() {
		GinkgoT().Setenv("DEVEX_STATE_DIR", "state")
		paths, err := sdk.ResolvePaths()
		Expect(err).NotTo(HaveOccurred())
		record = filepath.Join(paths.State, "user-path", "mise.txt")
		savePath(bin + ";" + others)
		writeRecord(bin)
		uninstall()
		Expect(savedPath()).To(Equal(others))
	})

	It("succeeds when the user has no PATH of their own", func() {
		writeRecord(bin)
		uninstall()
		Expect(record).NotTo(BeAnExistingFile())
	})
})
