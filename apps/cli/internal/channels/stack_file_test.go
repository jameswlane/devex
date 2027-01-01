package channels_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"runtime"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var _ = Describe("Saving dependency channels (#178)", func() {
	const appName = "Text Search"
	const filename = "settings.yaml"
	var home, path string
	var selected []types.CrossPlatformApp
	BeforeEach(func() {
		home = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		path = filepath.Join(home, filename)
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		selected = []types.CrossPlatformApp{{Name: appName, SelectedOptionID: "snap", Install: []types.InstallOption{
			{Provider: "apt", Config: types.ProviderConfig([]string{"search-bin"}, nil)},
			{Provider: "snap", Config: types.ProviderConfig([]string{"other-bin"}, nil)},
		}}}
	})
	save := func() error { return channels.SaveChannels(home, path, selected) }
	read := func() string {
		b, err := fs.ReadFile(os.DirFS(home), filename)
		Expect(err).NotTo(HaveOccurred())
		return string(b)
	}
	DescribeTable("retains comments and reuses the configured spelling", func(key string) {
		data := "# header\nstack: {default: [apt]}\nChannels: # choices\n  " + key + ": apt # keep\n  unrelated: brew\n"
		Expect(os.WriteFile(path, []byte(data), 0o600)).To(Succeed())
		Expect(save()).To(Succeed())
		result := read()
		Expect(result).To(SatisfyAll(ContainSubstring("# header"), ContainSubstring("# choices"), ContainSubstring("# keep")))
		var doc map[string]any
		Expect(yaml.Unmarshal([]byte(result), &doc)).To(Succeed())
		Expect(doc).To(HaveLen(2))
		Expect(doc["Channels"]).To(Equal(map[string]any{key: "snap", "unrelated": "brew"}))
		Expect(doc["stack"]).To(Equal(map[string]any{"default": []any{"apt"}}))
	}, Entry("name", "TEXT Search"), Entry("slug", "text-search"), Entry("default command", "Search-Bin"))
	It("adds the entry without re-indenting the rest of the file", func() {
		const data = "applications:\n  - name: one\n    install:\n      - {provider: apt, apt: {packages: [one]}}\nverbose: true\n"
		Expect(os.WriteFile(path, []byte(data), 0o600)).To(Succeed())
		Expect(save()).To(Succeed())
		Expect(read()).To(Equal(data + "channels:\n  Text Search: snap\n"))
	})
	DescribeTable("refuses invalid input without replacing it", func(input string) {
		Expect(os.WriteFile(path, []byte(input), 0o600)).To(Succeed())
		Expect(save()).To(HaveOccurred())
		Expect(read()).To(Equal(input))
	}, Entry("scalar", "channels: broken\n"), Entry("sequence", "channels: [apt]\n"), Entry("duplicate keys", "foo: 1\nfoo: 2\n"), Entry("extra document", "a: b\n---\nc: d\n"))
	It("treats null as empty", func() {
		Expect(os.WriteFile(path, []byte("channels: null # keep\n"), 0o600)).To(Succeed())
		Expect(save()).To(Succeed())
		Expect(read()).To(SatisfyAll(ContainSubstring("Text Search: snap"), ContainSubstring("# keep")))
	})
	It("creates private files and directories", func() {
		path = filepath.Join(home, "new", filename)
		Expect(save()).To(Succeed())
		info, err := os.Stat(path)
		Expect(err).NotTo(HaveOccurred())
		dir, err := os.Stat(filepath.Dir(path))
		Expect(err).NotTo(HaveOccurred())
		if runtime.GOOS != "windows" {
			Expect(info.Mode().Perm()).To(Equal(fs.FileMode(0o600)))
			Expect(dir.Mode().Perm() & 0o027).To(BeZero())
		}
	})
	It("replaces the target of a relative symlink and preserves its mode", func() {
		Expect(os.WriteFile(path, []byte("# header only\n"), 0o600)).To(Succeed())
		if runtime.GOOS != "windows" {
			Expect(os.Chmod(path, 0o400)).To(Succeed())
		}
		before, err := os.Stat(path)
		Expect(err).NotTo(HaveOccurred())
		path = filepath.Join(home, "link.yaml")
		Expect(testhelper.Symlink(filename, path)).To(Succeed())
		Expect(save()).To(Succeed())
		Expect(os.Readlink(path)).To(Equal(filename))
		after, err := os.Stat(path)
		Expect(err).NotTo(HaveOccurred())
		Expect(after.Mode()).To(Equal(before.Mode()))
		Expect(os.SameFile(before, after)).To(BeFalse())
		Expect(read()).To(SatisfyAll(ContainSubstring("# header only"), ContainSubstring(appName)))
	})
	It("keeps the owner of a file saved as another user, such as root under sudo", func() {
		Expect(os.WriteFile(path, []byte("verbose: true\n"), 0o600)).To(Succeed())
		var owners [][2]int
		DeferCleanup(channels.SetOwnerForTest(func(info os.FileInfo) (int, int, bool) {
			if info.Name() == filename {
				return 1000, 1001, true
			}
			return 0, 0, true
		}, func(_ *os.File, uid, gid int) error {
			owners = append(owners, [2]int{uid, gid})
			return nil
		}))
		Expect(save()).To(Succeed())
		Expect(owners).To(Equal([][2]int{{1000, 1001}}))
	})
})
