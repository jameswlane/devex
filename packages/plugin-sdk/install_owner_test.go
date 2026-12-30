package sdk

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Elevated plugin download ownership", func() {
	BeforeEach(func() {
		if runtime.GOOS == "windows" {
			Skip("requires Unix ownership and chown")
		}
	})
	It("assigns the intended owner to directories, downloaded executables and records", func() {
		home := GinkgoT().TempDir()
		dir := PathsForHome(home).Plugins()
		payload := []byte("\x7fELF" + strings.Repeat("\x00", 64))
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(payload) }))
		DeferCleanup(server.Close)
		d := NewDownloader(server.URL, dir)
		d.SetSilent(true)
		Expect(d.SetInstallOwner(UserIdentity{Username: "alice", UID: fmt.Sprint(os.Getuid()), GID: fmt.Sprint(os.Getgid()), HomeDir: home})).To(Succeed())
		var owned []string
		d.chown = func(path string, uid, gid int) error {
			Expect(uid).To(Equal(os.Getuid()))
			Expect(gid).To(Equal(os.Getgid()))
			Expect(path).NotTo(HavePrefix("/root/"))
			owned = append(owned, path)
			return nil
		}
		Expect(d.PrepareInstallDirectory()).To(Succeed())
		Expect(d.downloadAndVerifyPlugin(context.Background(), "example", "1", PlatformBinary{URL: server.URL, Checksum: fmt.Sprintf("%x", sha256.Sum256(payload)), Size: int64(len(payload))})).To(Succeed())
		Expect(owned).To(ContainElements(filepath.Join(home, ".local"), dir, installRecordPath(dir, "example")))
		binaryOwned := false
		for _, path := range owned {
			if strings.Contains(filepath.Base(path), "-bin-") {
				binaryOwned = true
			}
		}
		Expect(binaryOwned).To(BeTrue())
		Expect(filepath.Join(dir, "devex-plugin-example")).To(BeAnExistingFile())
		d.cacheRegistry(&PluginRegistry{})
		Expect(owned).To(ContainElements(filepath.Join(PathsForHome(home).Cache, "plugins"), filepath.Join(PathsForHome(home).Cache, "plugins", "registry.json")))
	})
	It("keeps elevated storage in the invoking user's plugin folders", func() {
		home := GinkgoT().TempDir()
		paths := PathsForHome(home)
		owner := UserIdentity{UID: "1000", GID: "1000", HomeDir: home}
		for _, dir := range []string{paths.Plugins(), paths.PluginPreviews()} {
			Expect(NewDownloader("http://unused.invalid", dir).SetInstallOwner(owner)).To(Succeed())
		}
		elsewhere := PathsForHome(GinkgoT().TempDir())
		for _, dir := range []string{paths.Cache, filepath.Dir(paths.PluginPreviews()), home, elsewhere.Plugins(), elsewhere.PluginPreviews()} {
			Expect(NewDownloader("http://unused.invalid", dir).SetInstallOwner(owner)).To(MatchError(ContainSubstring("elevated plugin storage")), dir)
		}
	})
	It("fails a download when ownership cannot be assigned", func() {
		home := GinkgoT().TempDir()
		d := NewDownloader("http://unused.invalid", PathsForHome(home).Plugins())
		Expect(d.SetInstallOwner(UserIdentity{UID: "1000", GID: "1000", HomeDir: home})).To(Succeed())
		d.chown = func(string, int, int) error { return os.ErrPermission }
		Expect(d.PrepareInstallDirectory()).To(MatchError(ContainSubstring("set plugin owner")))
	})
	It("opens elevated storage when HOME passes through a symlink while refusing symlinks below HOME", func() {
		real := GinkgoT().TempDir()
		linked := filepath.Join(GinkgoT().TempDir(), "home")
		Expect(os.Symlink(real, linked)).To(Succeed())
		home := filepath.Join(linked, "user")
		Expect(os.MkdirAll(home, 0755)).To(Succeed())

		pluginDir := PathsForHome(home).Plugins()
		d := NewDownloader("http://unused.invalid", pluginDir)
		Expect(d.SetInstallOwner(UserIdentity{Username: "alice", UID: fmt.Sprint(os.Getuid()), GID: fmt.Sprint(os.Getgid()), HomeDir: home})).To(Succeed())
		d.chown = func(string, int, int) error { return nil }

		root, err := d.openInstallStorage(false)
		Expect(err).NotTo(HaveOccurred())
		Expect(root.Close()).To(Succeed())
		Expect(pluginDir).To(BeADirectory())

		outside := GinkgoT().TempDir()
		Expect(os.Remove(pluginDir)).To(Succeed())
		Expect(os.Symlink(outside, pluginDir)).To(Succeed())
		_, err = d.openInstallStorage(false)
		Expect(err).To(MatchError(ContainSubstring("symlinked plugin storage directory")))
	})
})
