package testhelper

import (
	"os"
	"path/filepath"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Profile isolation", func() {
	It("reports DevEx files under every profile root, even with tool names in their paths", func() {
		root := GinkgoT().TempDir()
		keys := []string{
			"HOME", "USERPROFILE", "APPDATA", "LOCALAPPDATA",
			"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME",
			"DEVEX_CONFIG_DIR", "DEVEX_DATA_DIR", "DEVEX_STATE_DIR", "DEVEX_CACHE_DIR",
		}
		files := make([]string, 0, len(keys))
		for _, key := range keys {
			path := key + "/devex/go/mise/Microsoft/state.db"
			file := filepath.Join(root, path)
			Expect(os.MkdirAll(filepath.Dir(file), 0o700)).To(Succeed())
			Expect(os.WriteFile(file, nil, 0o600)).To(Succeed())
			files = append(files, path)
		}
		writes, err := profileWrites(root)
		Expect(err).NotTo(HaveOccurred())
		Expect(writes).To(ContainElements(files))
	})

	It("ignores only tool directories at their profile locations and their empty parents", func() {
		root := GinkgoT().TempDir()
		for _, dir := range []string{
			"XDG_CONFIG_HOME/go", "HOME/.config/go", "HOME/Library/Application Support/go", "APPDATA/go",
			"XDG_CONFIG_HOME/mise", "XDG_DATA_HOME/mise", "XDG_STATE_HOME/mise", "XDG_CACHE_HOME/mise",
			"APPDATA/Microsoft", "LOCALAPPDATA/Microsoft",
		} {
			path := filepath.Join(root, dir)
			Expect(os.MkdirAll(path, 0o700)).To(Succeed())
			Expect(os.WriteFile(filepath.Join(path, "cache"), nil, 0o600)).To(Succeed())
		}
		Expect(os.MkdirAll(filepath.Join(root, "HOME", ".cache"), 0o700)).To(Succeed())
		writes, err := profileWrites(root)
		Expect(err).NotTo(HaveOccurred())
		Expect(writes).To(BeEmpty())
	})

	It("resolves all SDK directories under the spec home despite inherited overrides", func() {
		home := GinkgoT().TempDir()
		host := GinkgoT().TempDir()
		for _, key := range []string{"CONFIG", "DATA", "STATE", "CACHE"} {
			GinkgoT().Setenv("XDG_"+key+"_HOME", host)
			GinkgoT().Setenv("DEVEX_"+key+"_DIR", host)
		}
		SetProfileEnv(GinkgoT(), home)
		resolved, err := os.UserHomeDir()
		Expect(err).NotTo(HaveOccurred())
		Expect(resolved).To(Equal(home))
		dirs := sdk.PathsForHome(resolved)
		for _, dir := range []string{dirs.Config, dirs.Data, dirs.State, dirs.Cache} {
			Expect(dir).To(HavePrefix(home + string(filepath.Separator)))
		}
	})
})

var _ = Describe("ClearTemplateInputs", func() {
	It("unsets empty and nonempty answers for one spec and restores them afterwards", func() {
		GinkgoT().Setenv("DEVEX_INPUT_FIRST", "inherited")
		GinkgoT().Setenv("DEVEX_INPUT_SECOND", "")
		GinkgoT().Setenv("DEVEX_INPUTS", "unrelated")
		DeferCleanup(func() {
			Expect(os.Getenv("DEVEX_INPUT_FIRST")).To(Equal("inherited"))
			value, ok := os.LookupEnv("DEVEX_INPUT_SECOND")
			Expect(ok).To(BeTrue())
			Expect(value).To(BeEmpty())
		})

		ClearTemplateInputs(GinkgoT())
		for _, key := range []string{"DEVEX_INPUT_FIRST", "DEVEX_INPUT_SECOND"} {
			_, ok := os.LookupEnv(key)
			Expect(ok).To(BeFalse())
		}
		Expect(os.Getenv("DEVEX_INPUTS")).To(Equal("unrelated"))
	})
})
