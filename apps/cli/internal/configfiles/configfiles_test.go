package configfiles_test

import (
	"crypto/sha256"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/jameswlane/devex/apps/cli/internal/configfiles"
	"github.com/jameswlane/devex/apps/cli/internal/homeowner"
	"github.com/jameswlane/devex/apps/cli/internal/state/records"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestConfigFiles(t *testing.T) { RegisterFailHandler(Fail); RunSpecs(t, "Config files suite") }

var _ = Describe("Config file plans", func() {

	read := func(home, name string) string {
		GinkgoHelper()
		data, err := fs.ReadFile(os.DirFS(home), name)
		Expect(err).NotTo(HaveOccurred())
		return string(data)
	}

	DescribeTable("puts an original back that an interrupted copy only moved to its backup", func(ctx SpecContext, uninstall bool) {
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		dest := filepath.Join(home, "dest")
		backup := dest + ".20261231T000000.000000000.devex-bak"
		Expect(os.WriteFile(filepath.Join(home, "source"), []byte("new"), 0600)).To(Succeed())
		Expect(os.WriteFile(backup, []byte("mine"), 0600)).To(Succeed())
		pending := configfiles.File{Destination: dest, Backup: backup, SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte("new")))}
		Expect(records.Save(home, records.Dir(home, "config-files"), "moved", map[string]any{"files": nil, "pending": pending})).To(Succeed())
		if !uninstall {
			mappings := []types.ConfigFile{{Source: filepath.Join(home, "source"), Destination: dest}}
			pass := func(dryRun bool) (actions []string) {
				r := configfiles.ApplyWithOptions(ctx, "moved", mappings, dryRun, func(line string) {
					action, _, _ := strings.Cut(line, " "+dest)
					actions = append(actions, action)
				}, configfiles.Options{Update: &configfiles.Update{}})
				Expect(r.Warnings).To(BeEmpty())
				return actions
			}
			plan := pass(true)
			Expect(dest).NotTo(BeAnExistingFile())
			Expect(plan).To(HaveLen(2))
			Expect(pass(false)).To(HaveLen(2))
			Expect(read(home, "dest")).To(Equal("new"))
			Expect(backup).NotTo(BeAnExistingFile())
		}
		Expect(configfiles.Cleanup("moved", false, nil)).To(Succeed())
		Expect(read(home, "dest")).To(Equal("mine"))
	}, Entry("on the next run", false), Entry("on uninstall", true))

	It("puts the original back when the copy can't take its place", func(ctx SpecContext) {
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		dest := filepath.Join(home, "dest")
		Expect(os.WriteFile(filepath.Join(home, "source"), []byte("new"), 0600)).To(Succeed())
		Expect(os.WriteFile(dest, []byte("mine"), 0600)).To(Succeed())
		mappings := []types.ConfigFile{{Source: filepath.Join(home, "source"), Destination: dest}}

		restore := configfiles.FailReplaceForTesting(false)
		r := configfiles.Apply(ctx, "failed", mappings, false, nil)
		restore()
		Expect(r.Warnings).To(ConsistOf(ContainSubstring("replace destination")))
		Expect(read(home, "dest")).To(Equal("mine"))
		Expect(filepath.Glob(dest + ".*")).To(BeEmpty())

		// The original can't go back either, so its backup stays on record.
		restore = configfiles.FailReplaceForTesting(true)
		configfiles.Apply(ctx, "failed", mappings, false, nil)
		restore()
		Expect(os.RemoveAll(dest)).To(Succeed())
		Expect(configfiles.Cleanup("failed", false, nil)).To(Succeed())
		Expect(read(home, "dest")).To(Equal("mine"))
	})

	It("keeps an edit saved while DevEx replaces its copy", func(ctx SpecContext) {
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		source, dest := filepath.Join(home, "source"), filepath.Join(home, "dest")
		write := func(path, data string) { GinkgoHelper(); Expect(os.WriteFile(path, []byte(data), 0600)).To(Succeed()) }
		mappings := []types.ConfigFile{{Source: source, Destination: dest}}
		write(source, "old")
		configfiles.Apply(ctx, "race", mappings, false, nil)
		write(source, "new")
		update := configfiles.Update{Previous: mappings}
		configfiles.ApplyWithOptions(ctx, "race", mappings, false, func(line string) {
			if strings.HasPrefix(line, "Update ") {
				write(dest, "edited")
			}
		}, configfiles.Options{Update: &update})
		Expect(update.Err).To(MatchError(ContainSubstring("the file changed while DevEx was replacing it")))
		Expect(read(home, "dest")).To(Equal("edited"))
		var lines []string
		update = configfiles.Update{Previous: mappings}
		configfiles.ApplyWithOptions(ctx, "race", mappings, false, func(line string) { lines = append(lines, line) }, configfiles.Options{Update: &update})
		Expect(update.Err).NotTo(HaveOccurred())
		Expect(lines).To(ConsistOf(ContainSubstring("Keep " + dest)))
		Expect(read(home, "dest")).To(Equal("edited"))
	})

	DescribeTable("recovers interrupted copies", func(ctx SpecContext, existing, edited bool) {
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		source, dest := filepath.Join(home, "source"), filepath.Join(home, "dest")
		write := func(path, data string) { GinkgoHelper(); Expect(os.WriteFile(path, []byte(data), 0600)).To(Succeed()) }
		write(dest, "mine")
		mappings := []types.ConfigFile{{Source: source, Destination: dest}}
		var prior configfiles.Result
		backup := dest + ".20261231T000000.000000000.devex-bak"
		if existing {
			write(source, "old")
			prior = configfiles.Apply(ctx, "recover", mappings, false, nil)
			backup = prior.Files[0].Backup
		} else {
			Expect(os.Rename(dest, backup)).To(Succeed())
		}
		// Simulate interruption after the destination rename and before the final save.
		write(source, "new")
		write(dest, "new")
		pending := configfiles.File{Destination: dest, Backup: backup, SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte("new")))}
		Expect(records.Save(home, records.Dir(home, "config-files"), "recover", map[string]any{"files": prior.Files, "pending": pending})).To(Succeed())
		if edited {
			write(dest, "edited")
		}
		update := &configfiles.Update{}
		r := configfiles.ApplyWithOptions(ctx, "recover", mappings, false, nil, configfiles.Options{Update: update})
		Expect(r.Warnings).To(BeEmpty())
		Expect(r.Files).To(ContainElement(pending))
		var saved map[string]any
		_, err := records.Load(home, records.Dir(home, "config-files"), "recover", &saved)
		Expect(err).NotTo(HaveOccurred())
		Expect(saved).NotTo(HaveKey("pending"))
		Expect(configfiles.Cleanup("recover", false, nil)).To(Succeed())
		if edited {
			Expect(read(home, "dest")).To(Equal("edited"))
			Expect(read(home, filepath.Base(backup))).To(Equal("mine"))
			return
		}
		Expect(read(home, "dest")).To(Equal("mine"))
	}, Entry("existing", true, false), Entry("new", false, false), Entry("edited before retry", false, true))

	It("puts the original back after a reinstall over a deleted copy", func(ctx SpecContext) {
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		source, dest := filepath.Join(home, "source"), filepath.Join(home, "dest")
		Expect(os.WriteFile(source, []byte("copy"), 0600)).To(Succeed())
		Expect(os.WriteFile(dest, []byte("mine"), 0600)).To(Succeed())
		mappings := []types.ConfigFile{{Source: source, Destination: dest}}
		Expect(configfiles.Apply(ctx, "deleted", mappings, false, nil).Warnings).To(BeEmpty())
		Expect(os.Remove(dest)).To(Succeed())
		var lines []string
		Expect(configfiles.Apply(ctx, "deleted", mappings, false, func(line string) { lines = append(lines, line) }).Warnings).To(BeEmpty())
		Expect(lines).To(ConsistOf(HavePrefix("Copy ")))
		Expect(configfiles.Cleanup("deleted", false, nil)).To(Succeed())
		Expect(read(home, "dest")).To(Equal("mine"))
	})

	It("previews copy, backup and parent creation without changing any files", func(ctx SpecContext) {
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		source, dest := filepath.Join(home, "source"), filepath.Join(home, "destination")
		Expect(os.WriteFile(source, []byte("new"), 0600)).To(Succeed())
		Expect(os.WriteFile(dest, []byte("old"), 0600)).To(Succeed())
		var plan []string
		result := configfiles.Apply(ctx, "preview", []types.ConfigFile{{Source: "$HOME/source", Destination: "~/destination"}, {Source: source, Destination: filepath.Join(home, "new", "config")}}, true, func(line string) { plan = append(plan, line) })
		Expect(result.Warnings).To(BeEmpty())
		Expect(strings.Join(plan, "\n")).To(And(ContainSubstring("Copy "), ContainSubstring("Back up "), ContainSubstring(".devex-bak"), ContainSubstring("create parent directories")))
		data, err := os.ReadFile(dest)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).To(Equal("old"))
		files, err := os.ReadDir(home)
		Expect(err).NotTo(HaveOccurred())
		Expect(files).To(HaveLen(2))
	})
	It("tries every file and reports each failure", func(ctx SpecContext) {
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		mappings := []types.ConfigFile{
			{Source: filepath.Join(home, "first.json"), Destination: filepath.Join(home, "one")},
			{Source: filepath.Join(home, "second.json"), Destination: filepath.Join(home, "two")},
		}

		Expect(configfiles.Apply(ctx, "failures", mappings, false, nil).Warnings).To(ConsistOf(ContainSubstring("first.json"), ContainSubstring("second.json")))
	})
	It("expands the documented variable syntaxes and rejects unknown variables", func() {
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv("CONFIG_TEST", home)
		for _, path := range []string{"~/config", "$HOME/config", "${CONFIG_TEST}/config", "%CONFIG_TEST%/config"} {
			expanded, err := configfiles.Expand(path)
			Expect(err).NotTo(HaveOccurred())
			Expect(expanded).To(Equal(filepath.Join(home, "config")))
		}
		_, err := configfiles.Expand("$UNSET_CONFIG_TEST/config")
		Expect(err).To(MatchError(ContainSubstring("unset environment variable")))

		// Without sudo, $HOME is the environment variable, whatever ~ means.
		GinkgoT().Setenv("HOME", "")
		_, err = configfiles.Expand("$HOME/config")
		Expect(err).To(MatchError(ContainSubstring("unset environment variable HOME")))
	})

	It("gives $HOME and ~ the same meaning for root with another HOME", func() {
		if runtime.GOOS == "windows" {
			Skip("Unix root does not apply on Windows")
		}
		rootHome := GinkgoT().TempDir()
		GinkgoT().Setenv("HOME", GinkgoT().TempDir())
		DeferCleanup(testhelper.FakeSudo(rootHome, rootHome, "root", 0, 0))
		for _, path := range []string{"~/config", "$HOME/config", "${HOME}/config", "%HOME%/config"} {
			Expect(configfiles.Expand(path)).To(Equal(filepath.Join(rootHome, "config")))
		}
	})

	Describe("conditional Neovim configuration", func() {
		var home, source, destination string
		var mappings []types.ConfigFile

		BeforeEach(func() {
			home = GinkgoT().TempDir()
			testhelper.SetProfileEnv(GinkgoT(), home)
			source = filepath.Join(home, "source.lua")
			destination = filepath.Join(home, ".config", "nvim", "lazyvim.json")
			Expect(os.WriteFile(source, []byte("managed"), 0600)).To(Succeed())
			mappings = []types.ConfigFile{{
				Source:      source,
				Destination: destination,
				RequiresAny: []string{
					"~/.config/nvim/lua/config/lazy.lua",
					"~/.config/nvim/lazy-lock.json",
				},
			}}
		})

		It("writes nothing when no Neovim configuration exists", func(ctx SpecContext) {
			var plan []string
			result := configfiles.Apply(ctx, "Neovim", mappings, false, func(line string) { plan = append(plan, line) })

			Expect(result.Warnings).To(BeEmpty())
			Expect(destination).NotTo(BeAnExistingFile())
			Expect(filepath.Join(home, ".config")).NotTo(BeADirectory())
			Expect(filepath.Join(home, ".local", "state", "devex")).NotTo(BeADirectory())
			Expect(strings.Join(plan, "\n")).To(ContainSubstring("Skip"))
		})

		DescribeTable("accepts either lazy.nvim marker",
			func(ctx SpecContext, marker string) {
				markerPath := filepath.Join(home, ".config", "nvim", filepath.FromSlash(marker))
				Expect(os.MkdirAll(filepath.Dir(markerPath), 0700)).To(Succeed())
				Expect(os.WriteFile(markerPath, []byte("user config"), 0600)).To(Succeed())

				first := configfiles.Apply(ctx, "Neovim", mappings, false, nil)
				Expect(first.Warnings).To(BeEmpty())
				Expect(destination).To(BeAnExistingFile())
				Expect(first.Files[0].Backup).To(BeEmpty())
				Expect(os.WriteFile(markerPath, []byte("user config"), 0600)).To(Succeed())

				second := configfiles.Apply(ctx, "Neovim", mappings, false, nil)
				Expect(second.Warnings).To(BeEmpty())
				Expect(second.Files[0].Backup).To(BeEmpty())
				data, err := os.ReadFile(markerPath)
				Expect(err).NotTo(HaveOccurred())
				Expect(string(data)).To(Equal("user config"))
				matches, err := filepath.Glob(destination + ".*.devex-bak")
				Expect(err).NotTo(HaveOccurred())
				Expect(matches).To(BeEmpty())
			},
			Entry("LazyVim bootstrap", "lua/config/lazy.lua"),
			Entry("lazy.nvim lockfile", "lazy-lock.json"),
		)

		It("backs up a user-modified destination before replacing it", func(ctx SpecContext) {
			marker := filepath.Join(home, ".config", "nvim", "lazy-lock.json")
			Expect(os.MkdirAll(filepath.Dir(marker), 0700)).To(Succeed())
			Expect(os.WriteFile(marker, []byte("{}"), 0600)).To(Succeed())
			configfiles.Apply(ctx, "Neovim", mappings, false, nil)
			Expect(os.WriteFile(destination, []byte("user edit"), 0600)).To(Succeed())

			result := configfiles.Apply(ctx, "Neovim", mappings, false, nil)

			Expect(result.Warnings).To(BeEmpty())
			backup := result.Files[0].Backup
			Expect(backup).To(HaveSuffix(".devex-bak"))
			data, err := os.ReadFile(backup)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(data)).To(Equal("user edit"))
			data, err = os.ReadFile(destination)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(data)).To(Equal("managed"))
		})
	})

	Describe("when elevated under sudo (#1361)", func() {
		It("does not expand an XDG folder to root's", func() {
			if runtime.GOOS == "windows" {
				Skip("Unix sudo elevation does not apply on Windows")
			}
			rootHome, aliceHome, chosen := GinkgoT().TempDir(), GinkgoT().TempDir(), GinkgoT().TempDir()
			testhelper.SetProfileEnv(GinkgoT(), rootHome)
			DeferCleanup(testhelper.FakeSudo(rootHome, aliceHome, "alice", os.Geteuid()+100, os.Getegid()+100))
			GinkgoT().Setenv("XDG_CONFIG_HOME", filepath.Join(rootHome, ".config"))
			GinkgoT().Setenv("XDG_DATA_HOME", chosen)

			_, err := configfiles.Expand("$XDG_CONFIG_HOME/app.conf")
			Expect(err).To(MatchError(ContainSubstring("unset environment variable XDG_CONFIG_HOME")))
			Expect(configfiles.Expand("$XDG_DATA_HOME/app.conf")).To(Equal(filepath.Join(chosen, "app.conf")))
		})

		It("expands ~ and $HOME to the invoking user, writes and hands over files there, and leaves root's home untouched", func(ctx SpecContext) {
			if runtime.GOOS == "windows" {
				Skip("Unix sudo elevation does not apply on Windows")
			}
			rootHome := GinkgoT().TempDir()
			aliceHome := GinkgoT().TempDir()
			testhelper.SetProfileEnv(GinkgoT(), rootHome)

			targetUID := os.Geteuid() + 100
			targetGID := os.Getegid() + 100
			DeferCleanup(testhelper.FakeSudo(rootHome, aliceHome, "alice", targetUID, targetGID))

			var chowned []string
			DeferCleanup(homeowner.SetChownForTest(func(file *os.File, path string, uid, gid int) error {
				Expect(file).NotTo(BeNil())
				Expect(uid).To(Equal(targetUID))
				Expect(gid).To(Equal(targetGID))
				chowned = append(chowned, path)
				return nil
			}))

			for _, expr := range []string{"~/app.conf", "$HOME/app.conf", "${HOME}/app.conf", "%HOME%/app.conf"} {
				expanded, err := configfiles.Expand(expr)
				Expect(err).NotTo(HaveOccurred())
				Expect(expanded).To(Equal(filepath.Join(aliceHome, "app.conf")))
			}

			// Pre-existing directory in alice's home must not be chowned by MkdirAllIn.
			preexisting := filepath.Join(aliceHome, ".config")
			Expect(os.Mkdir(preexisting, 0o700)).To(Succeed())

			srcDir := GinkgoT().TempDir()
			src1 := filepath.Join(srcDir, "one.conf")
			src2 := filepath.Join(srcDir, "two.conf")
			Expect(os.WriteFile(src1, []byte("v1\n"), 0o600)).To(Succeed())
			Expect(os.WriteFile(src2, []byte("v2\n"), 0o600)).To(Succeed())

			mappings := []types.ConfigFile{
				{Source: src1, Destination: "~/.config/cfprobe/app.conf"},
				{Source: src2, Destination: "$HOME/.config/cfprobe/other.conf"},
			}
			result := configfiles.Apply(ctx, "cf", mappings, false, nil)
			Expect(result.Warnings).To(BeEmpty())
			Expect(result.Files).To(HaveLen(2))

			dest1 := filepath.Join(aliceHome, ".config", "cfprobe", "app.conf")
			dest2 := filepath.Join(aliceHome, ".config", "cfprobe", "other.conf")
			Expect(os.ReadFile(dest1)).To(Equal([]byte("v1\n")))
			Expect(os.ReadFile(dest2)).To(Equal([]byte("v2\n")))
			Expect(os.ReadDir(rootHome)).To(BeEmpty())

			Expect(chowned).To(ContainElement(filepath.Join(aliceHome, ".config", "cfprobe")))
			Expect(chowned).NotTo(ContainElement(preexisting))
			Expect(chowned).To(ContainElement(HavePrefix(dest1 + ".")))
			Expect(chowned).To(ContainElement(HavePrefix(dest2 + ".")))
			Expect(chowned).To(ContainElement(HavePrefix(filepath.Join(aliceHome, ".local", "state", "devex", "config-files"))))

			// Update DevEx's own copy (replaceFile path) and confirm chown + root untouched.
			chowned = nil
			Expect(os.WriteFile(src1, []byte("v1-updated\n"), 0o600)).To(Succeed())
			updated := configfiles.ApplyWithOptions(ctx, "cf", mappings[:1], false, nil, configfiles.Options{Update: &configfiles.Update{Previous: mappings}})
			Expect(updated.Warnings).To(BeEmpty())
			Expect(os.ReadFile(dest1)).To(Equal([]byte("v1-updated\n")))
			Expect(chowned).To(ContainElement(HavePrefix(dest1 + ".")))
			Expect(os.ReadDir(rootHome)).To(BeEmpty())

			// ReadResult, CopyState, and Revert act on alice's home.
			stored, err := configfiles.ReadResult("cf")
			Expect(err).NotTo(HaveOccurred())
			Expect(stored.Files).To(HaveLen(2))
			state, err := configfiles.CopyState(stored.Files[0])
			Expect(err).NotTo(HaveOccurred())
			Expect(state).To(Equal("unchanged"))
			Expect(configfiles.Revert("cf", false, nil)).To(Succeed())
			Expect(dest1).NotTo(BeAnExistingFile())
			Expect(dest2).NotTo(BeAnExistingFile())
			Expect(os.ReadDir(rootHome)).To(BeEmpty())
		})
	})
})
