package channels_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"runtime"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"
	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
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
	save := func() error { return channels.SaveChoices(home, path, nil, selected, channels.ChoiceUpdate{}) }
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
	It("updates every spelling, so none overrides the choice", func() {
		Expect(os.WriteFile(path, []byte("channels:\n  search-bin: apt\n  Text Search: apt\n"), 0o600)).To(Succeed())
		Expect(save()).To(Succeed())
		Expect(read()).To(Equal("channels:\n  search-bin: snap\n  Text Search: snap\n"))
	})
	DescribeTable("keeps entries that come from an anchor and leaves the anchor alone", func(data string) {
		Expect(os.WriteFile(path, []byte(data), 0o600)).To(Succeed())
		Expect(save()).To(Succeed())
		var doc struct {
			Base struct {
				Channels map[string]string
			}
			Channels map[string]string
		}
		Expect(yaml.Unmarshal([]byte(read()), &doc)).To(Succeed())
		Expect(doc.Channels).To(Equal(map[string]string{"other": "apt", appName: "snap"}))
		Expect(doc.Base.Channels).To(Equal(map[string]string{"other": "apt", appName: "apt"}))
	},
		Entry("alias", "base: {channels: &ch {other: apt, Text Search: apt}}\nchannels: *ch\n"),
		Entry("merge key", "base: &b {channels: {other: apt, Text Search: apt}}\n<<: *b\n"),
		Entry("list of merged mappings", "base: &b {channels: {other: apt, Text Search: apt}}\n<<: [{verbose: true}, *b]\n"))
	DescribeTable("changes nothing that shares an anchor with the entry", func(data, want string) {
		Expect(os.WriteFile(path, []byte(data), 0o600)).To(Succeed())
		Expect(save()).To(Succeed())
		Expect(read()).To(MatchYAML(want))
	},
		Entry("its value", "channels: {Text Search: &c apt, other: *c}\n", "channels: {Text Search: snap, other: apt}"),
		Entry("all channels", "channels: &all {Text Search: apt}\ncopy: *all\n", "channels: {Text Search: snap}\ncopy: {Text Search: apt}"))
	DescribeTable("saves in the config file in use only when DevEx can write it", func(file string, used bool) {
		DeferCleanup(viper.Reset)
		if file != "" {
			viper.SetConfigFile(filepath.Join(home, file))
		}
		saved, readNext := channels.ChoicesPath(home)
		Expect(readNext).To(Equal(used))
		if file == "" || !used {
			Expect(saved).To(Equal(channels.UserConfigPath(home)))
			return
		}
		Expect(saved).To(Equal(filepath.Join(home, file)))
	}, Entry("none in use", "", true), Entry("yaml", "a.yaml", true), Entry("yml", "a.YML", true), Entry("json", "a.json", false), Entry("toml", "a.toml", false))
	It("writes the stack and the channels in one step or not at all", func() {
		stack := channels.Stack{Default: []string{"snap"}}
		Expect(channels.SaveChoices(home, path, &stack, selected, channels.ChoiceUpdate{})).To(Succeed())
		Expect(read()).To(MatchYAML("stack: {default: [snap]}\nchannels: {Text Search: snap}"))
		Expect(os.WriteFile(path, []byte("channels: broken\n"), 0o600)).To(Succeed())
		Expect(channels.SaveChoices(home, path, &stack, selected, channels.ChoiceUpdate{})).NotTo(Succeed())
		Expect(read()).To(Equal("channels: broken\n"))
	})
	DescribeTable("refuses invalid input without replacing it", func(input string) {
		Expect(os.WriteFile(path, []byte(input), 0o600)).To(Succeed())
		Expect(save()).To(HaveOccurred())
		Expect(read()).To(Equal(input))
	}, Entry("scalar", "channels: broken\n"), Entry("sequence", "channels: [apt]\n"), Entry("duplicate keys", "foo: 1\nfoo: 2\n"), Entry("extra document", "a: b\n---\nc: d\n"))
	It("refuses to save a channel that the application does not offer (#1752)", func() {
		selected[0].SelectedOptionID = "missing"
		Expect(save()).To(HaveOccurred())
		Expect(path).NotTo(BeAnExistingFile())
	})
	It("rejects a selected channel with an unknown provider (#1752)", func() {
		selected[0].Install[1].ID = "snap"
		selected[0].Install[1].Provider = "bogus"
		Expect(save()).To(MatchError(ContainSubstring(`unknown provider "bogus"`)))
		Expect(path).NotTo(BeAnExistingFile())
	})
	It("validates only changed stack roles with a partial provider index (#1752)", func() {
		apt, _ := providers.Lookup("apt")
		DeferCleanup(providers.PinForTesting(apt))
		Expect(os.WriteFile(path, []byte("stack: {runtimes: mise}\n"), 0o600)).To(Succeed())
		stack := channels.Stack{Roles: map[string]string{"runtimes": "mise", "system-packages": "apt"}}
		Expect(channels.SaveChoices(home, path, &stack, nil, channels.ChoiceUpdate{})).To(Succeed())
		Expect(read()).To(MatchYAML("stack: {runtimes: mise, system-packages: apt}"))
		stack.Roles["runtimes"] = "bogus"
		Expect(channels.SaveChoices(home, path, &stack, nil, channels.ChoiceUpdate{})).To(MatchError(ContainSubstring("stack.runtimes")))
		Expect(read()).To(MatchYAML("stack: {runtimes: mise, system-packages: apt}"))
	})
	It("refuses to save an unknown backend (#1752)", func() {
		update := channels.ChoiceUpdate{Backends: []types.CrossPlatformApp{{Name: "Docker", Backend: "invalid"}}}
		Expect(channels.SaveChoices(home, path, nil, nil, update)).To(HaveOccurred())
		Expect(path).NotTo(BeAnExistingFile())
	})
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
		// Windows reads the identity of a file when it is first compared, which
		// must happen before the file is replaced.
		Expect(os.SameFile(before, before)).To(BeTrue())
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
		// The backup copy and the new file.
		Expect(owners).To(Equal([][2]int{{1000, 1001}, {1000, 1001}}))
	})
})
