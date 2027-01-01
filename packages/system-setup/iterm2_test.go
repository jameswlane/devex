package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/user"
	"path/filepath"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"howett.net/plist"
)

var _ = Describe("iTerm2 profiles", func() {
	var (
		plugin   *SystemSetupPlugin
		adapter  *recordingPrivilegeAdapter
		home     string
		folder   string
		settings map[string]any // iTerm2's own settings
		readErr  error
	)

	BeforeEach(func() {
		testhost.SkipOnWindows(GinkgoT(), "the iTerm2 configuration uses POSIX paths")
		home = GinkgoT().TempDir()
		for _, key := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME", "DEVEX_CONFIG_DIR", "DEVEX_DATA_DIR", "DEVEX_STATE_DIR", "DEVEX_CACHE_DIR", "DEVEX_DRY_RUN"} {
			GinkgoT().Setenv(key, "")
		}
		folder = filepath.Join(home, "Library", "Application Support", "iTerm2", "DynamicProfiles")
		settings = map[string]any{"New Bookmarks": []any{map[string]any{"Name": "Mine", "Guid": "MINE-1"}}}
		readErr = nil
		plugin = NewSystemSetupPlugin()
		plugin.goos = "darwin"
		plugin.commandOutput = func(_ context.Context, name string, args ...string) ([]byte, error) {
			Expect(append([]string{name}, args...)).To(Equal([]string{"defaults", "export", "com.googlecode.iterm2", "-"}), "iTerm2's settings are only read")
			if readErr != nil {
				return nil, readErr
			}
			return plist.Marshal(settings, plist.XMLFormat)
		}
		adapter = &recordingPrivilegeAdapter{}
		oldAdapter, oldResolver := sdk.DefaultPrivilegeAdapter, sdk.NewPrivilegeResolver
		DeferCleanup(func() { sdk.DefaultPrivilegeAdapter, sdk.NewPrivilegeResolver = oldAdapter, oldResolver })
		sdk.DefaultPrivilegeAdapter = adapter
		sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
			return sdk.PrivilegeResolver{
				CurrentUser: func() (*user.User, error) {
					return &user.User{Username: "alice", Uid: "501", Gid: "20", HomeDir: home}, nil
				},
				LookupUser: func(string) (*user.User, error) { return nil, errors.New("unexpected account lookup") },
				Getenv:     func(string) string { return "" },
			}
		}
	})
	AfterEach(func() {
		Expect(adapter.plans).To(BeEmpty(), "nothing else is run")
	})

	write := func(path, content string) string {
		GinkgoHelper()
		Expect(os.MkdirAll(filepath.Dir(path), 0o755)).To(Succeed())
		Expect(os.WriteFile(path, []byte(content), 0o644)).To(Succeed())
		return path
	}
	configure := func(content string) {
		GinkgoHelper()
		write(filepath.Join(home, ".config", "devex", "config", "system", "macos", "config.yaml"), content)
	}
	target := func() string { return filepath.Join(folder, "devex.json") }
	run := func(settings map[string]any) (string, sdk.Result, error) {
		GinkgoHelper()
		var response sdk.Response
		var err error
		output := sdktest.CaptureStdout(GinkgoT(), func() { response, err = runSystemCommand(plugin, "iterm2", settings) })
		if err != nil {
			return output, sdk.Result{}, err
		}
		Expect(response.Results).To(HaveLen(1))
		return output, response.Results[0], nil
	}
	apply := func() sdk.Result {
		GinkgoHelper()
		_, result, err := run(map[string]any{"apply": true})
		Expect(err).NotTo(HaveOccurred())
		return result
	}
	refuse := func(text string) {
		GinkgoHelper()
		_, _, err := run(map[string]any{"apply": true})
		Expect(err).To(MatchError(ContainSubstring(text)))
	}
	profiles := func() []map[string]any {
		GinkgoHelper()
		data, err := os.ReadFile(target())
		Expect(err).NotTo(HaveOccurred())
		var file struct{ Profiles []map[string]any }
		Expect(json.Unmarshal(data, &file)).To(Succeed())
		return file.Profiles
	}
	backups := func() []string {
		GinkgoHelper()
		found, err := filepath.Glob(filepath.Join(home, ".local", "share", "devex", "backups", "system", "iterm2-*.json"))
		Expect(err).NotTo(HaveOccurred())
		return found
	}
	color := func(red float64) map[string]any {
		return map[string]any{"Red Component": red, "Green Component": 0.5, "Blue Component": 1, "Color Space": "sRGB"}
	}
	scheme := func(name string, colors map[string]any) string {
		GinkgoHelper()
		data, err := plist.Marshal(colors, plist.XMLFormat)
		Expect(err).NotTo(HaveOccurred())
		return write(filepath.Join(home, name), string(data))
	}

	It("combines a saved profile with a color scheme", func() {
		write(filepath.Join(home, "work.json"), `{"Name":"Old","Guid":"MINE-1","Columns":120,"Ansi 3 Color":{"Red Component":1},
			"Foreground Color (Dark)":{"Red Component":1},"Use Separate Colors for Light and Dark Mode":true,
			"Default Bookmark":"Yes","Rewritable":true,"Dynamic Profile Parent GUID":"X"}`)
		scheme("night.itermcolors", map[string]any{"Foreground Color": color(0.25), "Ansi 0 Color": color(0), "Unknown Color": "ignored"})
		configure("iterm2:\n  profiles:\n    - name: Work\n      file: ~/work.json\n      colors: ~/night.itermcolors\n      parent: Mine\n    - name: Plain\n")

		result := apply()
		Expect(result.Status).To(Equal(sdk.StatusInstalled))
		written := profiles()
		Expect(written).To(HaveLen(2))
		guid := written[0]["Guid"]
		Expect(guid).To(HavePrefix("devex-"))
		Expect(written[0]).To(Equal(map[string]any{
			"Name": "Work", "Guid": guid, "Columns": 120.0, "Dynamic Profile Parent Name": "Mine",
			"Use Separate Colors for Light and Dark Mode": false,
			"Foreground Color": map[string]any{"Red Component": 0.25, "Green Component": 0.5, "Blue Component": 1.0, "Color Space": "sRGB"},
			"Ansi 0 Color":     map[string]any{"Red Component": 0.0, "Green Component": 0.5, "Blue Component": 1.0, "Color Space": "sRGB"},
		}))
		Expect(written[1]).To(HaveLen(2))
		Expect(written[1]["Guid"]).NotTo(Equal(guid))

		By("leaving no other file for iTerm2 to load")
		entries, err := os.ReadDir(folder)
		Expect(err).NotTo(HaveOccurred())
		Expect(entries).To(HaveLen(1))

		By("doing nothing on a rerun")
		Expect(apply().Status).To(Equal(sdk.StatusAlreadyInstalled))
		Expect(backups()).To(HaveLen(1))
		desc, err := sdktest.DescribeProvider(context.Background(), plugin, sdktest.NewRequest("iterm2").Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.AlreadySatisfied).To(BeTrue())
	})

	It("keeps a scheme's light and dark colors", func() {
		scheme("both.itermcolors", map[string]any{"Foreground Color (Light)": color(0), "Foreground Color (Dark)": color(1)})
		configure("iterm2:\n  profiles:\n    - name: Both\n      colors: ~/both.itermcolors\n")
		apply()
		Expect(profiles()[0]).To(And(HaveKey("Foreground Color (Light)"), HaveKey("Foreground Color (Dark)"),
			HaveKeyWithValue("Use Separate Colors for Light and Dark Mode", true)))
	})

	It("leaves the user's other dynamic profiles alone", func() {
		mine := write(filepath.Join(folder, "mine.json"), `{"Profiles":[{"Name":"Servers","Guid":"s1"}]}`)
		configure("iterm2:\n  profiles:\n    - name: Work\n      parent: Servers\n")
		output, _, err := run(map[string]any{"apply": true})
		Expect(err).NotTo(HaveOccurred())
		Expect(output).NotTo(ContainSubstring("⚠"))
		Expect(os.ReadFile(mine)).To(BeEquivalentTo(`{"Profiles":[{"Name":"Servers","Guid":"s1"}]}`))
	})

	It("shows every change in the preview and makes none", func() {
		configure("iterm2:\n  profiles:\n    - name: Keep\n    - name: Change\n    - name: Gone\n")
		apply()
		before, err := os.ReadFile(target())
		Expect(err).NotTo(HaveOccurred())
		write(filepath.Join(home, "c.json"), `{"Name":"x","Columns":90}`)
		configure("iterm2:\n  profiles:\n    - name: Keep\n    - name: Change\n      file: ~/c.json\n    - name: New\n      parent: Nobody\n")

		for _, settings := range []map[string]any{nil, {"apply": true, "dry_run": true}} {
			output, result, err := run(settings)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Status).To(Equal(sdk.StatusPlanned))
			Expect(output).To(And(ContainSubstring("✓ Keep\n"), ContainSubstring("~ Change (changes: Columns)"),
				ContainSubstring("+ New (new)"), ContainSubstring("- Gone (removed)"),
				ContainSubstring(target()), ContainSubstring(filepath.Join("backups", "system")),
				ContainSubstring(`no profile named "Nobody"`)))
		}
		desc, err := sdktest.DescribeProvider(context.Background(), plugin, sdktest.NewRequest("iterm2").Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.Validate()).To(Succeed())
		Expect(desc.Actions).To(HaveLen(1))
		Expect(desc.Notes).To(HaveLen(1))
		Expect(os.ReadFile(target())).To(Equal(before))
		Expect(backups()).To(HaveLen(1))
	})

	It("creates nothing in a preview on a Mac without iTerm2", func() {
		settings = map[string]any{}
		configure("iterm2:\n  profiles:\n    - name: Work\n      parent: Default\n")
		output, _, err := run(nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(output).NotTo(ContainSubstring("⚠"))
		Expect(filepath.Join(home, "Library")).NotTo(BeADirectory())
		Expect(backups()).To(BeEmpty())
	})

	It("restores the earlier profiles, and then no profiles", func() {
		configure("iterm2:\n  profiles:\n    - name: One\n")
		apply()
		first := backups()[0]
		info, err := os.Stat(first)
		Expect(err).NotTo(HaveOccurred())
		Expect(info.Mode().Perm()).To(Equal(os.FileMode(0o600)))
		original, err := os.ReadFile(target())
		Expect(err).NotTo(HaveOccurred())
		configure("iterm2:\n  profiles: []\n")
		result := apply()
		Expect(target()).NotTo(BeAnExistingFile())
		second := result.Changes[0].Name

		_, planned, err := run(map[string]any{"restore": second, "dry_run": true})
		Expect(err).NotTo(HaveOccurred())
		Expect(planned.Status).To(Equal(sdk.StatusPlanned))
		Expect(target()).NotTo(BeAnExistingFile())

		_, _, err = run(map[string]any{"restore": second})
		Expect(err).NotTo(HaveOccurred())
		Expect(os.ReadFile(target())).To(Equal(original))
		_, again, err := run(map[string]any{"restore": second})
		Expect(err).NotTo(HaveOccurred())
		Expect(again.Status).To(Equal(sdk.StatusAlreadyInstalled))

		_, _, err = run(map[string]any{"restore": first})
		Expect(err).NotTo(HaveOccurred())
		Expect(target()).NotTo(BeAnExistingFile())
	})

	It("refuses a file that DevEx did not write", func() {
		configure("iterm2:\n  profiles:\n    - name: Work\n")
		for content, message := range map[string]string{
			`{"Profiles":[{"Name":"Mine","Guid":"abc"}]}`: `a profile that DevEx did not write ("Mine")`,
			`{"Profiles":[`: "is not a DevEx profiles file",
			`{"Name":"x"}`:  "it has no Profiles list",
		} {
			path := write(target(), content)
			refuse(message)
			Expect(os.ReadFile(path)).To(BeEquivalentTo(content))
			_, _, err := run(map[string]any{"restore": path})
			Expect(err).To(MatchError(ContainSubstring(message)))
		}
		Expect(os.Remove(target())).To(Succeed())
		linked := write(filepath.Join(home, "linked.json"), `{"Profiles":[]}`)
		Expect(os.Symlink(linked, target())).To(Succeed())
		refuse("is not a regular file")
		Expect(backups()).To(BeEmpty())
	})

	It("uses the folder that is set in iTerm2", func() {
		settings["DynamicProfilesPath"] = "~/dotfiles/iterm"
		configure("iterm2:\n  profiles:\n    - name: Work\n")
		apply()
		Expect(filepath.Join(home, "dotfiles", "iterm", "devex.json")).To(BeAnExistingFile())
		Expect(folder).NotTo(BeADirectory())
		settings["DynamicProfilesPath"] = "iterm"
		refuse("not an absolute path")
	})

	It("stops when iTerm2 would ignore a profile", func() {
		configure("iterm2:\n  profiles:\n    - name: Work\n")
		copied := map[string]any{"Name": "Copy", "Guid": iterm2ProfileGUID("Work")}
		settings["New Bookmarks"] = []any{copied}
		refuse("has the same Guid")
		copied["Is Dynamic Profile"] = true
		Expect(apply().Status).To(Equal(sdk.StatusInstalled), "iTerm2's own copy of the dynamic profile doesn't count")

		data, err := os.ReadFile(target())
		Expect(err).NotTo(HaveOccurred())
		write(filepath.Join(folder, ".devex.json"), string(data))
		write(filepath.Join(folder, "devex.json~"), string(data))
		Expect(apply().Status).To(Equal(sdk.StatusAlreadyInstalled), "iTerm2 skips these names")
		write(filepath.Join(folder, "sub", "copy.json"), string(data))
		refuse("has the same Guid")
	})

	It("reads the other files through a linked folder and names a broken one", func() {
		linked := filepath.Join(home, "dotfiles")
		write(filepath.Join(linked, "broken.json"), "{")
		xml, err := plist.Marshal(map[string]any{"Profiles": []any{map[string]any{"Name": "Xml", "Guid": "x"}}}, plist.XMLFormat)
		Expect(err).NotTo(HaveOccurred())
		write(filepath.Join(linked, "xml.plist"), string(xml))
		Expect(os.MkdirAll(filepath.Dir(folder), 0o755)).To(Succeed())
		Expect(os.Symlink(linked, folder)).To(Succeed())
		configure("iterm2:\n  profiles:\n    - name: Work\n      parent: Xml\n")
		output, _, err := run(map[string]any{"apply": true})
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(And(ContainSubstring("broken.json"), Not(ContainSubstring("no profile named"))))
		Expect(filepath.Join(linked, "devex.json")).To(BeAnExistingFile())
	})

	DescribeTable("refuses a configuration that it can't apply",
		func(section, message string) {
			write(filepath.Join(home, "list.json"), `{"Profiles":[]}`)
			write(filepath.Join(home, "package.json"), `{"name":"x"}`)
			write(filepath.Join(home, "text"), "hello")
			scheme("empty.itermcolors", map[string]any{"Other": "x"})
			scheme("bad.itermcolors", map[string]any{"Ansi 0 Color": map[string]any{"Red Component": "1"}})
			configure("iterm2:\n" + section)
			refuse(message)
			Expect(filepath.Join(home, "Library")).NotTo(BeADirectory())
			Expect(backups()).To(BeEmpty())
		},
		Entry("unknown key", "  profile: []\n", `unknown key "profile"`),
		Entry("unknown profile key", "  profiles:\n    - name: A\n      color: x\n", `unknown key "color"`),
		Entry("no list", "  profiles:\n", "needs a profiles: list"),
		Entry("no name", "  profiles:\n    - colors: ~/x\n", "must have text"),
		Entry("line break in a name", "  profiles:\n    - name: \"a\\nb\"\n", "no control characters"),
		Entry("same name twice", "  profiles:\n    - name: A\n    - name: A\n", "listed twice"),
		Entry("own parent", "  profiles:\n    - name: A\n      parent: A\n", "its own parent"),
		Entry("relative path", "  profiles:\n    - name: A\n      file: a.json\n", "must be an absolute path"),
		Entry("missing file", "  profiles:\n    - name: A\n      file: ~/none.json\n", "none.json: no such file"),
		Entry("several profiles in a file", "  profiles:\n    - name: A\n      file: ~/list.json\n", "holds a list of profiles"),
		Entry("other JSON", "  profiles:\n    - name: A\n      file: ~/package.json\n", "it has no Name"),
		Entry("no JSON", "  profiles:\n    - name: A\n      file: ~/text\n", "is not JSON"),
		Entry("no color scheme", "  profiles:\n    - name: A\n      colors: ~/text\n", "is not an iTerm2 color scheme"),
		Entry("no colors", "  profiles:\n    - name: A\n      colors: ~/empty.itermcolors\n", "it has no colors"),
		Entry("invalid color", "  profiles:\n    - name: A\n      colors: ~/bad.itermcolors\n", "Ansi 0 Color has no valid Red Component"),
	)

	It("changes nothing without a section, or when iTerm2's settings can't be read", func() {
		configure("iterm2: null\n")
		Expect(apply().Status).To(Equal(sdk.StatusSkipped))
		configure("iterm2:\n  profiles:\n    - name: Work\n")
		readErr = errors.New("defaults failed")
		refuse("defaults failed")
		Expect(filepath.Join(home, "Library")).NotTo(BeADirectory())
	})

	It("refuses arguments and other systems", func() {
		_, err := runSystemCommand(plugin, "iterm2", nil, SystemItem{ID: "x"})
		Expect(err).To(MatchError(ContainSubstring("takes no positional arguments")))
		plugin.goos = "linux"
		refuse("only available on macOS")
	})

	It("applies the example that DevEx ships", func() {
		shipped, err := filepath.Abs(filepath.Join("..", "..", "apps", "cli", "config", "system", "macos", "iterm2"))
		Expect(err).NotTo(HaveOccurred())
		installed := filepath.Join(home, ".local", "share", "devex", "config", "system", "macos", "iterm2")
		Expect(os.CopyFS(installed, os.DirFS(shipped))).To(Succeed())
		configure("iterm2:\n  profiles:\n    - name: DevEx\n" +
			"      file: ~/.local/share/devex/config/system/macos/iterm2/devex.json\n" +
			"      colors: ~/.local/share/devex/config/system/macos/iterm2/devex-dark.itermcolors\n" +
			"      parent: Default\n")
		settings = map[string]any{}
		apply()
		profile := profiles()[0]
		Expect(profile).To(HaveKeyWithValue("Scrollback Lines", 10000.0))
		for _, key := range []string{"Foreground Color", "Background Color", "Ansi 0 Color", "Ansi 15 Color"} {
			Expect(profile).To(HaveKey(key))
		}
	})
})
